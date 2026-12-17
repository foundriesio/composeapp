package composectl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	dockercfg "github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/credentials"
	updatectl "github.com/foundriesio/composeapp/cmd/composectl/cmd/update"
	"github.com/foundriesio/composeapp/pkg/compose"
	v1 "github.com/foundriesio/composeapp/pkg/compose/v1"
	"github.com/spf13/cobra"
)

const (
	EnvOverrideDockerConfigDir = "DOCKER_CONFIG"
)

var (
	baseSystemConfig  string
	overrideConfigDir string
	storeRoot         string
	composeRoot       string
	arch              string
	dockerHost        string
	connectTimeout    int
	readTimeout       int
	defConnectTimeout string
	showConfigFile    bool

	rootCmd = &cobra.Command{
		Use:   "composectl",
		Short: "Manage Compose Apps",
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			if _, ok := cmd.Annotations[noRootsAnnotation]; !ok {
				initConfig()
			}
		},
	}
	config *compose.Config
)

// noRootsAnnotation marks a command that uses neither the store nor the
// compose root, so that it does not create them.
const noRootsAnnotation = "no-roots"

func GetRootCmd() *cobra.Command {
	return rootCmd
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

func init() {
	// The `storeRoot`, `composeRoot`, `defConnectTimeout` can be set at compile time
	if len(storeRoot) == 0 || len(composeRoot) == 0 {
		defStoreRoot, defComposeRoot, err := v1.DefaultRoots()
		DieNotNil(err)
		if len(storeRoot) == 0 {
			storeRoot = defStoreRoot
		}
		if len(composeRoot) == 0 {
			composeRoot = defComposeRoot
		}
	}
	connectTimeout = int(v1.DefaultConnectTimeout.Seconds())
	if len(defConnectTimeout) > 0 {
		var err error
		connectTimeout, err = strconv.Atoi(defConnectTimeout)
		DieNotNil(err)
	}

	rootCmd.PersistentFlags().StringVarP(&storeRoot, "store", "s", storeRoot, "store root path")
	rootCmd.PersistentFlags().StringVarP(&composeRoot, "compose", "i", composeRoot, "compose projects root path")
	rootCmd.PersistentFlags().StringVarP(&arch, "arch", "a", "", "architecture of app/images to pull")
	rootCmd.PersistentFlags().StringVarP(&dockerHost, "host", "H", "", "path to the socket on which the Docker daemon listens")
	rootCmd.PersistentFlags().IntVarP(&connectTimeout, "connect-timeout", "", connectTimeout,
		"timeout in seconds for establishing a connection to a container registry and an authentication service")
	rootCmd.PersistentFlags().IntVarP(&readTimeout, "read-timeout", "", int(v1.DefaultReadTimeout.Seconds()),
		"timeout in seconds for reading data from a socket buffer when communicating with a container registry or an authentication service")
	rootCmd.PersistentFlags().BoolVarP(&showConfigFile, "show-config", "C", false, "print paths of the applied config files")
	rootCmd.AddCommand(updatectl.UpdateCmd)
}

func initConfig() {
	// get the docker config taking into account the overrides: baseSystemConfig and overrideConfigDir
	cfg, err := getDockerConfig()
	DieNotNil(err)

	// The roots are created here, once the flags have set them.
	config, err = v1.NewDefaultConfig(
		v1.WithStoreRoot(storeRoot),
		v1.WithComposeRoot(composeRoot),
		v1.WithSkopeoSupport(true),
		v1.WithConnectTimeout(time.Duration(connectTimeout)*time.Second))
	DieNotNil(err)
	config.ReadTimeout = time.Duration(readTimeout) * time.Second
	config.DockerCfg = cfg
	config.DockerHost = dockerHost
	if len(arch) > 0 {
		config.Platform.Architecture = arch
	}
}

func getDockerConfig() (*configfile.ConfigFile, error) {
	var err error
	var cfg *configfile.ConfigFile

	if len(baseSystemConfig) > 0 {
		// Load the base system config if is defined
		cfgFile := filepath.Join(baseSystemConfig, dockercfg.ConfigFileName)
		if _, errExists := os.Stat(cfgFile); os.IsNotExist(errExists) {
			fmt.Printf("WARNING: the defined base system config is not found: %s; check configuration\n", cfgFile)
		} else {
			cfg, err = dockercfg.Load(baseSystemConfig)
			if err != nil {
				return nil, err
			}
			if showConfigFile {
				fmt.Printf("Applied config file: %s\n", cfgFile)
			}
		}
	}
	if len(overrideConfigDir) > 0 && len(os.Getenv(EnvOverrideDockerConfigDir)) == 0 {
		// If the default user config dir is overridden, then set the overridden one as a default,
		// unless `DOCKER_CONFIG` env var is set
		dockercfg.SetDir(overrideConfigDir)
	}
	cfgFile := filepath.Join(dockercfg.Dir(), dockercfg.ConfigFileName)
	if cfg == nil {
		cfg = configfile.New(cfgFile)
	}
	f, errOpen := os.Open(cfgFile)
	if errOpen != nil {
		if os.IsNotExist(errOpen) {
			if len(overrideConfigDir) > 0 || len(os.Getenv(EnvOverrideDockerConfigDir)) > 0 {
				fmt.Printf("WARNING: the specified config is not found: %s; check configuration\n", cfgFile)
			}
		} else {
			return nil, errOpen
		}
	} else {
		defer f.Close()
		err = cfg.LoadFromReader(f)
		if err != nil {
			return nil, err
		}
		if showConfigFile {
			fmt.Printf("Applied config file: %s\n", cfgFile)
		}
	}
	if cfg != nil && !cfg.ContainsAuth() {
		cfg.CredentialsStore = credentials.DetectDefaultStore(cfg.CredentialsStore)
	}
	return cfg, err
}

// Get the list of user listed apps as a command line arguments, specified  as names or URIs, and:
//  1. Check if the specified apps exist in the local app store.
//  2. Check if there is no ambiguity:
//     a) two or more versions of the same app are in the local store and the user specified the app name only.
//     b) app is referenced by different URIs or by name and URI.
//
// This guarantees that each app in the returned list is referenced unambiguously which is necessary for further processing for
// many app operations such as "run", "rm", etc.
// If `userListedApps` is empty, then return all apps from the local store.
// Return the list of validated app URIs.
func checkUserListedApps(ctx context.Context, cfg *compose.Config, userListedApps []string, checkIfExist bool, allowMultipleVersions ...bool) []string {
	// Get the list of all apps in the local store
	apps, err := compose.ListApps(ctx, cfg)
	DieNotNil(err)

	inputAppRefs := userListedApps
	if len(inputAppRefs) == 0 {
		// Run all apps found in the local app store
		for _, app := range apps {
			inputAppRefs = append(inputAppRefs, app.Name())
		}
	}

	checkedApps := map[string][]compose.App{}
	for _, appNameOrURI := range inputAppRefs {
		var foundName bool
		var foundURI bool
		// Keep track of all found apps with the same name,
		// since more than one version of the same app can be in the local store,
		// and the user can specify the app by name without version, which is an ambiguous reference to the app.
		var foundApps []compose.App

		// Search for the app in the local app store by name or by URI
		for _, app := range apps {
			if app.Name() == appNameOrURI {
				if (len(allowMultipleVersions) == 0 || !allowMultipleVersions[0]) && foundName {
					DieNotNil(fmt.Errorf("more than two versions of the same app found in the local app store:"+
						" %s (%s and %s)", app.Name(), foundApps[0].Ref().String(), app.Ref().String()))
				}
				foundName = true
				foundApps = append(foundApps, app)
				// Continue searching because there might be more than one version of the same app in the store
			} else if app.Ref().String() == appNameOrURI {
				foundURI = true
				foundApps = append(foundApps, app)
				// No need to continue searching because app URIs are unique
				break
			}
		}

		if !foundName && !foundURI {
			if checkIfExist {
				// App not found in the local app store
				DieNotNil(fmt.Errorf("app not found in local app store: %s", appNameOrURI))
			}
			continue
		}

		if _, exists := checkedApps[foundApps[0].Name()]; exists {
			DieNotNil(fmt.Errorf("the same app specified more than once: %s", foundApps[0].Name()))
		} else {
			checkedApps[foundApps[0].Name()] = foundApps
		}
	}

	var appURIs []string
	for _, allAppVersions := range checkedApps {
		for _, app := range allAppVersions {
			appURIs = append(appURIs, app.Ref().String())
		}
	}
	return appURIs
}

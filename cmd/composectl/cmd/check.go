package composectl

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/containerd/containerd/reference"
	"github.com/containerd/platforms"
	distref "github.com/distribution/reference"
	dockerimage "github.com/docker/docker/api/types/image"
	"github.com/foundriesio/composeapp/pkg/compose"
	v1 "github.com/foundriesio/composeapp/pkg/compose/v1"
	"github.com/spf13/cobra"
	"os"
)

type (
	checkOptions struct {
		UsageWatermark  *uint
		ReservedStorage *string
		SrcStorePath    *string
		Locally         *bool
		Format          string
		CheckInstall    bool
		Quick           bool
	}

	CheckAppResult struct {
		MissingBlobs     compose.BlobsInfo `json:"missing_blobs"`
		TotalPullSize    int64             `json:"total_pull_size"`
		TotalStoreSize   int64             `json:"total_store_size"`
		TotalRuntimeSize int64             `json:"total_runtime_size"`
	}

	CheckAndInstallResult struct {
		FetchCheck   *CheckAppResult     `json:"fetch_check"`
		InstallCheck *InstallCheckResult `json:"install_check"`
	}

	AppInstallCheckResult struct {
		AppName       string                `json:"app_name"`
		MissingImages []string              `json:"missing_images"`
		BundleErrors  compose.AppBundleErrs `json:"bundle_errors"`
	}

	InstallCheckResult map[string]*AppInstallCheckResult
)

const (
	MinUsageWatermark     = 20
	MaxUsageWatermark     = 99
	DefaultUsageWatermark = 95
)

func init() {
	checkCmd := &cobra.Command{
		Use:   "check",
		Short: "check <ref> [<ref>]",
		Long:  ``,
		Args:  cobra.MinimumNArgs(1),
	}
	opts := checkOptions{}
	opts.UsageWatermark = checkCmd.Flags().UintP("storage-usage-watermark", "u", DefaultUsageWatermark,
		fmt.Sprintf("The maximum allowed storage usage in percentage in range %d-%d", MinUsageWatermark, MaxUsageWatermark))
	opts.ReservedStorage = checkCmd.Flags().String("reserved-storage", "",
		"Absolute amount of free space to keep reserved, e.g. \"2GiB\" or \"500MB\"; takes precedence over --storage-usage-watermark")
	opts.SrcStorePath = checkCmd.Flags().StringP("source-store-path", "l", "",
		"A path to the source store root directory")
	opts.Locally = checkCmd.Flags().BoolP("local", "", false,
		"Check whether app is fetched without getting app manifest from registry")
	checkCmd.Flags().StringVar(&opts.Format, "format", "plain",
		"Output format; supported: plain, json")
	checkCmd.Flags().BoolVar(&opts.CheckInstall, "install", false,
		"Check both whether app is fetched and installed")
	checkCmd.Flags().BoolVar(&opts.Quick, "quick", false,
		"Skip checking hash of app blobs; verify only their presence and size")
	checkCmd.Run = func(cmd *cobra.Command, args []string) {
		if opts.Format != "plain" && opts.Format != "json" {
			DieNotNil(cmd.Usage())
			fmt.Fprintf(os.Stderr, "unsupported  `--format` value: %s\n", opts.Format)
			os.Exit(1)
		}
		watermark, watermarkInBytes := resolveWatermark(cmd, *opts.UsageWatermark, *opts.ReservedStorage)
		checkAppsCmd(cmd, args, &opts, watermark, watermarkInBytes)
	}

	rootCmd.AddCommand(checkCmd)
}

func checkWatermark(watermark uint) {
	if watermark < MinUsageWatermark || watermark > MaxUsageWatermark {
		DieNotNilWithCode(fmt.Errorf("invalid `--storage-usage-watermark` value: %d; should be between %d and %d",
			watermark, MinUsageWatermark, MaxUsageWatermark), 1, "invalid argument")
	}
}

func checkAppsCmd(cmd *cobra.Command, args []string, opts *checkOptions, watermark uint64, watermarkInBytes bool) {
	var quietCheck bool
	if opts.Format == "json" {
		quietCheck = true
	}

	blobProvider, cs, err := getAppStoreAndDstBlobProvider(*opts.SrcStorePath, *opts.Locally)
	DieNotNil(err)
	if len(*opts.SrcStorePath) == 0 && *opts.Locally {
		opts.SrcStorePath = &config.StoreRoot
	}
	cr, _, apps, err := checkApps(cmd.Context(), args, blobProvider,
		watermark, watermarkInBytes, *opts.SrcStorePath, quietCheck, opts.Quick)
	DieNotNil(err, "failed to check apps status")
	ui, err := addRuntimeSize(cmd.Context(), cr, apps, blobProvider, watermark, watermarkInBytes)
	DieNotNil(err, "failed to check apps status")

	var ir InstallCheckResult
	if opts.CheckInstall {
		ir, err = checkIfInstalled(cmd.Context(), args, cs, config.DockerHost)
		DieNotNil(err)
	}
	if opts.Format == "json" {
		aggregatedCheckRes :=
			struct {
				FetchCheck   *CheckAppResult     `json:"fetch_check"`
				InstallCheck *InstallCheckResult `json:"install_check"`
			}{
				FetchCheck:   cr,
				InstallCheck: &ir,
			}
		if b, err := json.MarshalIndent(aggregatedCheckRes, "", "  "); err == nil {
			fmt.Println(string(b))
		} else {
			DieNotNil(err)
		}
	} else {
		ui.Print()
		cr.print()
		if opts.CheckInstall {
			for appRef, r := range ir {
				if len(r.MissingImages) > 0 || len(r.BundleErrors) > 0 {
					fmt.Printf("%s is not installed (%s)\n", r.AppName, appRef)
					if len(r.MissingImages) > 0 {
						fmt.Println("\tmissing images:")
						for _, val := range r.MissingImages {
							fmt.Println("\t\t" + val)
						}
					}
					if len(r.BundleErrors) > 0 {
						fmt.Println("\tapp bundle errors:")
						for f, e := range r.BundleErrors {
							fmt.Printf("\t\t%s:\t%s\n", f, e)
						}
					}
				}
			}
		}
	}
}

func checkApps(ctx context.Context,
	appRefs []string,
	srcBlobProvider compose.BlobProvider,
	watermark uint64,
	watermarkInBytes bool,
	srcStorePath string,
	quiet bool,
	quick bool) (*CheckAppResult, *compose.UsageInfo, []compose.App, error) {

	status, err := compose.CheckAppsStatus(ctx, config, appRefs,
		compose.WithCheckRunning(false),
		compose.WithCheckInstallation(false),
		compose.WithAppTreeBlobProvider(srcBlobProvider),
		compose.WithQuickCheckFetch(quick))
	if err != nil {
		return nil, nil, nil, err
	}

	if !quiet {
		for _, app := range status.Apps {
			if len(srcStorePath) > 0 {
				fmt.Printf("Loaded %s metadata from %s...\n", app.Ref(), srcStorePath)
			} else {
				fmt.Printf("Loaded %s metadata from registry...\n", app.Ref())
			}
			err = app.Tree().Walk(func(node *compose.TreeNode, depth int) error {
				blobDescStr := fmt.Sprintf("%*s %10s %s", depth*8, " ", node.Type, node.Descriptor.Digest.Encoded())
				fmt.Printf("%s %*s", blobDescStr, 120-len(blobDescStr), compose.FormatBytesInt64(node.Descriptor.Size))
				bs := status.FetchStatus.BlobsStatus[app.Ref().Digest].BlobsStatus[node.Descriptor.Digest]
				if bs.State == compose.BlobFetching {
					fmt.Printf("...%.2f%% (%s)\n", (float64(bs.BytesFetched)/float64(bs.Descriptor.Size))*100, compose.FormatBytesInt64(bs.BytesFetched))
				} else {
					fmt.Printf("...%s\n", bs.State.String())
				}
				return nil
			})
			if err != nil {
				return nil, nil, nil, err
			}
			fmt.Println()
		}
	}
	checkResult := &CheckAppResult{MissingBlobs: status.MissingBlobs}
	for _, bi := range status.MissingBlobs {
		if bi.State == compose.BlobFetching {
			checkResult.TotalPullSize += bi.Descriptor.Size - bi.BytesFetched
			checkResult.TotalStoreSize += compose.AlignToBlockSize(bi.Descriptor.Size-bi.BytesFetched, config.BlockSize)
		} else {
			checkResult.TotalPullSize += bi.Descriptor.Size
			checkResult.TotalStoreSize += bi.StoreSize
		}
	}
	ui, err := compose.GetUsageInfo(config.StoreRoot, checkResult.TotalStoreSize, watermark, watermarkInBytes)
	if err != nil {
		return nil, nil, nil, err
	}
	return checkResult, ui, status.Apps, nil
}

// addRuntimeSize adds to a check result what installing the apps takes on top of the store, and
// returns the usage of the store's filesystem with both counted.
func addRuntimeSize(ctx context.Context, cr *CheckAppResult, apps []compose.App, srcBlobProvider compose.BlobProvider,
	watermark uint64, watermarkInBytes bool) (*compose.UsageInfo, error) {
	// On a daemon whose images are installed into containerd, the layers to unpack are those without
	// a snapshot, whether their blobs are in the store or not.
	unpackSize, onCtrd, err := compose.CtrdUnpackSize(ctx, config, apps, srcBlobProvider)
	if err != nil {
		return nil, fmt.Errorf("failed to size the install into dockerd's containerd: %w", err)
	}
	cr.TotalRuntimeSize = unpackSize
	for _, bi := range cr.MissingBlobs {
		if !onCtrd || bi.Type != compose.BlobTypeImageLayer {
			cr.TotalRuntimeSize += bi.RuntimeSize
		}
	}
	return compose.GetUsageInfo(config.StoreRoot, cr.TotalStoreSize+cr.TotalRuntimeSize, watermark, watermarkInBytes)
}

func (cr *CheckAppResult) print() {
	fmt.Printf("%d blobs to pull; total download size: %s, total store size: %s, total runtime size of missing blobs: %s, total required: %s\n",
		len(cr.MissingBlobs), compose.FormatBytesInt64(cr.TotalPullSize), compose.FormatBytesInt64(cr.TotalStoreSize),
		compose.FormatBytesInt64(cr.TotalRuntimeSize), compose.FormatBytesInt64(cr.TotalStoreSize+cr.TotalRuntimeSize))
}

func checkIfInstalled(ctx context.Context, appRefs []string, blobProvider compose.BlobProvider, dockerHost string) (InstallCheckResult, error) {
	cli, err := compose.GetDockerClient(dockerHost)
	if err != nil {
		return nil, err
	}
	images, err := cli.ImageList(ctx, dockerimage.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	installedImages := map[string]bool{}
	for _, i := range images {
		for _, d := range i.RepoDigests {
			installedImages[d] = true
		}
		for _, t := range i.RepoTags {
			installedImages[t] = true
		}
	}

	checkResult := InstallCheckResult{}
	for _, appRef := range appRefs {
		app, err := v1.NewAppLoader().LoadAppTree(ctx, blobProvider, platforms.OnlyStrict(config.Platform), appRef)
		DieNotNil(err)
		var missingImages []string
		appComposeRoot := app.GetComposeRoot()
		for _, imageNode := range appComposeRoot.Children {
			imageUri := imageNode.Ref()
			if !installedImages[imageUri] {
				if s, err := reference.Parse(imageUri); err == nil {
					taggedUri := s.Locator + ":" + (s.Digest().Encoded())[:7]
					if !installedImages[taggedUri] {
						// Check familiar name
						if anyRef, err := distref.ParseAnyReference(imageUri); err == nil {
							familiarRef := distref.FamiliarString(anyRef)
							if !installedImages[familiarRef] {
								missingImages = append(missingImages, imageUri)
							}
						}
					}
				}
			}
		}
		errMap, err := app.CheckComposeInstallation(ctx, blobProvider, config.GetAppComposeDir(app.Name()))
		if err != nil {
			return nil, err
		}
		checkResult[appRef] = &AppInstallCheckResult{
			AppName:       app.Name(),
			MissingImages: missingImages,
			BundleErrors:  errMap,
		}
	}
	return checkResult, nil
}

func getAppStoreAndDstBlobProvider(srcStorePath string, local bool) (srcBlobProvider compose.BlobProvider, store compose.AppStore, err error) {
	// Create the skopeo store aware instance only if it is a local check
	store, err = v1.NewAppStore(config.StoreRoot, config.Platform, local)
	if err != nil {
		return
	}
	if len(srcStorePath) > 0 {
		srcBlobProvider = compose.NewStoreBlobProvider(compose.GetBlobsRootFor(srcStorePath))
	} else if local {
		// Use the local store as the source blob provider to check whether app is fetched without a need in connection
		// to Registry. Requires app manifest and app archive presence in the local store, otherwise fails.
		srcBlobProvider = store
	} else {
		srcBlobProvider = compose.NewStoreFirstBlobProviderFromConfig(config)
	}
	return
}

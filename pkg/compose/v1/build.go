//go:build publish

package v1

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/types"
	"github.com/containerd/containerd/platforms"
	"github.com/docker/distribution/reference"
	"github.com/foundriesio/composeapp/internal"
	"github.com/foundriesio/composeapp/pkg/compose"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type (
	// BuildOptions configures building an app straight into a local app store.
	BuildOptions struct {
		// AppRef is the app's reference without a digest, e.g. hub.example.com/acme/myapp:1.0;
		// it names the app and its image repositories, nothing is pushed to it.
		AppRef      string
		ComposeFile string
		Archs       []string
		Builder     string
		// WorkDir is an existing empty directory that holds the OCI layouts exported by buildx
		WorkDir      string
		PinnedImages map[string]digest.Digest
	}

	// localImageResolver pins images of services that have a `build` stanza to the digests of the
	// images just built, and falls back to the registry for all other services.
	localImageResolver struct {
		built    map[string]string
		registry ImageResolver
	}
)

// DoBuild builds the app service images for all requested architectures, pins the app to them and to
// the images it refers to remotely, and stores the app with all of its blobs in the app store of cfg.
// It returns the reference of the app, including its manifest digest.
func DoBuild(ctx context.Context, cfg *compose.Config, opts *BuildOptions) (reference.Canonical, error) {
	named, err := parseBuildAppRef(opts.AppRef)
	if err != nil {
		return nil, err
	}
	platformSpecs, err := internal.ParsePlatforms(opts.Archs)
	if err != nil {
		return nil, err
	}
	bs, err := compose.NewLocalBlobStore(cfg.StoreRoot)
	if err != nil {
		return nil, err
	}
	app, err := NewAppProject(ctx, filepath.Base(reference.Path(named)), opts.ComposeFile)
	if err != nil {
		return nil, err
	}

	fmt.Println("= Building service images...")
	built, err := buildServiceImages(ctx, cfg, bs, named, app.Project, platformSpecs, opts)
	if err != nil {
		return nil, err
	}
	if err := app.Pin(ctx, &localImageResolver{built: built, registry: NewRegistryImageResolver(opts.PinnedImages)}); err != nil {
		return nil, err
	}

	fmt.Println("= Storing app...")
	appRef, err := storeApp(ctx, bs, named, app.Config)
	if err != nil {
		return nil, err
	}
	fmt.Println("  |-> uri: ", appRef)
	if err := fetchAndFinalize(ctx, cfg, appRef.String(), platforms.Any(platformSpecs...)); err != nil {
		return nil, err
	}
	return appRef, nil
}

func parseBuildAppRef(ref string) (reference.Named, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return nil, fmt.Errorf("invalid app reference %q: %w", ref, err)
	}
	if _, ok := named.(reference.Digested); ok {
		return nil, fmt.Errorf("invalid app reference %q: cannot be a reference with digest", ref)
	}
	return named, nil
}

// buildServiceImages builds every service with a `build` stanza and ingests the resulting images
// into the app store. It returns the pinned image URI of each built service.
func buildServiceImages(ctx context.Context, cfg *compose.Config, bs *compose.LocalBlobStore, appRef reference.Named,
	proj *types.Project, platformSpecs []ocispec.Platform, opts *BuildOptions) (map[string]string, error) {
	var toBuild []types.ServiceConfig
	var names []string
	for _, s := range proj.Services {
		if s.Build != nil {
			toBuild = append(toBuild, s)
			names = append(names, s.Name)
		}
	}
	built := map[string]string{}
	if len(toBuild) == 0 {
		fmt.Println("  |-> no services to build")
		return built, nil
	}
	if err := runBake(ctx, cfg, opts, platformSpecs, names); err != nil {
		return nil, err
	}
	for _, s := range toBuild {
		uri, err := ingestBuiltImage(ctx, bs, appRef, s, filepath.Join(opts.WorkDir, s.Name), platformSpecs)
		if err != nil {
			return nil, fmt.Errorf("failed to store image of service %s: %w", s.Name, err)
		}
		built[s.Name] = uri
	}
	return built, nil
}

func runBake(ctx context.Context, cfg *compose.Config, opts *BuildOptions, platformSpecs []ocispec.Platform,
	services []string) error {
	if err := internal.EnsureBuilder(ctx, opts.Builder, cfg.DockerHost); err != nil {
		return err
	}
	var platformList []string
	for _, p := range platformSpecs {
		platformList = append(platformList, platforms.Format(p))
	}
	return internal.RunBake(ctx, &internal.BakeOptions{
		ComposeFile: opts.ComposeFile,
		Builder:     opts.Builder,
		Platforms:   platformList,
		Services:    services,
		OutputRoot:  opts.WorkDir,
		DockerHost:  cfg.DockerHost,
	})
}

func ingestBuiltImage(ctx context.Context, bs *compose.LocalBlobStore, appRef reference.Named, s types.ServiceConfig,
	layoutDir string, platformSpecs []ocispec.Platform) (string, error) {
	root, err := bs.IngestOCILayout(ctx, layoutDir)
	if err != nil {
		return "", err
	}
	if err := checkBuiltPlatforms(ctx, bs, root, platformSpecs); err != nil {
		return "", err
	}
	name, err := builtImageName(appRef, s)
	if err != nil {
		return "", err
	}
	uri := name + "@" + root.Digest.String()
	fmt.Printf("  |-> %s: %s\n", s.Name, uri)
	return uri, nil
}

// checkBuiltPlatforms makes sure an image was built for every requested platform. A single platform
// build may be exported as a plain manifest rather than an index; it is not checked, as the platform
// read from its config lacks the variant.
func checkBuiltPlatforms(ctx context.Context, bs *compose.LocalBlobStore, root *ocispec.Descriptor,
	platformSpecs []ocispec.Platform) error {
	if len(platformSpecs) == 1 && root.MediaType == ocispec.MediaTypeImageManifest {
		return nil
	}
	found, err := bs.Platforms(ctx, root)
	if err != nil {
		return err
	}
	matcher := platforms.Any(found...)
	for _, p := range platformSpecs {
		if !matcher.Match(p) {
			return fmt.Errorf("image was not built for platform %s", platforms.Format(p))
		}
	}
	return nil
}

// builtImageName returns the repository a built service image is referred to by. A service image name
// is used as is, otherwise one is made up of the app's repository and the service name.
func builtImageName(appRef reference.Named, s types.ServiceConfig) (string, error) {
	if len(s.Image) > 0 {
		named, err := reference.ParseNormalizedNamed(s.Image)
		if err != nil {
			return "", fmt.Errorf("invalid image name %q: %w", s.Image, err)
		}
		return named.Name(), nil
	}
	name := appRef.Name() + "-" + strings.ToLower(s.Name)
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return "", fmt.Errorf("failed to make up image name for service %s: %w", s.Name, err)
	}
	return named.Name(), nil
}

func (r *localImageResolver) ResolveImage(ctx context.Context, s types.ServiceConfig) (string, error) {
	if uri, ok := r.built[s.Name]; ok {
		fmt.Printf("Pinning %s to the built image\n", s.Name)
		return uri, nil
	}
	return r.registry.ResolveImage(ctx, s)
}

func storeApp(ctx context.Context, bs *compose.LocalBlobStore, appRef reference.Named,
	config map[string]interface{}) (reference.Canonical, error) {
	bundle, err := NewAppBundle(config)
	if err != nil {
		return nil, err
	}
	man, err := BuildAppManifest(ctx, bs, bundle, nil, nil)
	if err != nil {
		return nil, err
	}
	_, b, err := man.Payload()
	if err != nil {
		return nil, fmt.Errorf("failed to serialize app manifest: %w", err)
	}
	desc, err := bs.Put(ctx, AppManifestMediaType, b)
	if err != nil {
		return nil, err
	}
	fmt.Println("  |-> manifest: ", desc.Digest.String())
	canonical, err := reference.WithDigest(reference.TrimNamed(appRef), desc.Digest)
	if err != nil {
		return nil, fmt.Errorf("failed to make app reference: %w", err)
	}
	return canonical, nil
}

// fetchAndFinalize pulls the blobs of remotely referred images for all platforms, then registers the app
// in the store in the same way `pull` does, so it can be checked, installed, or copied offline.
func fetchAndFinalize(ctx context.Context, cfg *compose.Config, appURI string, matcher platforms.MatchComparer) error {
	store, err := NewAppStore(cfg.StoreRoot, cfg.Platform)
	if err != nil {
		return fmt.Errorf("failed to open app store: %w", err)
	}
	// the app and the built images are in the store already, the remote images are not yet
	provider := compose.NewStoreFirstBlobProviderFromConfig(cfg)
	app, err := cfg.AppLoader.LoadAppTree(ctx, provider, matcher, appURI)
	if err != nil {
		return fmt.Errorf("failed to load app: %w", err)
	}
	status, err := compose.CheckAppsFetchStatus(ctx, cfg, store, []compose.App{app}, false)
	if err != nil {
		return fmt.Errorf("failed to check app blobs: %w", err)
	}
	fmt.Printf("= Fetching %d blobs of remote images...\n", len(status.MissingBlobs))
	if len(status.MissingBlobs) > 0 {
		if err := compose.FetchBlobs(ctx, cfg, status.MissingBlobs); err != nil {
			return fmt.Errorf("failed to fetch app blobs: %w", err)
		}
	}
	if err := MakeAkliteHappy(ctx, store, app, matcher); err != nil {
		return fmt.Errorf("failed to register app in store: %w", err)
	}
	return nil
}

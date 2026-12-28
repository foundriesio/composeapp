package compose

import (
	"context"
	"fmt"
	"github.com/containerd/platforms"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/client"
	"github.com/foundriesio/composeapp/internal/progress"
	"github.com/moby/go-archive"
	"github.com/opencontainers/go-digest"
	"log/slog"
	"os"
	"path"
)

type (
	AppInstallState string

	InstallProgress struct {
		AppInstallState AppInstallState
		AppID           string
		ImageLoadState  ImageLoadState
		ImageID         string
		ID              string
		Current         int64
		Total           int64
		Size            int64
	}

	InstallProgressFunc func(*InstallProgress)

	InstallOptions struct {
		ProgressReporter progress.Reporter[InstallProgress]
		LoadedImages     map[string]struct{}
		// How much of the image store's filesystem the images may fill; see GetUsageInfo.
		watermark        uint64
		watermarkInBytes bool
	}

	InstallOption func(*InstallOptions)

	// InsufficientSpaceError is returned by Install when the image store lacks room for the images
	// of the app.
	InsufficientSpaceError struct {
		Usage *UsageInfo
	}
)

const (
	AppInstallStateComposeInstalling AppInstallState = "app:install:compose:install"
	AppInstallStateComposeChecking   AppInstallState = "app:install:compose:check"
	AppInstallStateImagesLoading     AppInstallState = "app:install:images:loading"
)

func WithInstallProgress(pf InstallProgressFunc) InstallOption {
	return func(o *InstallOptions) {
		o.ProgressReporter = progress.NewReporter[InstallProgress](2)
		o.ProgressReporter.Start(pf)
	}
}
func WithLoadedImages(li map[string]struct{}) InstallOption {
	return func(o *InstallOptions) {
		o.LoadedImages = li
	}
}

// WithStorageWatermark limits how much of the image store's filesystem an install may fill: a
// percentage of its size or, with inBytes, the free space to keep. Without it the images only have
// to fit in the free space.
func WithStorageWatermark(watermark uint64, inBytes bool) InstallOption {
	return func(o *InstallOptions) {
		o.watermark = watermark
		o.watermarkInBytes = inBytes
	}
}

func (e *InsufficientSpaceError) Error() string {
	return fmt.Sprintf("not enough storage available at %s: required %s, available %s",
		e.Usage.Path, FormatBytesUint64(e.Usage.Required), FormatBytesUint64(e.Usage.Available))
}

func Install(ctx context.Context,
	cfg *Config,
	appURI string,
	options ...InstallOption) error {
	opts := InstallOptions{watermark: 100}
	for _, o := range options {
		o(&opts)
	}
	if opts.ProgressReporter != nil {
		// Every state change has been handled when Install returns; after a cancellation the
		// queue is not waited for. Evaluated at return time, hence the closure.
		defer func() { opts.ProgressReporter.Stop(ctx.Err() == nil) }()
	}

	unlock, err := LockInstall(cfg.StoreRoot)
	if err != nil {
		return err
	}
	defer unlock()

	cs, err := cfg.AppStoreFactory()
	if err != nil {
		return fmt.Errorf("failed to create app store instance: %w", err)
	}
	app, err := cfg.AppLoader.LoadAppTree(ctx, cs, platforms.OnlyStrict(cfg.Platform), appURI)
	if err != nil {
		return fmt.Errorf("failed to load app %s: %w", appURI, err)
	}

	// TODO: Implement progress reporting for app compose installation
	reportInstallState(ctx, &opts, app, AppInstallStateComposeInstalling)

	if err := installImages(ctx, cfg, app, &opts); err != nil {
		return fmt.Errorf("failed to load images for app %s: %w", app.Ref().String(), err)
	}

	if err := InstallCompose(ctx, app, cs, cfg.ComposeRoot); err != nil {
		return err
	}
	// TODO: Implement progress reporting for app compose installation checking
	reportInstallState(ctx, &opts, app, AppInstallStateComposeChecking)
	if err := checkComposeInstallation(ctx, app, cs, cfg); err != nil {
		return err
	}
	// Only now: a failed install must not lose the files of the version that was there.
	removeStaleFiles(ctx, cfg, cs, app)
	return nil
}

func reportInstallState(ctx context.Context, opts *InstallOptions, app App, state AppInstallState) {
	if opts.ProgressReporter == nil {
		return
	}
	opts.ProgressReporter.Send(ctx, InstallProgress{
		AppInstallState: state,
		AppID:           app.Ref().String(),
	})
}

// imageProgressCallback forwards the image load progress to the install progress reporter and
// records the loaded images; it is nil when neither is wanted. A state change of a layer or an
// image is sent so that it is never lost; the samples that follow it (bytes of a layer being
// loaded, time of a layer being extracted) may be dropped when the reporter is behind.
func imageProgressCallback(ctx context.Context, opts *InstallOptions, app App) ProgressCallbackFn {
	if opts.ProgressReporter == nil && opts.LoadedImages == nil {
		return nil
	}
	var last LoadImageProgress
	return func(ilp *LoadImageProgress) {
		if opts.LoadedImages != nil && ilp.State == ImageLoadStateImageLoaded {
			opts.LoadedImages[ilp.ImageID] = struct{}{}
		}
		if opts.ProgressReporter == nil {
			return
		}
		p := InstallProgress{
			AppInstallState: AppInstallStateImagesLoading,
			AppID:           app.Ref().String(),
			ImageLoadState:  ilp.State,
			ImageID:         ilp.ImageID,
			ID:              ilp.ID,
			Current:         ilp.Current,
			Total:           ilp.Total,
			Size:            ilp.Size,
		}
		if isProgressSample(ilp, &last) {
			opts.ProgressReporter.Update(p)
		} else {
			opts.ProgressReporter.Send(ctx, p)
		}
		last = *ilp
	}
}

// isProgressSample reports whether an update only refines the state the previous update already
// announced for the same layer. The last sample of a layer being loaded, the one that completes
// it, counts as a state change.
func isProgressSample(p, last *LoadImageProgress) bool {
	if p.State != ImageLoadStateLayerLoading && p.State != ImageLoadStateLayerSyncing {
		return false
	}
	if p.State != last.State || p.ID != last.ID || p.ImageID != last.ImageID {
		return false
	}
	return p.State != ImageLoadStateLayerLoading || p.Current < p.Total
}

// installImages puts the app images into dockerd: straight into its containerd on a daemon that
// uses the containerd image store, with `docker load` otherwise. It first checks that the image
// store has room for them.
func installImages(ctx context.Context, cfg *Config, app App, opts *InstallOptions) error {
	cli, err := GetDockerClient(cfg.DockerHost)
	if err != nil {
		return err
	}
	defer cli.Close()
	report := imageProgressCallback(ctx, opts, app)
	ctrd, reason, err := connectCtrdIfInstallTarget(ctx, cli, cfg.StoreRoot)
	if err != nil {
		return err
	}
	if reason != "" {
		slog.Info("installing the app images with docker load", "reason", reason)
	}
	if ctrd != nil {
		defer ctrd.Close()
		return installImagesCtrd(ctx, ctrd, app, cfg, report, opts)
	}
	if err := checkDockerLoadSpace(ctx, cfg, cli, app, opts); err != nil {
		return err
	}
	return loadImagesWithDocker(ctx, cli, app, cfg.GetBlobsRoot(), report)
}

// checkDockerLoadSpace checks that dockerd's root directory has room for what `docker load` adds.
// With the containerd image store the images are in containerd's directory, which only root can
// look up; it is taken to be on the filesystem of dockerd's root. A daemon on another machine is
// not checked.
func checkDockerLoadSpace(ctx context.Context, cfg *Config, cli *client.Client, app App, opts *InstallOptions) error {
	if !isLocalDockerHost(cli.DaemonHost()) {
		return nil
	}
	info, err := GetDockerInfo(ctx, cli)
	if err != nil {
		return fmt.Errorf("failed to discover the docker image store: %w", err)
	}
	ctrdStore := info.Snapshotter() != ""
	// On the containerd image store the manifests tell whether dockerd holds the compressed layers
	// of an image it has.
	images, err := cli.ImageList(ctx, image.ListOptions{All: true, Manifests: ctrdStore})
	if err != nil {
		return fmt.Errorf("failed to list the installed images: %w", err)
	}
	return checkImageStoreSpace(info.DockerRootDir, dockerLoadSize(app, cfg, newInstalledImagesInfo(images), ctrdStore), opts)
}

// dockerLoadSize returns what `docker load` adds to dockerd's storage for the images of the app:
// the unpacked layers of the images dockerd does not have and, on the containerd image store, the
// compressed layers, which it keeps too. There it adds the compressed layers also to an image that
// dockerd has without them, as one installed straight into containerd is. A layer is unpacked once
// per chain of layers below it and kept compressed once. A layer that an image dockerd has shares
// is counted as well.
func dockerLoadSize(app App, cfg *Config, installed *InstalledImagesInfo, ctrdStore bool) int64 {
	var size int64
	unpacked, compressed := map[string]bool{}, map[digest.Digest]bool{}
	for _, root := range app.GetComposeRoot().Children {
		id, found, err := installedImageID(installed, root.Ref())
		found = found && err == nil
		addCompressed := ctrdStore && (!found || !hasCompressedLayers(installed.InstalledImages[id]))
		if found && !addCompressed {
			continue
		}
		chain := ""
		for _, layer := range treeLayersOf(root) {
			chain += layer.Digest.String()
			if !found && !unpacked[chain] {
				unpacked[chain] = true
				size += app.GetBlobRuntimeSize(&layer, cfg.Platform.Architecture, cfg.BlockSize)
			}
			if addCompressed && !compressed[layer.Digest] {
				compressed[layer.Digest] = true
				size += AlignToBlockSize(layer.Size, cfg.BlockSize)
			}
		}
	}
	return size
}

// hasCompressedLayers reports whether dockerd holds the compressed layers of an image it has. A
// daemon that does not tell is taken to hold them.
func hasCompressedLayers(summary image.Summary) bool {
	if len(summary.Manifests) == 0 {
		return true
	}
	for _, m := range summary.Manifests {
		if m.Kind == image.ManifestKindImage && m.Available {
			return true
		}
	}
	return false
}

// checkImageStoreSpace fails with an InsufficientSpaceError when the filesystem of path cannot
// take the required bytes within the watermark of the install.
func checkImageStoreSpace(path string, required int64, opts *InstallOptions) error {
	if required == 0 {
		return nil
	}
	usage, err := GetUsageInfo(path, required, opts.watermark, opts.watermarkInBytes)
	if err != nil {
		return fmt.Errorf("failed to get the storage usage of %s: %w", path, err)
	}
	if usage.Required > usage.Available {
		return &InsufficientSpaceError{Usage: usage}
	}
	return nil
}

// loadImagesWithDocker tries first to load the images with reading blobs directly from the store
// and with digest references, which needs the Foundries patches to dockerd, then the plain way.
func loadImagesWithDocker(ctx context.Context, cli *client.Client, app App, blobsRoot string, report ProgressCallbackFn) error {
	var loadOpts []LoadImageOption
	if report != nil {
		loadOpts = append(loadOpts, WithProgressReporting(report))
	}
	patchedOpts := append([]LoadImageOption{WithRefWithDigest(), WithBlobReadingFromStore()}, loadOpts...)
	err := LoadImages(ctx, cli, app, blobsRoot, patchedOpts...)
	if err != nil {
		err = LoadImages(ctx, cli, app, blobsRoot, loadOpts...)
	}
	return err
}

func checkComposeInstallation(ctx context.Context, app App, cs AppStore, cfg *Config) error {
	checkErrMap, err := app.CheckComposeInstallation(ctx, cs, cfg.GetAppComposeDir(app.Name()))
	if err != nil {
		return err
	}
	if len(checkErrMap) == 0 {
		return nil
	}
	// TODO: remove prints and return error map
	fmt.Println("the following app bundle files are not correctly installed")
	for filePath, fileErr := range checkErrMap {
		fmt.Printf("\t%s\t%s\n", filePath, fileErr)
	}
	return fmt.Errorf("app bundle is not installed completely")
}

func InstallCompose(ctx context.Context, app App, provider BlobProvider, composeRoot string) error {
	appInstallDir := path.Join(composeRoot, app.Name())
	if err := os.MkdirAll(appInstallDir, 0755); err != nil {
		return err
	}
	tarOptions := archive.TarOptions{
		NoLchown: true,
	}
	composeDesc := app.GetComposeRoot().Descriptor

	rc, err := provider.GetReadCloser(WithBlobType(WithAppRef(ctx, app.Ref()), BlobTypeAppBundle),
		WithExpectedDigest(composeDesc.Digest), WithExpectedSize(composeDesc.Size))
	if err != nil {
		return err
	}
	defer rc.Close()

	if err := archive.Untar(rc, path.Join(composeRoot, app.Name()), &tarOptions); err != nil {
		return err
	}
	return nil
}

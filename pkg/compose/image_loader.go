package compose

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	ctrdimages "github.com/containerd/containerd/images"
	distref "github.com/distribution/reference"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/jsonmessage"
	"github.com/foundriesio/composeapp/internal/progress"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type (
	ImageLoadState string

	LoadImageProgress struct {
		State   ImageLoadState
		ImageID string
		ID      string
		Current int64
		Total   int64
		Size    int64 // the compressed layer blob, when known
	}

	ProgressCallbackFn func(*LoadImageProgress)

	LoadImageOptions struct {
		ReadBlobsFromStore bool
		RefWithDigest      bool
		ProgressReporter   progress.Reporter[LoadImageProgress]
		ProgressCallback   ProgressCallbackFn
	}

	LoadImageOption func(*LoadImageOptions)

	// imageLoadManifest is the manifest of an image load operation.
	// Unfortunately, this struct is not exported by the docker/moby package, and
	// is defined only as an internal type (`manifestItem`) in the docker/moby package,
	// specifically in the `tarexport` package,
	// see https://github.com/moby/moby/image/tarexport/tarexport.go for more details.
	//
	// This struct data are supposed to be transferred as the first part of the tar archive
	// streamed as the request body of the "HTTP POST /images/load" request from the client to the docker server.
	// See https://docs.docker.com/reference/api/engine/version/v1.48/#tag/Image/operation/ImageLoad for more details.
	imageLoadManifest struct {
		// Sha256 hash of the image configuration file
		Config string
		// Image references that include:
		// 1) the image name and tag, e.g., "ubuntu:latest" or "registry:443/myrepo/myimage:mytag",
		// 2) the image name and sha256 hash, e.g.
		//    "registry:5000/factory/rpfck@sha256:6784ff5cbe8f587f42631359081df1629103bf94f3e8662ec202e68e2bcbbcfb"),
		// The second format is supported only if the docker server is patched with the following:
		//    https://github.com/foundriesio/moby/commit/c2594c11b1f2c9b9d26787d3fb190568e6f24f2f
		RepoTags []string
		// Sha256 hashes of the image layers/blobs
		Layers []string
		// The root directory of the image layers/blobs including the image configuration file
		// The vanilla docker server does not support this field and all image layers must be transferred
		// as part of the tar archive streamed as the request body of the "HTTP POST /images/load" request.
		LayersRoot string `json:",omitempty"`
	}

	tarStreamer struct {
		tw *tar.Writer
		r  *io.PipeReader
		w  *io.PipeWriter
	}

	imageURI2RefCounter struct {
		URI string
		// reference counter to this image URI, this is how many times "dockerd" reports this image is loaded
		refCounter int
	}
)

const (
	ImageLoadStateImageWaiting ImageLoadState = "image-load:image:waiting"
	ImageLoadStateLayerExist   ImageLoadState = "image-load:layer:exist"
	ImageLoadStateLayerPending ImageLoadState = "image-load:layer:pending"
	ImageLoadStateLayerLoading ImageLoadState = "image-load:layer:loading"
	ImageLoadStateLayerSyncing ImageLoadState = "image-load:layer:syncing"
	ImageLoadStateLayerLoaded  ImageLoadState = "image-load:layer:loaded"
	ImageLoadStateImageLoading ImageLoadState = "image-load:image:loading"
	ImageLoadStateImageLoaded  ImageLoadState = "image-load:image:loaded"
	ImageLoadStateImageExist   ImageLoadState = "image-load:image:exist"
)

func WithProgressReporting(pc ProgressCallbackFn) LoadImageOption {
	return func(options *LoadImageOptions) {
		options.ProgressReporter = progress.NewReporter[LoadImageProgress](10)
		options.ProgressCallback = pc
	}
}

func WithBlobReadingFromStore() LoadImageOption {
	return func(options *LoadImageOptions) {
		options.ReadBlobsFromStore = true
	}
}
func WithRefWithDigest() LoadImageOption {
	return func(options *LoadImageOptions) {
		options.RefWithDigest = true
	}
}

// LoadImages loads images to the docker store by making `HTTP POST /images/load` request
// to the docker server using the docker client.
// The request body is a tar archive that contains:
// 1) the image load manifests (`[]imageLoadManifest`) - must be the first file in the tar named `manifest.json`,
// 2) optionally the image layers/blobs.
//
// E.g., `curl --unix-socket /var/run/docker.sock -X POST -H "Content-Type: application/x-tar"
//			   --data-binary @image-load.tar http://localhost/images/load`
//
// If `LoadImageOptions.ReadBlobsFromStore` is not set then all layers must be streamed through the request body.
// In this case, layers will be streamed to the docker server which at first stores them in its temporary directory,
// and later loads the layers from the temporary directory to the docker store. Therefore, the layers are copied twice.
//
// If `LoadImageOptions.ReadBlobsFromStore` is set then the docker server loads the image layers directly
// from the directory specified  via the `blobsRoot` parameter, thus, the layers are copied only once.
// To support this feature, the docker server must be patched with the following patch:
// https://github.com/foundriesio/moby/commit/c2594c11b1f2c9b9d26787d3fb190568e6f24f2f,
// otherwise the image load will fail.
//
// If `LoadImageOptions.RefWithDigest` is set then the docker store will be populated with the digest references
// to the loaded images in addition to the tag references. It helps to avoid a need in requesting container registry
// when a docker client pulls an image by digest reference.
// The docker server must be patched with the following patch to support this feature:
// https://github.com/foundriesio/moby/commit/c2594c11b1f2c9b9d26787d3fb190568e6f24f2f,

func LoadImages(ctx context.Context,
	client *client.Client,
	app App,
	blobsRoot string,
	opts ...LoadImageOption) error {

	options := &LoadImageOptions{}
	for _, opt := range opts {
		opt(options)
	}

	if options.ProgressReporter != nil {
		options.ProgressReporter.Start(options.ProgressCallback)
		defer options.ProgressReporter.Stop(true)
	}

	isCtrd := adjustOptionsIfContainerd(ctx, client, options)

	imageLoadManifests, imageURIs, layersMap, err := generateImageLoadingManifestForApp(ctx, app, blobsRoot, options)
	if err != nil {
		return fmt.Errorf("failed to generate image load manifests: %w", err)
	}

	// The store of an app pulled by skopeo lacks the root of a multi-platform image as published,
	// such an image is loaded from the legacy archive.
	useOCILayout := isCtrd && hasAllBlobs(app.GetComposeRoot().Children, blobsRoot)

	var blobPaths []string
	if !useOCILayout && !options.ReadBlobsFromStore {
		// A set of blobs (union) across all images to be loaded to the docker store
		blobs := make(map[string]bool)
		for _, m := range imageLoadManifests {
			// If `LayersRoot` is empty then all image layers must be streamed in the request body.
			blobs[path.Join(blobsRoot, m.Config)] = true
			for _, l := range m.Layers {
				blobs[path.Join(blobsRoot, l)] = true
			}
		}

		// Convert the `blobs` map to a slice of strings
		for p := range blobs {
			blobPaths = append(blobPaths, p)
		}
	}

	// Serialize the image load manifests to a byte slice
	manifestData, err := json.Marshal(imageLoadManifests)
	if err != nil {
		return err
	}

	// Create a tar streamer
	ts := NewTarStreamer()

	// Write the image load manifests and blobs to the tar streamer in parallel.
	// Report any error that occurs during the write operation through the `errCh` channel.
	errCh := make(chan error, 1)
	go func() {
		if useOCILayout {
			// a failure to write the archive fails the load request
			ts.CloseWithError(writeOCILayout(ts, app.GetComposeRoot().Children, blobsRoot))
			return
		}
		defer ts.Close()
		err := ts.WriteFileData(manifestData, "manifest.json")
		if err != nil {
			errCh <- err
			return
		}
		if !options.ReadBlobsFromStore {
			err = ts.WriteFiles(blobPaths)
			if err != nil {
				errCh <- err
				return
			}
		}
	}()

	if isCtrd && options.ProgressReporter != nil {
		options.ProgressReporter.Update(LoadImageProgress{State: ImageLoadStateImageLoading, ImageID: imageURIs[0].URI})
	}
	r, err := client.ImageLoad(ctx, ts.Reader())
	if err != nil {
		return err
	}
	defer r.Body.Close()

	if isCtrd {
		return reportProgressIfContainerd(r.Body, imageURIs, options.ProgressReporter)
	} else {
		return reportProgressIfDocker(ctx, r.Body, imageURIs, layersMap, options)
	}

}

// reportProgressIfEnabled reports an update of the docker load: a sample that only refines the
// state of the last update may be dropped when the reporter is saturated, a state change waits
// for room instead.
func reportProgressIfEnabled(ctx context.Context, opts *LoadImageOptions, p, last *LoadImageProgress) {
	if opts.ProgressReporter == nil {
		return
	}
	if isProgressSample(p, last) {
		opts.ProgressReporter.Update(*p)
	} else {
		opts.ProgressReporter.Send(ctx, *p)
	}
	*last = *p
}

// writeOCILayout writes the images as an OCI image layout, each named by its pinned reference and
// by its short digest tag.
// The containerd image store keeps the blobs of a layout as they are, so that an image is found by
// the digest of its root; out of a legacy archive it makes a new manifest with a digest of its own.
func writeOCILayout(ts *tarStreamer, images []*TreeNode, blobsRoot string) error {
	index := v1.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: v1.MediaTypeImageIndex}
	var blobs []digest.Digest
	seen := make(map[digest.Digest]bool)
	for _, image := range images {
		ref, err := ParseImageRef(image.Ref())
		if err != nil {
			return err
		}
		for _, name := range []string{image.Ref(), ref.GetTagRef()} {
			index.Manifests = append(index.Manifests, v1.Descriptor{
				MediaType:   image.Descriptor.MediaType,
				Digest:      image.Descriptor.Digest,
				Size:        image.Descriptor.Size,
				Annotations: map[string]string{ctrdimages.AnnotationImageName: name},
			})
		}
		err = image.Walk(func(node *TreeNode, _ int) error {
			if !seen[node.Descriptor.Digest] {
				seen[node.Descriptor.Digest] = true
				blobs = append(blobs, node.Descriptor.Digest)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	layout, err := json.Marshal(v1.ImageLayout{Version: v1.ImageLayoutVersion})
	if err != nil {
		return err
	}
	if err := ts.WriteFileData(layout, v1.ImageLayoutFile); err != nil {
		return err
	}
	indexData, err := json.Marshal(index)
	if err != nil {
		return err
	}
	if err := ts.WriteFileData(indexData, v1.ImageIndexFile); err != nil {
		return err
	}
	for _, d := range blobs {
		name := path.Join(v1.ImageBlobsDir, d.Algorithm().String(), d.Encoded())
		if err := ts.WriteFileAs(path.Join(blobsRoot, d.Encoded()), name); err != nil {
			return err
		}
	}
	return nil
}

// hasAllBlobs tells whether every blob of the images, the image roots included, is in blobsRoot.
func hasAllBlobs(images []*TreeNode, blobsRoot string) bool {
	for _, image := range images {
		err := image.Walk(func(node *TreeNode, _ int) error {
			_, err := os.Stat(path.Join(blobsRoot, node.Descriptor.Digest.Encoded()))
			return err
		})
		if err != nil {
			return false
		}
	}
	return true
}

func generateImageLoadingManifestForApp(ctx context.Context, app App, blobsRoot string, options *LoadImageOptions) (imageLoadManifests []*imageLoadManifest, imageURIs []imageURI2RefCounter, layersMap map[string]string, err error) {
	layersMap = make(map[string]string)
	// Generate the image load manifests
	for _, imageRoot := range app.GetComposeRoot().Children {
		// Generate the image load manifest
		manifest, imageConfig, manifestErr := generateImageLoadManifest(ctx, imageRoot, blobsRoot, options)
		if manifestErr != nil {
			err = manifestErr
			break
		}
		imageLoadManifests = append(imageLoadManifests, manifest)
		var refCounter int
		if options.RefWithDigest {
			refCounter = 1
		} else {
			refCounter = len(manifest.RepoTags)
		}
		imageURIs = append(imageURIs, imageURI2RefCounter{
			URI:        imageRoot.Ref(),
			refCounter: refCounter,
		})
		for index, diffID := range imageConfig.RootFS.DiffIDs {
			// The first 12 characters of the diffID are used as a key to the layers map,
			// the map between the diffID and the layer distribution hash.
			layerID := diffID.Encoded()[:12]
			if _, ok := layersMap[layerID]; !ok {
				layersMap[layerID] = manifest.Layers[index]
			}
		}
	}
	return
}

func generateImageLoadManifest(
	ctx context.Context,
	imageTree *TreeNode,
	imageBlobsRootDir string,
	options *LoadImageOptions) (*imageLoadManifest, *v1.Image, error) {
	loadManifest := &imageLoadManifest{}
	imageRoot := imageTree

	for {
		imageRef, err := ParseImageRef(imageRoot.Ref())
		if err != nil {
			return nil, nil, err
		}
		loadManifest.RepoTags = append(loadManifest.RepoTags, imageRef.GetTagRef())
		if options.RefWithDigest {
			loadManifest.RepoTags = append(loadManifest.RepoTags, imageRoot.Ref())
		}
		if imageRoot.Type == BlobTypeImageManifest {
			break
		}

		switch imageRoot.Type {
		case BlobTypeImageIndex, BlobTypeSkopeoImageIndex:
			// ok
		default:
			return nil, nil, fmt.Errorf("invalid image type is specified: %s", imageRoot.Type)
		}

		if len(imageRoot.Children) != 1 {
			return nil, nil, fmt.Errorf("the specified image index has more than one manifest: %s", imageRoot.Ref())
		}
		imageRoot = imageRoot.Children[0]
	}

	b, err := ReadBlob(ctx, NewStoreBlobProvider(imageBlobsRootDir), imageRoot.Ref(), imageRoot.Descriptor.Digest, imageRoot.Descriptor.Size)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read image manifest blob: %w", err)
	}

	var imageManifest v1.Manifest
	err = json.Unmarshal(b, &imageManifest)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to unmarshal image manifest: %w", err)
	}

	var configNode *TreeNode
	for _, child := range imageRoot.Children {
		if child.Type == BlobTypeImageConfig {
			loadManifest.Config = child.Descriptor.Digest.Encoded()
			configNode = child
			continue
		}
	}
	for _, layer := range imageManifest.Layers {
		loadManifest.Layers = append(loadManifest.Layers, layer.Digest.Encoded())
	}

	if loadManifest.Config == "" {
		return nil, nil, fmt.Errorf("image config is not found")
	}

	b, err = ReadBlob(ctx, NewStoreBlobProvider(imageBlobsRootDir), configNode.Ref(), configNode.Descriptor.Digest, configNode.Descriptor.Size)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read image config blob: %w", err)
	}

	var imageConfig v1.Image
	err = json.Unmarshal(b, &imageConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to unmarshal image config: %w", err)
	}

	if options.ReadBlobsFromStore {
		loadManifest.LayersRoot = imageBlobsRootDir
	}

	return loadManifest, &imageConfig, nil
}

func getImageID(imageURIs []imageURI2RefCounter, imageIndex int, printWarning bool) string {
	if imageIndex < len(imageURIs) {
		return imageURIs[imageIndex].URI
	} else if printWarning {
		fmt.Printf("Warning: image index %d is out of range (max %d)\n", imageIndex, len(imageURIs))
	}
	return "unknown"
}

func adjustOptionsIfContainerd(ctx context.Context, client *client.Client, options *LoadImageOptions) bool {
	// Check if the docker daemon uses the containerd image store, which requires special handling when loading images.
	info, err := GetDockerInfo(ctx, client)
	if err != nil || info.Snapshotter() == "" {
		return false
	}
	// The containerd image store does not support loading image layers from an external directory,
	// thus, the image load will fail if `options.ReadBlobsFromStore` is set.
	options.ReadBlobsFromStore = false
	return true
}

func reportProgressIfContainerd(body io.ReadCloser, imageURIs []imageURI2RefCounter, reporter progress.Reporter[LoadImageProgress]) error {
	// Currently, dockerd using the containerd image store does not provide proper
	// progress reporting for image loads. As a workaround, parse the response body
	// and derive progress updates from messages emitted by the current dockerd implementation.
	//
	// In particular, progress is inferred from the "Loaded image:" message, which
	// indicates that an image has been imported successfully:
	// https://github.com/moby/moby/blob/88e3f1c86461a796a9164d4c7dde72e77339eae4/daemon/containerd/image_exporter.go#L394
	//
	// Proper progress support is being tracked in: https://github.com/moby/moby/issues/43910
	// Ongoing implementation: https://github.com/moby/moby/pull/50250
	// Revisit this logic once the proper progress reporting becomes available.
	dec := json.NewDecoder(body)

	for {
		var jm jsonmessage.JSONMessage
		// Decode the next message from the response body
		err := dec.Decode(&jm)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("failed to decode containerd response: %w", err)
		}
		if strings.HasPrefix(jm.Stream, "Error unpacking image") {
			return fmt.Errorf("error unpacking image: %s", jm.Stream)
		}
		if reporter != nil && strings.HasPrefix(jm.Stream, "Loaded image: ") {
			imageRef := strings.TrimPrefix(jm.Stream, "Loaded image: ")
			// Remove end line character if present
			imageRef = strings.TrimSuffix(imageRef, "\n")
			for indx, img := range imageURIs {
				// dockerd prints the familiar form of a name, e.g. without "docker.io/library/"
				if img.URI == imageRef || familiarRef(img.URI) == imageRef {
					reporter.Update(LoadImageProgress{
						State:   ImageLoadStateImageLoaded,
						ImageID: img.URI,
					})
					if indx < len(imageURIs)-1 {
						reporter.Update(LoadImageProgress{
							State:   ImageLoadStateImageLoading,
							ImageID: imageURIs[indx+1].URI,
						})
					}
					break
				}
			}
		}
	}
	return nil
}

func reportProgressIfDocker(ctx context.Context, body io.ReadCloser, imageURIs []imageURI2RefCounter, layersMap map[string]string, options *LoadImageOptions) error {
	var err error
	var last LoadImageProgress
	dec := json.NewDecoder(body)

	curImageIndex := 0
	curLayerID := ""
	// loadLayer reports the first message of a layer: its loading and, when that message already
	// completes the layer, as a small one's does, its syncing from then on.
	loadLayer := func(p *LoadImageProgress, jm *jsonmessage.JSONMessage) {
		curLayerID = jm.ID
		if _, ok := layersMap[curLayerID]; ok {
			p.ID = layersMap[curLayerID][:7]
		} else {
			p.ID = "unknown"
		}
		p.State = ImageLoadStateLayerLoading
		p.Current = jm.Progress.Current
		p.Total = jm.Progress.Total
		reportProgressIfEnabled(ctx, options, p, &last)
		if jm.Progress.Current == jm.Progress.Total {
			p.State = ImageLoadStateLayerSyncing
			reportProgressIfEnabled(ctx, options, p, &last)
		}
	}
	p := &LoadImageProgress{
		State:   ImageLoadStateImageWaiting,
		ImageID: imageURIs[curImageIndex].URI,
	}

	for {
		var jm jsonmessage.JSONMessage
		// Decode the next message from the response body
		if decodeErr := dec.Decode(&jm); decodeErr != nil {
			if decodeErr != io.EOF {
				// An error occurred while decoding the message, except for EOF
				err = decodeErr
			}
			break
		}
		if jm.Error != nil {
			err = fmt.Errorf("dockerd err: %s", jm.Error)
			break
		}

		switch p.State {
		case ImageLoadStateImageWaiting:
			{
				if jm.Progress == nil {
					if imageURIs[curImageIndex].refCounter--; imageURIs[curImageIndex].refCounter == 0 {
						p.State = ImageLoadStateImageExist
						reportProgressIfEnabled(ctx, options, p, &last)

						curImageIndex++
						curLayerID = ""
						p.State = ImageLoadStateImageWaiting
						p.ImageID = getImageID(imageURIs, curImageIndex, false)
					}
				} else {
					p.ImageID = getImageID(imageURIs, curImageIndex, true)
					loadLayer(p, &jm)
				}
			}
		case ImageLoadStateLayerLoading:
			{
				p.Current = jm.Progress.Current
				p.Total = jm.Progress.Total
				reportProgressIfEnabled(ctx, options, p, &last)
				if jm.Progress.Current == jm.Progress.Total {
					// Image layer files were extracted and written to filesystem, now fsyncing has started
					// Unfortunately, we cannot track progress of fsyncing, so we just report the state
					p.State = ImageLoadStateLayerSyncing
					reportProgressIfEnabled(ctx, options, p, &last)
				}
			}
		case ImageLoadStateLayerSyncing:
			{
				if jm.Progress == nil {
					if imageURIs[curImageIndex].refCounter--; imageURIs[curImageIndex].refCounter == 0 {
						// The last layer of the image is loaded when the image is.
						p.State = ImageLoadStateLayerLoaded
						p.Current, p.Total = 0, 0
						reportProgressIfEnabled(ctx, options, p, &last)
						p.State = ImageLoadStateImageLoaded
						reportProgressIfEnabled(ctx, options, p, &last)

						curImageIndex++
						curLayerID = ""
						p.ImageID = getImageID(imageURIs, curImageIndex, false)
						p.State = ImageLoadStateImageWaiting
					}

				} else if curLayerID != jm.ID {
					// A loaded layer carries no bytes: the install into containerd reports the time
					// it took there, and the printer reads a count as that.
					p.State = ImageLoadStateLayerLoaded
					p.Current, p.Total = 0, 0
					reportProgressIfEnabled(ctx, options, p, &last)

					loadLayer(p, &jm)
				}
			}
		}
	}
	return err
}

func familiarRef(ref string) string {
	named, err := distref.ParseNormalizedNamed(ref)
	if err != nil {
		return ref
	}
	return distref.FamiliarString(named)
}

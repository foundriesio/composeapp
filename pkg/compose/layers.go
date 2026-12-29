//go:build publish

package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/containerd/containerd/content"
	"github.com/containerd/containerd/content/local"
	"github.com/containerd/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/distribution"
	"github.com/docker/distribution/manifest"
	"github.com/docker/distribution/manifest/manifestlist"
	"github.com/docker/distribution/manifest/ocischema"
	"github.com/docker/distribution/manifest/schema2"
	"github.com/foundriesio/composeapp/internal"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type (
	// ArchManifestServices maps an architecture to the image manifest digest of each app service.
	ArchManifestServices map[string]map[string]digest.Digest
	// ImageReader reads image manifests and blobs by digest: from the store at a local directory,
	// if one is given and has them, and from the image's registry otherwise.
	ImageReader struct {
		local content.Provider
		// tags maps an image name with a tag to its digest, for the images named in the local store.
		tags  map[string]digest.Digest
		regc  internal.RegistryClient
		repos map[string]distribution.Repository
	}
	LayerMeta struct {
		Size        int64 `json:"size"`
		Usage       int64 `json:"usage"`
		ArchiveSize int64 `json:"archive_size,omitempty"`
	}
	ArchLayersMeta struct {
		FsBlockSize uint32                      `json:"fs_block_size"`
		Layers      map[digest.Digest]LayerMeta `json:"layers"`
	}
	LayersMeta map[string]ArchLayersMeta
)

// NewImageReader returns a reader that looks in the store at storeRoot first; an empty storeRoot
// means there is no local store.
func NewImageReader(storeRoot string) (*ImageReader, error) {
	r := &ImageReader{regc: internal.NewRegistryClient(), repos: map[string]distribution.Repository{}}
	if len(storeRoot) > 0 {
		store, err := local.NewStore(storeRoot)
		if err != nil {
			return nil, err
		}
		r.local = store
		if r.tags, err = readLocalTags(storeRoot); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Tag returns the digest of a tagged image that the local store names, and false if it names no such image.
func (r *ImageReader) Tag(ctx context.Context, image reference.NamedTagged) (digest.Digest, bool, error) {
	dgst, ok := r.tags[image.String()]
	if !ok {
		return "", false, nil
	}
	if b, err := r.readLocal(ctx, dgst); err != nil {
		return "", false, err
	} else if b == nil {
		return "", false, fmt.Errorf("the local store names image %s but lacks its manifest %s", image, dgst)
	}
	return dgst, true, nil
}

// Repo returns the registry repository of an image; the registry is first contacted here.
func (r *ImageReader) Repo(ctx context.Context, image reference.Named) (distribution.Repository, error) {
	if repo, ok := r.repos[image.Name()]; ok {
		return repo, nil
	}
	repo, err := r.regc.GetRepository(ctx, image)
	if err != nil {
		return nil, err
	}
	r.repos[image.Name()] = repo
	return repo, nil
}

// Manifest returns an image manifest and whether it was read from the local store.
func (r *ImageReader) Manifest(ctx context.Context, image reference.Named, dgst digest.Digest) (distribution.Manifest, bool, error) {
	b, err := r.readLocal(ctx, dgst)
	if err != nil {
		return nil, false, err
	}
	if b == nil {
		repo, err := r.Repo(ctx, image)
		if err != nil {
			return nil, false, err
		}
		manSvc, err := repo.Manifests(ctx)
		if err != nil {
			return nil, false, err
		}
		m, err := manSvc.Get(ctx, dgst)
		return m, false, err
	}
	var v struct {
		MediaType string            `json:"mediaType"`
		Manifests []json.RawMessage `json:"manifests"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, false, fmt.Errorf("invalid image manifest %s in the local store: %w", dgst, err)
	}
	// The media type is optional in an OCI manifest.
	if len(v.MediaType) == 0 {
		v.MediaType = v1.MediaTypeImageManifest
		if len(v.Manifests) > 0 {
			v.MediaType = v1.MediaTypeImageIndex
		}
	}
	m, _, err := distribution.UnmarshalManifest(v.MediaType, b)
	return m, true, err
}

// Blob returns an image blob, e.g. its config.
func (r *ImageReader) Blob(ctx context.Context, image reference.Named, dgst digest.Digest) ([]byte, error) {
	if b, err := r.readLocal(ctx, dgst); b != nil || err != nil {
		return b, err
	}
	repo, err := r.Repo(ctx, image)
	if err != nil {
		return nil, err
	}
	return repo.Blobs(ctx).Get(ctx, dgst)
}

// readLocal returns nil and no error if the blob is not in the local store.
func (r *ImageReader) readLocal(ctx context.Context, dgst digest.Digest) ([]byte, error) {
	if r.local == nil {
		return nil, nil
	}
	b, err := content.ReadBlob(ctx, r.local, v1.Descriptor{Digest: dgst})
	if errdefs.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest.FromBytes(b) != dgst {
		return nil, fmt.Errorf("blob %s in the local store does not match its digest", dgst)
	}
	return b, nil
}

func GetManifestService(ctx context.Context, regClient internal.RegistryClient, repoRef reference.Named) (distribution.ManifestService, error) {
	repo, err := regClient.GetRepository(ctx, repoRef)
	if err != nil {
		return nil, err
	}
	return repo.Manifests(ctx, nil)
}

func GetBlobService(ctx context.Context, regClient internal.RegistryClient, repoRef reference.Named) (distribution.BlobStore, error) {
	repo, err := regClient.GetRepository(ctx, repoRef)
	if err != nil {
		return nil, err
	}
	return repo.Blobs(ctx), nil
}

func GetLayers(ctx context.Context, images *ImageReader, services map[string]interface{}, archList []string) (map[string][]distribution.Descriptor, error) {
	svcImages := make(map[string]string)
	for svc, cfg := range services {
		svcCfg := cfg.(map[string]interface{})
		svcImages[svc] = svcCfg["image"].(string)
	}
	return GetAppLayersFromMap(ctx, images, svcImages, archList)
}

// imageArch returns the architecture stated in the image config.
func imageArch(ctx context.Context, images *ImageReader, imageRef reference.Named, configDigest digest.Digest) (string, error) {
	b, err := images.Blob(ctx, imageRef, configDigest)
	if err != nil {
		return "", err
	}
	config := make(map[string]interface{})
	if err := json.Unmarshal(b, &config); err != nil {
		return "", err
	}
	return config["architecture"].(string), nil
}

func GetAppLayersFromMap(ctx context.Context, images *ImageReader, svcImages map[string]string, archList []string) (map[string][]distribution.Descriptor, error) {
	isInArchList := func(arch string) bool {
		return len(archList) == 0 || slices.Contains(archList, arch)
	}

	// Get manifests per architecture and per image, for one architecture there should be one manifest for each service image
	// One image might have two or more manifests per the same architecture, it's odd, but is true, see nginx's manifest list
	// Thus, we have to create a map of maps, arch -> service -> manifest-digest, to avoid inclusion
	// more than manifest per image and per architecture
	archToManifestList := make(ArchManifestServices)
	svcRefs := make(map[string]reference.Named)
	for svc, image := range svcImages {
		imageRef, err := reference.ParseNamed(image)
		if err != nil {
			return nil, err
		}
		svcRefs[svc] = imageRef

		indexManifest, _, err := images.Manifest(ctx, imageRef, imageRef.(reference.Canonical).Digest())
		if err != nil {
			return nil, err
		}

		populateFromList := func(manifestList *manifestlist.DeserializedManifestList) {
			for _, manifest := range manifestList.Manifests {
				if !isInArchList(manifest.Platform.Architecture) {
					slog.Debug("skip image manifest with non-target architecture", "image", image, "manifest", manifest.Digest, "arch", manifest.Platform.Architecture)
					continue
				}
				if manifest.Platform.OS != "linux" {
					slog.Debug("skip image manifest with non-linux OS", "image", image, "manifest", manifest.Digest, "os", manifest.Platform.OS)
					continue
				}
				if _, ok := archToManifestList[manifest.Platform.Architecture]; !ok {
					archToManifestList[manifest.Platform.Architecture] = make(map[string]digest.Digest)
				}
				if d, ok := archToManifestList[manifest.Platform.Architecture][svc]; ok {
					if d != manifest.Digest {
						fmt.Printf("  |-> WARNING: image %s has more than one manifest for architecture %s,"+
							" only one will be included in the layers report: %s\n", image, manifest.Platform.Architecture, d)
					}
				}
				archToManifestList[manifest.Platform.Architecture][svc] = manifest.Digest
			}
		}

		populateFromManifest := func(configDigest digest.Digest) error {
			arch, err := imageArch(ctx, images, imageRef, configDigest)
			if err != nil {
				return err
			}
			if _, ok := archToManifestList[arch]; !ok {
				archToManifestList[arch] = make(map[string]digest.Digest)
			}
			imageDigest := imageRef.(reference.Canonical).Digest()
			if d, ok := archToManifestList[arch][svc]; ok {
				if d != imageDigest {
					fmt.Printf("  |-> WARNING: found more than one manifest for image %s of architecture %s,"+
						" only one will be included in the layers report: %s\n", image, arch, d)
				}
			}
			archToManifestList[arch][svc] = imageDigest
			return nil
		}

		switch im := indexManifest.(type) {
		case *manifestlist.DeserializedManifestList:
			populateFromList(im)
		case *schema2.DeserializedManifest:
			err = populateFromManifest(im.Config.Digest)
		case *ocischema.DeserializedManifest:
			err = populateFromManifest(im.Config.Digest)
		default:
			return nil, fmt.Errorf("unexpected type of image manifest; image: %s, type: %T", imageRef.(reference.Canonical).String(), indexManifest)
		}
		if err != nil {
			return nil, err
		}
	}

	appLayers := make(map[string]map[string]distribution.Descriptor)
	expectedManNumber := len(svcImages)
	for arch, manifests := range archToManifestList {
		// Shortlist architectures, we need to include only architectures for which there is one manifest per each service image
		if len(manifests) != expectedManNumber {
			fmt.Printf("  |-> exclude  %s architecture, some of the app images (%d images) don't have manifest for it\n", arch, expectedManNumber-len(manifests))
			delete(archToManifestList, arch)
			continue
		}

		if !isInArchList(arch) {
			fmt.Printf("  |-> exclude  %s architecture since it's not in a list of the factory supported architectures: %q\n", arch, archList)
			delete(archToManifestList, arch)
			continue
		}

		fmt.Printf("  |-> getting app layers for architecture: %s\n", arch)

		// we use map instead of slice/array of Descriptor in order to avoid layer duplication since
		// different images can consist of the same layers (layer intersection across images)
		appLayers[arch] = make(map[string]distribution.Descriptor)
		for svc, d := range manifests {
			manifest, _, err := images.Manifest(ctx, svcRefs[svc], d)
			if err != nil {
				return nil, err
			}
			var layers []distribution.Descriptor
			switch v := manifest.(type) {
			case *schema2.DeserializedManifest:
				layers = v.Layers
			case *ocischema.DeserializedManifest:
				layers = v.Layers
			default:
				return nil, fmt.Errorf("unsupport manifest type: %T", manifest)
			}
			for _, layer := range layers {
				appLayers[arch][layer.Digest.Encoded()] = layer
			}
		}
	}

	// now we need to sort layers in order to get consistent hash if app layers don't change
	sortedAppLayers := make(map[string][]distribution.Descriptor)

	for arch, layers := range appLayers {
		sortedLayerHashes := make([]string, len(layers))
		var indx int
		for layerHash := range layers {
			sortedLayerHashes[indx] = layerHash
			indx++
		}
		sort.Strings(sortedLayerHashes)

		sortedAppLayers[arch] = make([]distribution.Descriptor, len(layers))
		for ii, hash := range sortedLayerHashes {
			sortedAppLayers[arch][ii] = layers[hash]
		}
	}

	return sortedAppLayers, nil
}

func ComposeAppLayersManifest(arch string, layers []distribution.Descriptor) (distribution.Manifest, *distribution.Descriptor, error) {
	platform := v1.Platform{
		Architecture: arch,
		// OS:           "LMP", make manifest a bit smaller until the updated aklite is installed on every device
	}

	manifestDef := struct {
		manifest.Versioned
		Platform    *v1.Platform              `json:"platform"`
		Layers      []distribution.Descriptor `json:"layers"`
		Annotations map[string]string         `json:"annotations"`
	}{
		Versioned: manifest.Versioned{
			SchemaVersion: 2,
			MediaType:     v1.MediaTypeImageIndex,
		},
		Platform: &platform,
		Layers:   layers,
		Annotations: map[string]string{
			"compose-app-layers": "v1",
		},
	}
	manifestJson, err := json.Marshal(manifestDef)
	if err != nil {
		return nil, nil, err
	}

	// Convert the custom manifest that breaks the OCI image specification into the type that the distribution
	// functionality understands. Use the json unmarshalling functionality for it.
	dm := manifestlist.DeserializedManifestList{}
	err = dm.UnmarshalJSON(manifestJson)
	if err != nil {
		return nil, nil, err
	}
	return dm, &distribution.Descriptor{
		MediaType: dm.MediaType,
		Size:      int64(len(manifestJson)),
		Digest:    digest.FromBytes(manifestJson),
		Platform:  manifestDef.Platform,
	}, nil
}

func PostAppLayersManifests(ctx context.Context, appRef string, layers map[string][]distribution.Descriptor, dryRun bool) ([]distribution.Descriptor, error) {
	// sort layer lists by arch

	manifestDescArchs := make([]string, len(layers))
	var ii int
	for arch := range layers {
		manifestDescArchs[ii] = arch
		ii++
	}

	sort.Strings(manifestDescArchs)

	regClient := internal.NewRegistryClient()

	ref, err := reference.ParseNormalizedNamed(appRef)
	if err != nil {
		return nil, err
	}

	manSvc, err := GetManifestService(ctx, regClient, ref)
	if err != nil {
		return nil, err
	}

	ii = 0
	manDescrs := make([]distribution.Descriptor, len(layers))
	for _, arch := range manifestDescArchs {
		manifest, desc, err := ComposeAppLayersManifest(arch, layers[arch])
		if err != nil {
			return nil, err
		}
		if dryRun {
			fmt.Printf("  |-> skipping layer manifest publishing for dryrun\n")
		} else {
			fmt.Printf("  |-> posting a layer manifest for architecture: %s...", arch)
			digest, err := manSvc.Put(ctx, manifest, distribution.WithTag("layers-"+arch+(desc.Digest.Hex())[:7]))
			if err != nil {
				return nil, err
			}
			if digest.Encoded() != (*desc).Digest.Encoded() {
				return nil, fmt.Errorf("digest of the posted manifest doesn't match to the composed manifest digest")
			}
			fmt.Printf("OK |-> digest: %s\n", digest)
			manDescrs[ii] = *desc
		}
		ii++
	}
	return manDescrs, nil
}

func GetAppLayersMeta(layersMetaFile string, appLayers map[string][]distribution.Descriptor) ([]byte, error) {
	var layersMeta LayersMeta
	appLayersMeta := LayersMeta{}

	fmt.Println("== Parsing all apps layers metadata...")
	if b, err := os.ReadFile(layersMetaFile); err == nil {
		if err := json.Unmarshal(b, &layersMeta); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}

	fmt.Println("== Getting App layers metadata...")
	for arch, layers := range appLayers {
		if _, exists := layersMeta[arch]; !exists {
			return nil, fmt.Errorf("no metadata about app layers of the given arch: %s", arch)
		}
		appLayersMeta[arch] = ArchLayersMeta{FsBlockSize: layersMeta[arch].FsBlockSize, Layers: map[digest.Digest]LayerMeta{}}
		for _, l := range layers {
			if _, exists := layersMeta[arch].Layers[l.Digest]; !exists {
				return nil, fmt.Errorf("app layer hasn't been built;"+
					" one of the App images must have been changed since tagging and before pinning;"+
					" layer digest: %s", l.Digest)
			}
			appLayersMeta[arch].Layers[l.Digest] = LayerMeta{
				// Layer's diff size (diff = layer's part of rootfs )
				Size: layersMeta[arch].Layers[l.Digest].Size,
				// Disk usage by the layer's data (rootfs) and metadata
				Usage: layersMeta[arch].Layers[l.Digest].Usage,
				// Layer's archive/blob size
				ArchiveSize: l.Size,
			}
		}
	}
	return json.Marshal(appLayersMeta)
}

// readLocalTags reads the image names that the OCI index at the root of a store gives its images, as buildx
// writes them. It returns nothing if there is no index.
func readLocalTags(storeRoot string) (map[string]digest.Digest, error) {
	indexFile := filepath.Join(storeRoot, "index.json")
	b, err := os.ReadFile(indexFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var index v1.Index
	if err := json.Unmarshal(b, &index); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", indexFile, err)
	}
	tags := map[string]digest.Digest{}
	for _, m := range index.Manifests {
		named, err := reference.ParseNormalizedNamed(m.Annotations["io.containerd.image.name"])
		if err != nil {
			continue
		}
		if dgst, ok := tags[named.String()]; ok && dgst != m.Digest {
			return nil, fmt.Errorf("%s names image %s twice with different digests", indexFile, named)
		}
		tags[named.String()] = m.Digest
	}
	return tags, nil
}

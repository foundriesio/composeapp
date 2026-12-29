//go:build publish

package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/containerd/containerd/content"
	"github.com/containerd/containerd/content/local"
	"github.com/containerd/containerd/errdefs"
	"github.com/docker/distribution"
	"github.com/docker/distribution/manifest"
	"github.com/docker/distribution/manifest/ocischema"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type (
	AppManifest struct {
		ocischema.Manifest
		// ArtifactType is the IANA media type of the artifact this schema refers to.
		ArtifactType string `json:"artifactType,omitempty"`
		// This field breaks the OCI image specification. It should be removed once all devices switch to version >= v93
		Manifests []distribution.Descriptor `json:"manifests,omitempty"`
	}
	ManifestBuilder struct {
		bs       BlobStore
		manifest AppManifest
	}
	// BlobStore is where publish puts an app's blobs: a registry repository or a local store.
	BlobStore interface {
		Stat(ctx context.Context, dgst digest.Digest) (distribution.Descriptor, error)
		Put(ctx context.Context, mediaType string, p []byte) (distribution.Descriptor, error)
	}
	dirBlobStore struct {
		store content.Store
	}
)

var (
	AppManifestTemplate = AppManifest{
		Manifest: ocischema.Manifest{
			Versioned: manifest.Versioned{
				SchemaVersion: 2,
				MediaType:     v1.MediaTypeImageManifest,
			},
			// Set the empty descriptor for the config as the specification guides
			// https://github.com/opencontainers/image-spec/blob/main/manifest.md#guidance-for-an-empty-descriptor
			Config: distribution.Descriptor{
				MediaType: v1.DescriptorEmptyJSON.MediaType,
				Digest:    v1.DescriptorEmptyJSON.Digest,
				Size:      v1.DescriptorEmptyJSON.Size,
			},
			Annotations: map[string]string{"compose-app": "v1"},
		},
		ArtifactType: "application/vnd.fio+compose-app",
	}
)

func NewManifestBuilder(bs BlobStore) distribution.ManifestBuilder {
	return &ManifestBuilder{
		bs:       bs,
		manifest: AppManifestTemplate,
	}
}

func (mb *ManifestBuilder) Build(ctx context.Context) (distribution.Manifest, error) {
	_, err := mb.bs.Stat(ctx, mb.manifest.Config.Digest)
	switch err {
	case nil:
		// Config blob is present in the blob store
		return fromStruct(mb.manifest)
	case distribution.ErrBlobUnknown:
		// nop
	default:
		return nil, err
	}
	// Add config to the blob store
	_, err = mb.bs.Put(ctx, mb.manifest.Config.MediaType, v1.DescriptorEmptyJSON.Data)
	if err != nil {
		return nil, err
	}
	return fromStruct(mb.manifest)
}

// AppendReference adds a reference to the current ManifestBuilder.
func (mb *ManifestBuilder) AppendReference(d distribution.Describable) error {
	mb.manifest.Layers = append(mb.manifest.Layers, d.Descriptor())
	return nil
}

// References returns the current references added to this builder.
func (mb *ManifestBuilder) References() []distribution.Descriptor {
	return mb.manifest.Layers
}

func (mb *ManifestBuilder) SetLayerMetaManifests(manifests []distribution.Descriptor) {
	mb.manifest.Manifests = manifests
}

func fromStruct(m AppManifest) (*ocischema.DeserializedManifest, error) {
	canonical, err := json.MarshalIndent(&m, "", "   ")
	if err != nil {
		return nil, err
	}

	dm := ocischema.DeserializedManifest{}
	err = dm.UnmarshalJSON(canonical)
	if err != nil {
		return nil, err
	}
	return &dm, err
}

// NewDirBlobStore returns a BlobStore that keeps blobs in the local store at root.
func NewDirBlobStore(root string) (BlobStore, error) {
	store, err := local.NewStore(root)
	if err != nil {
		return nil, err
	}
	return dirBlobStore{store: store}, nil
}

func (s dirBlobStore) Stat(ctx context.Context, dgst digest.Digest) (distribution.Descriptor, error) {
	info, err := s.store.Info(ctx, dgst)
	if errdefs.IsNotFound(err) {
		return distribution.Descriptor{}, distribution.ErrBlobUnknown
	}
	if err != nil {
		return distribution.Descriptor{}, err
	}
	return distribution.Descriptor{Digest: dgst, Size: info.Size}, nil
}

// Put reports the media type a registry reports for an uploaded blob, whatever the caller passed,
// so an app gets the same manifest and digest in a local store as in a registry.
func (s dirBlobStore) Put(ctx context.Context, _ string, p []byte) (distribution.Descriptor, error) {
	dgst := digest.FromBytes(p)
	size := int64(len(p))
	err := content.WriteBlob(ctx, s.store, dgst.String(), bytes.NewReader(p), v1.Descriptor{Digest: dgst, Size: size})
	if err != nil {
		return distribution.Descriptor{}, err
	}
	return distribution.Descriptor{MediaType: "application/octet-stream", Digest: dgst, Size: size}, nil
}

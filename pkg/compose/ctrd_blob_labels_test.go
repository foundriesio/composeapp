package compose

import (
	"bytes"
	"context"
	"maps"
	"testing"

	"github.com/containerd/containerd/content"
	"github.com/containerd/containerd/content/local"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// memLabelStore keeps a local content store's labels in memory.
type memLabelStore struct {
	labels map[digest.Digest]map[string]string
}

func (s *memLabelStore) Get(d digest.Digest) (map[string]string, error) {
	return maps.Clone(s.labels[d]), nil
}

func (s *memLabelStore) Set(d digest.Digest, labels map[string]string) error {
	s.labels[d] = maps.Clone(labels)
	return nil
}

func (s *memLabelStore) Update(d digest.Digest, update map[string]string) (map[string]string, error) {
	labels := s.labels[d]
	if labels == nil {
		labels = map[string]string{}
	}
	for k, v := range update {
		if v == "" {
			delete(labels, k)
		} else {
			labels[k] = v
		}
	}
	s.labels[d] = labels
	return maps.Clone(labels), nil
}

func TestWriteLabeledBlob(t *testing.T) {
	const (
		sourceLabel = "containerd.io/distribution.source.ghcr.io"
		configLabel = "containerd.io/gc.ref.content.config"
	)
	data := []byte(`{"schemaVersion":2}`)
	desc := ocispec.Descriptor{Digest: digest.FromBytes(data), Size: int64(len(data))}
	tests := []struct {
		name     string
		existing map[string]string // labels of the blob already in the store; nil: not there
		labels   map[string]string
		want     map[string]string
	}{
		{
			name:   "new blob gets the labels",
			labels: map[string]string{configLabel: "sha256:c"},
			want:   map[string]string{configLabel: "sha256:c"},
		},
		{
			// A manifest dockerd on overlay2 left without gc.ref labels.
			name:     "existing blob gets the labels next to its own",
			existing: map[string]string{sourceLabel: "foundriesio/busybox"},
			labels:   map[string]string{configLabel: "sha256:c"},
			want:     map[string]string{sourceLabel: "foundriesio/busybox", configLabel: "sha256:c"},
		},
		{
			name:     "existing label is replaced by the one written",
			existing: map[string]string{configLabel: "sha256:old"},
			labels:   map[string]string{configLabel: "sha256:c"},
			want:     map[string]string{configLabel: "sha256:c"},
		},
		{
			name:     "no labels leave the existing blob as it is",
			existing: map[string]string{sourceLabel: "foundriesio/busybox"},
			want:     map[string]string{sourceLabel: "foundriesio/busybox"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cs, err := local.NewLabeledStore(t.TempDir(), &memLabelStore{labels: map[digest.Digest]map[string]string{}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.existing != nil {
				if err := content.WriteBlob(ctx, cs, "existing", bytes.NewReader(data), desc,
					content.WithLabels(tc.existing)); err != nil {
					t.Fatal(err)
				}
			}
			if err := writeLabeledBlob(ctx, cs, bytes.NewReader(data), desc, tc.labels); err != nil {
				t.Fatal(err)
			}
			info, err := cs.Info(ctx, desc.Digest)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(info.Labels, tc.want) {
				t.Fatalf("labels %v, want %v", info.Labels, tc.want)
			}
		})
	}
}

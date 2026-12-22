package compose

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/pkg/jsonmessage"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestLoadImages(t *testing.T) {
	t.Skip("TODO: we need to have the docker client and daemon mocks to test this function")
}

// collectingReporter keeps every update, for tests of what the parsers emit; a saturated one
// drops every update that may be dropped and keeps only those that wait for room.
type collectingReporter struct {
	got       []LoadImageProgress
	saturated bool
}

func (r *collectingReporter) Start(func(*LoadImageProgress)) {}
func (r *collectingReporter) Update(p LoadImageProgress) bool {
	if r.saturated {
		return false
	}
	r.got = append(r.got, p)
	return true
}
func (r *collectingReporter) Send(_ context.Context, p LoadImageProgress) { r.got = append(r.got, p) }
func (r *collectingReporter) Stop(bool)                                   {}

func dockerLoadStream(t *testing.T, msgs []jsonmessage.JSONMessage) io.ReadCloser {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	for _, m := range msgs {
		if err := enc.Encode(m); err != nil {
			t.Fatal(err)
		}
	}
	return io.NopCloser(strings.NewReader(b.String()))
}

// TestReportProgressIfDockerLoadedCarriesNoBytes: the bytes dockerd reports for a layer end with
// its syncing event; the loaded event, like the image loaded one, carries none, so that a reader
// of the loaded event does not take the last byte count for a time.
func TestReportProgressIfDockerLoadedCarriesNoBytes(t *testing.T) {
	progress := func(id string, cur, total int64) jsonmessage.JSONMessage {
		return jsonmessage.JSONMessage{ID: id, Progress: &jsonmessage.JSONProgress{Current: cur, Total: total}}
	}
	body := dockerLoadStream(t, []jsonmessage.JSONMessage{
		progress("l1", 10, 100), progress("l1", 100, 100),
		progress("l2", 5, 50), progress("l2", 50, 50),
		{Stream: "Loaded image: img\n"},
	})
	reporter := &collectingReporter{}
	layers := map[string]string{"l1": "aaaaaaaaaaaa", "l2": "bbbbbbbbbbbb"}
	err := reportProgressIfDocker(context.Background(), body, []imageURI2RefCounter{{URI: "img", refCounter: 1}}, layers, &LoadImageOptions{ProgressReporter: reporter})
	if err != nil {
		t.Fatal(err)
	}
	type ev struct {
		state      ImageLoadState
		id         string
		cur, total int64
	}
	var got []ev
	for _, p := range reporter.got {
		got = append(got, ev{p.State, p.ID, p.Current, p.Total})
	}
	want := []ev{
		{ImageLoadStateLayerLoading, "aaaaaaa", 10, 100},
		{ImageLoadStateLayerLoading, "aaaaaaa", 100, 100},
		{ImageLoadStateLayerSyncing, "aaaaaaa", 100, 100},
		{ImageLoadStateLayerLoaded, "aaaaaaa", 0, 0},
		{ImageLoadStateLayerLoading, "bbbbbbb", 5, 50},
		{ImageLoadStateLayerLoading, "bbbbbbb", 50, 50},
		{ImageLoadStateLayerSyncing, "bbbbbbb", 50, 50},
		{ImageLoadStateLayerLoaded, "bbbbbbb", 0, 0},
		{ImageLoadStateImageLoaded, "bbbbbbb", 0, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events %+v, want %+v", len(got), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestReportProgressIfDockerStateChangesWaitForRoom: a saturated reporter loses the samples of a
// layer (its loading at 20 of 100 bytes) but none of the state changes: its first loading
// sample, its loading complete, and the last layer's loaded event included.
func TestReportProgressIfDockerStateChangesWaitForRoom(t *testing.T) {
	progress := func(id string, cur, total int64) jsonmessage.JSONMessage {
		return jsonmessage.JSONMessage{ID: id, Progress: &jsonmessage.JSONProgress{Current: cur, Total: total}}
	}
	body := dockerLoadStream(t, []jsonmessage.JSONMessage{
		progress("l1", 10, 100), progress("l1", 20, 100), progress("l1", 100, 100),
		progress("l2", 50, 50),
		{Stream: "Loaded image: img\n"},
	})
	reporter := &collectingReporter{saturated: true}
	layers := map[string]string{"l1": "aaaaaaaaaaaa", "l2": "bbbbbbbbbbbb"}
	err := reportProgressIfDocker(context.Background(), body, []imageURI2RefCounter{{URI: "img", refCounter: 1}}, layers, &LoadImageOptions{ProgressReporter: reporter})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range reporter.got {
		got = append(got, string(p.State)+" "+p.ID)
	}
	want := []string{
		"image-load:layer:loading aaaaaaa", "image-load:layer:loading aaaaaaa", "image-load:layer:syncing aaaaaaa",
		"image-load:layer:loaded aaaaaaa",
		"image-load:layer:loading bbbbbbb", "image-load:layer:syncing bbbbbbb", "image-load:layer:loaded bbbbbbb",
		"image-load:image:loaded bbbbbbb",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got events\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestReportProgressIfDockerOneMessageLayers: a layer dockerd loads in one message, the first of
// the image or not, is syncing from then on, so that the image's loaded line finds no loading.
func TestReportProgressIfDockerOneMessageLayers(t *testing.T) {
	progress := func(id string, cur, total int64) jsonmessage.JSONMessage {
		return jsonmessage.JSONMessage{ID: id, Progress: &jsonmessage.JSONProgress{Current: cur, Total: total}}
	}
	body := dockerLoadStream(t, []jsonmessage.JSONMessage{
		progress("l1", 50, 50), progress("l2", 5, 5), {Stream: "Loaded image: img\n"},
	})
	reporter := &collectingReporter{}
	layers := map[string]string{"l1": "aaaaaaaaaaaa", "l2": "bbbbbbbbbbbb"}
	err := reportProgressIfDocker(context.Background(), body, []imageURI2RefCounter{{URI: "img", refCounter: 1}}, layers, &LoadImageOptions{ProgressReporter: reporter})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range reporter.got {
		got = append(got, string(p.State)+" "+p.ID)
	}
	want := []string{
		"image-load:layer:loading aaaaaaa", "image-load:layer:syncing aaaaaaa", "image-load:layer:loaded aaaaaaa",
		"image-load:layer:loading bbbbbbb", "image-load:layer:syncing bbbbbbb", "image-load:layer:loaded bbbbbbb",
		"image-load:image:loaded bbbbbbb",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got events\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestWriteOCILayout: each image is named by its pinned reference and by its short digest tag, both
// on the root of the image as published, and a blob that two images share is written once.
func TestWriteOCILayout(t *testing.T) {
	blobsRoot := t.TempDir()
	blob := func(content string) *ocispec.Descriptor {
		d := digest.FromString(content)
		if err := os.WriteFile(filepath.Join(blobsRoot, d.Encoded()), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return &ocispec.Descriptor{Digest: d, Size: int64(len(content))}
	}
	image := func(repo, name string, shared *ocispec.Descriptor) *TreeNode {
		index, manifest := blob(name+" index"), blob(name+" manifest")
		index.MediaType = ocispec.MediaTypeImageIndex
		index.URLs = []string{repo + "@" + index.Digest.String()}
		return &TreeNode{Descriptor: index, Type: BlobTypeImageIndex, Children: []*TreeNode{{
			Descriptor: manifest, Type: BlobTypeImageManifest, Children: []*TreeNode{
				{Descriptor: blob(name + " config"), Type: BlobTypeImageConfig},
				{Descriptor: shared, Type: BlobTypeImageLayer},
			}}}}
	}
	shared := blob("shared layer")
	images := []*TreeNode{image("registry:5000/factory/one", "one", shared), image("registry:5000/factory/two", "two", shared)}

	if !hasAllBlobs(images, blobsRoot) {
		t.Fatal("hasAllBlobs: got false for a complete store")
	}
	noRoot := image("registry:5000/factory/three", "three", shared)
	if err := os.Remove(filepath.Join(blobsRoot, noRoot.Descriptor.Digest.Encoded())); err != nil {
		t.Fatal(err)
	}
	if hasAllBlobs([]*TreeNode{noRoot}, blobsRoot) {
		t.Fatal("hasAllBlobs: got true for an image whose root is not in the store")
	}

	ts := NewTarStreamer()
	errCh := make(chan error, 1)
	go func() {
		err := writeOCILayout(ts, images, blobsRoot)
		ts.CloseWithError(err)
		errCh <- err
	}()
	files := map[string]string{}
	tr := tar.NewReader(ts.Reader())
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := files[hdr.Name]; dup {
			t.Fatalf("%s is written twice", hdr.Name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = string(b)
	}
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}

	// oci-layout, index.json, and per image an index, a manifest and a config, plus the shared layer
	if len(files) != 9 {
		t.Fatalf("got %d files, want 9: %v", len(files), files)
	}
	if files["blobs/sha256/"+shared.Digest.Encoded()] != "shared layer" {
		t.Fatalf("the shared layer is missing or differs")
	}
	if files[ocispec.ImageLayoutFile] != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("oci-layout: got %s", files[ocispec.ImageLayoutFile])
	}
	var index ocispec.Index
	if err := json.Unmarshal([]byte(files[ocispec.ImageIndexFile]), &index); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range index.Manifests {
		if m.MediaType != ocispec.MediaTypeImageIndex || len(m.URLs) != 0 {
			t.Fatalf("unexpected descriptor: %+v", m)
		}
		got = append(got, m.Annotations["io.containerd.image.name"]+" -> "+m.Digest.String())
	}
	var want []string
	for _, img := range images {
		d := img.Descriptor.Digest
		repo := strings.SplitN(img.Ref(), "@", 2)[0]
		want = append(want, img.Ref()+" -> "+d.String(), repo+":"+d.Encoded()[:7]+" -> "+d.String())
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("image names:\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestReportProgressIfContainerdFamiliarName: dockerd reports a Docker Hub image by its familiar name.
func TestReportProgressIfContainerdFamiliarName(t *testing.T) {
	uri := "docker.io/library/busybox@sha256:" + strings.Repeat("a", 64)
	body := dockerLoadStream(t, []jsonmessage.JSONMessage{
		{Stream: "Loaded image: busybox@sha256:" + strings.Repeat("a", 64) + "\n"},
	})
	r := &collectingReporter{}
	if err := reportProgressIfContainerd(body, []imageURI2RefCounter{{URI: uri}}, r); err != nil {
		t.Fatal(err)
	}
	if len(r.got) != 1 || r.got[0].State != ImageLoadStateImageLoaded || r.got[0].ImageID != uri {
		t.Fatalf("got %+v, want one image loaded update for %s", r.got, uri)
	}
}

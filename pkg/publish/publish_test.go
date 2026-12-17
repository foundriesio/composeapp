package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/foundriesio/composeapp/pkg/compose/v1"
	"github.com/opencontainers/go-digest"
	"github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// TestPublishFromAnotherDir: the bundle is taken from the given app directory, not from the current one.
func TestPublishFromAnotherDir(t *testing.T) {
	store := t.TempDir()
	image := "no-such-registry.invalid/img@" + addImage(t, store).String()

	appDir := t.TempDir()
	composeFile := filepath.Join(appDir, "docker-compose.yml")
	writeFile(t, composeFile, fmt.Sprintf("services:\n  main:\n    image: %s\n    env_file: app.env\n", image))
	writeFile(t, filepath.Join(appDir, "app.env"), "A=1\n")
	digestFile := filepath.Join(t.TempDir(), "digest")

	if err := DoPublish(context.Background(), "app", appDir, composeFile, "localhost/app", digestFile,
		false, []string{"arm64"}, nil, "", false, store); err != nil {
		t.Fatal(err)
	}

	appDigest, err := os.ReadFile(digestFile)
	if err != nil {
		t.Fatal(err)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(readBlob(t, store, digest.Digest(appDigest)), &manifest); err != nil {
		t.Fatal(err)
	}
	index := manifest.Layers[0].Annotations[v1.AnnotationKeyAppBundleIndexDigest]
	var files map[string]string
	if err := json.Unmarshal(readBlob(t, store, digest.Digest(index)), &files); err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["docker-compose.yml"] == "" || files["app.env"] != digest.FromString("A=1\n").String() {
		t.Fatalf("unexpected bundle files: %v", files)
	}
}

// addImage adds a single-platform image index to the store and returns its digest.
func addImage(t *testing.T, store string) digest.Digest {
	platform := ocispec.Platform{OS: "linux", Architecture: "arm64"}
	versioned := specs.Versioned{SchemaVersion: 2}
	config := addBlob(t, store, ocispec.MediaTypeImageConfig, ocispec.Image{Platform: platform})
	manifest := addBlob(t, store, ocispec.MediaTypeImageManifest, ocispec.Manifest{
		Versioned: versioned, MediaType: ocispec.MediaTypeImageManifest, Config: config, Layers: []ocispec.Descriptor{}})
	manifest.Platform = &platform
	return addBlob(t, store, ocispec.MediaTypeImageIndex, ocispec.Index{
		Versioned: versioned, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{manifest}}).Digest
}

func addBlob(t *testing.T, store string, mediaType string, v any) ocispec.Descriptor {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	desc := ocispec.Descriptor{MediaType: mediaType, Digest: digest.FromBytes(b), Size: int64(len(b))}
	writeFile(t, filepath.Join(store, "blobs", "sha256", desc.Digest.Encoded()), string(b))
	return desc
}

func readBlob(t *testing.T, store string, dgst digest.Digest) []byte {
	b, err := os.ReadFile(filepath.Join(store, "blobs", "sha256", dgst.Encoded()))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path, content string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCreateTgzIndexesRegularFilesOnly(t *testing.T) {
	appDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(appDir, "docker-compose.yml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "file"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/python3", filepath.Join(appDir, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(appDir, "file"), filepath.Join(appDir, "hardlink")); err != nil {
		t.Fatal(err)
	}

	_, index, err := createTgz([]byte("services: {}\n"), appDir)
	if err != nil {
		t.Fatal(err)
	}
	// Of two hard links, the archive holds the first one as the file.
	_, hasFile := index["file"]
	_, hasHardlink := index["hardlink"]
	if _, hasSymlink := index["symlink"]; hasSymlink || hasFile == hasHardlink || len(index) != 2 {
		t.Fatalf("unexpected index: %v", index)
	}
}

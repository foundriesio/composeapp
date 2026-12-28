package compose

import (
	"errors"
	"testing"

	"github.com/docker/docker/api/types/image"
	"github.com/opencontainers/go-digest"
)

func TestDockerLoadSize(t *testing.T) {
	base, other, a, b := sizingLayer("base", 100), sizingLayer("other", 200), sizingLayer("a", 10), sizingLayer("b", 20)
	blobs := map[digest.Digest][]byte{}
	one, two := sizingImage(t, blobs, "one", true, base, a), sizingImage(t, blobs, "two", true, base, b)
	// The same layer as in "one", on another parent: unpacked again, kept compressed once.
	three := sizingImage(t, blobs, "three", true, other, a)
	app := &sizingApp{root: &TreeNode{Children: []*TreeNode{one, two, three}}}
	installed := func(refs ...string) *InstalledImagesInfo {
		info := &InstalledImagesInfo{InstalledImageRefs: map[string]string{}}
		for _, ref := range refs {
			info.InstalledImageRefs[ref] = "id"
		}
		return info
	}
	shortTag := "registry.example/factory/one:" + one.Descriptor.Digest.Encoded()[:7]
	// All three installed, "one" as dockerd lists an image on the containerd image store.
	listed := func(available bool) *InstalledImagesInfo {
		info := installed(two.Ref(), three.Ref())
		info.InstalledImageRefs[one.Ref()] = "one"
		info.InstalledImages = map[string]image.Summary{"one": {Manifests: []image.ManifestSummary{
			{Kind: image.ManifestKindAttestation, Available: true},
			{Kind: image.ManifestKindImage, Available: available},
		}}}
		return info
	}

	// The unpacked size of a layer is three times its size here.
	for _, tc := range []struct {
		name      string
		installed *InstalledImagesInfo
		ctrdStore bool
		want      int64
	}{
		{"nothing installed: the shared base once, the layer on two parents twice",
			installed(), false, 3 * (100 + 10 + 20 + 200 + 10)},
		{"the containerd store keeps each compressed layer once",
			installed(), true, 3*(100+10+20+200+10) + (100 + 10 + 20 + 200)},
		{"an installed image adds nothing, the base it shares still counts",
			installed(one.Ref(), three.Ref()), false, 3 * (100 + 20)},
		{"an image installed under its short tag",
			installed(shortTag, three.Ref()), true, 4 * (100 + 20)},
		{"everything installed",
			installed(one.Ref(), two.Ref(), three.Ref()), true, 0},
		{"an image installed without its compressed layers gets them on the containerd store",
			listed(false), true, 100 + 10},
		{"an image installed with its compressed layers adds nothing",
			listed(true), true, 0},
		{"no compressed layers are kept without the containerd store",
			listed(false), false, 0},
	} {
		// A config without a block size, as a program that only installs may build it.
		if got := dockerLoadSize(app, &Config{}, tc.installed, tc.ctrdStore); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestCheckImageStoreSpace(t *testing.T) {
	dir := t.TempDir()
	free := &InstallOptions{watermark: 100}
	if err := checkImageStoreSpace(dir, 1, free); err != nil {
		t.Errorf("one byte must fit: %v", err)
	}
	// Nothing to add: the filesystem is not even looked at.
	if err := checkImageStoreSpace("/no/such/dir", 0, free); err != nil {
		t.Errorf("nothing to add: %v", err)
	}
	if err := checkImageStoreSpace("/no/such/dir", 1, free); err == nil {
		t.Error("a path that cannot be measured must fail")
	}

	var spaceErr *InsufficientSpaceError
	if err := checkImageStoreSpace(dir, 1<<60, free); !errors.As(err, &spaceErr) {
		t.Fatalf("more than the filesystem holds: got %v", err)
	}
	if spaceErr.Usage.Required != 1<<60 || spaceErr.Usage.Path != dir {
		t.Errorf("unexpected usage: %+v", spaceErr.Usage)
	}
	// The whole filesystem is reserved, so not even one byte may be added.
	if err := checkImageStoreSpace(dir, 1, &InstallOptions{watermark: 1 << 60, watermarkInBytes: true}); !errors.As(err, &spaceErr) {
		t.Errorf("reserved storage must be kept: got %v", err)
	}
}

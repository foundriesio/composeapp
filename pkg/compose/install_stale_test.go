package compose

import (
	"archive/tar"
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/opencontainers/go-digest"
)

func TestRemoveEntries(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "file")
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	file := func(content string) bundleEntry { return bundleEntry{digest: digest.FromString(content)} }

	write(filepath.Join(dir, "kept"), "old")
	write(filepath.Join(dir, "gone/deep/file"), "old")
	write(filepath.Join(dir, "data/changed"), "changed by the app")
	write(filepath.Join(dir, "data/created"), "by the app")
	write(filepath.Join(dir, "data/shipped"), "old")
	write(outside, "old")
	link("/old", "link")
	link("/changed", "changed-link")
	link(filepath.Dir(outside), "escape")
	// a directory that became a link to another one: its files are those of that directory
	write(filepath.Join(dir, "real/file"), "old")
	link("real", "relinked")

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	entries := map[string]bundleEntry{
		".": {}, "kept": file("old"), "missing": file("old"),
		"gone": {}, "gone/deep": {}, "gone/deep/file": file("old"),
		"data": {}, "data/changed": file("old"), "data/shipped": file("old"),
		"link": {target: "/old"}, "changed-link": {target: "/old"},
		"escape": {}, "escape/file": file("old"),
		"relinked": {}, "relinked/file": file("old"),
	}
	removeEntries(root, entries, map[string]bundleEntry{".": {}, "kept": file("new")})

	for _, name := range []string{"gone", "data/shipped", "link"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed: %v", name, err)
		}
	}
	for _, path := range []string{filepath.Join(dir, "kept"), filepath.Join(dir, "data/changed"),
		filepath.Join(dir, "data/created"), filepath.Join(dir, "changed-link"), filepath.Join(dir, "escape"), outside,
		filepath.Join(dir, "relinked"), filepath.Join(dir, "real/file")} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s should be kept: %v", path, err)
		}
	}
}

func TestBundleEntries(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(hdr tar.Header, content string) {
		t.Helper()
		hdr.Size = int64(len(content))
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	add(tar.Header{Typeflag: tar.TypeDir, Name: "dir/"}, "")
	add(tar.Header{Typeflag: tar.TypeReg, Name: "./dir/file"}, "content")
	add(tar.Header{Typeflag: tar.TypeLink, Name: "hardlink", Linkname: "dir/file"}, "")
	add(tar.Header{Typeflag: tar.TypeLink, Name: "dangling", Linkname: "missing"}, "")
	add(tar.Header{Typeflag: tar.TypeSymlink, Name: "symlink", Linkname: "dir"}, "")
	add(tar.Header{Typeflag: tar.TypeLink, Name: "linked-symlink", Linkname: "symlink"}, "")
	add(tar.Header{Typeflag: tar.TypeFifo, Name: "fifo"}, "")
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := bundleEntries(&buf)
	if err != nil {
		t.Fatal(err)
	}
	file := bundleEntry{digest: digest.FromString("content")}
	expected := map[string]bundleEntry{"dir": {}, "dir/file": file, "hardlink": file, "symlink": {target: "dir"},
		"linked-symlink": {target: "dir"}}
	if !maps.Equal(entries, expected) {
		t.Fatalf("unexpected entries: %v", entries)
	}
}

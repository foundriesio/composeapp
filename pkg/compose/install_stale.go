package compose

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"

	"github.com/containerd/platforms"
	"github.com/foundriesio/composeapp/internal/bundle"
	"github.com/opencontainers/go-digest"
)

// bundleEntry is what a bundle holds at a path; a directory has neither a digest nor a target.
type bundleEntry struct {
	digest digest.Digest // of a regular file
	target string        // of a symlink
}

// removeStaleFiles removes the files that another version of the app installed and that app does
// not have. The versions are those in the store: an update keeps the old one until it completes.
// A file is removed only if it is still what such a version holds, so what the app created or
// changed stays. Which version wrote a file is not recorded: a file that equals the one of any
// version in the store counts as shipped. A failure leaves stale files behind and nothing else,
// so it is printed and does not fail the install.
func removeStaleFiles(ctx context.Context, cfg *Config, store AppStore, app App) {
	root, err := os.OpenRoot(cfg.GetAppComposeDir(app.Name()))
	if err != nil {
		fmt.Printf("cannot check for stale files of app %s: %s\n", app.Name(), err.Error())
		return
	}
	defer root.Close()

	refs, err := store.ListApps(ctx)
	if err != nil {
		fmt.Printf("cannot check for stale files of app %s: %s\n", app.Name(), err.Error())
		return
	}
	refs = slices.DeleteFunc(refs, func(ref *AppRef) bool {
		return ref.Name != app.Name() || ref.Digest == app.Ref().Digest
	})
	if len(refs) == 0 {
		return
	}
	newEntries, err := readBundle(ctx, store, app)
	if err != nil {
		fmt.Printf("cannot check for stale files of app %s: %s\n", app.Name(), err.Error())
		return
	}
	for _, ref := range refs {
		var entries map[string]bundleEntry
		other, err := cfg.AppLoader.LoadAppTree(ctx, store, platforms.OnlyStrict(cfg.Platform), ref.String())
		if err == nil {
			entries, err = readBundle(ctx, store, other)
		}
		if err != nil {
			// A version that is not completely in the store must not block the install.
			fmt.Printf("cannot check for files left by app version %s: %s\n", ref.String(), err.Error())
			continue
		}
		removeEntries(root, entries, newEntries)
	}
}

func readBundle(ctx context.Context, provider BlobProvider, app App) (map[string]bundleEntry, error) {
	desc := app.GetComposeRoot().Descriptor
	rc, err := provider.GetReadCloser(WithBlobType(WithAppRef(ctx, app.Ref()), BlobTypeAppBundle),
		WithExpectedDigest(desc.Digest), WithExpectedSize(desc.Size))
	if err != nil {
		return nil, fmt.Errorf("failed to open app bundle: %w", err)
	}
	defer rc.Close()
	entries, err := bundleEntries(rc)
	if err != nil {
		return nil, fmt.Errorf("failed to read app bundle: %w", err)
	}
	return entries, nil
}

// bundleEntries lists the directories, files and links of a bundle archive.
func bundleEntries(r io.Reader) (map[string]bundleEntry, error) {
	entries := map[string]bundleEntry{}
	err := bundle.Walk(r, func(hdr *tar.Header, r io.Reader) error {
		var entry bundleEntry
		switch hdr.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			d, err := digest.FromReader(r)
			if err != nil {
				return err
			}
			entry.digest = d
		case tar.TypeLink:
			// A hard link is what the entry it names is.
			linked, ok := entries[path.Clean(hdr.Linkname)]
			if !ok {
				return nil
			}
			entry = linked
		case tar.TypeSymlink:
			entry.target = hdr.Linkname
		default:
			return nil
		}
		entries[path.Clean(hdr.Name)] = entry
		return nil
	})
	return entries, err
}

// removeEntries removes from root the entries that are not in keep. A directory goes only if
// nothing is left in it. What cannot be removed is reported and left: the app runs with it too.
func removeEntries(root *os.Root, entries, keep map[string]bundleEntry) {
	var stale []string
	for name := range entries {
		if _, kept := keep[name]; !kept && name != "." {
			stale = append(stale, name)
		}
	}
	// The content of a directory comes before the directory.
	slices.Sort(stale)
	slices.Reverse(stale)
	for _, name := range stale {
		unchanged, err := isUnchanged(root, name, entries[name])
		if err == nil && unchanged {
			err = root.Remove(name)
		}
		if err != nil {
			fmt.Printf("cannot remove stale app file %s: %s\n", name, err.Error())
		}
	}
}

// isUnchanged reports whether root holds at name what entry describes. It does not if a directory
// on the way to name is a symlink now: the name then leads to a file of another path.
func isUnchanged(root *os.Root, name string, entry bundleEntry) (bool, error) {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			return false, nil //nolint:nilerr
		}
	}
	info, err := root.Lstat(name)
	if err != nil {
		// Gone already, or its parent is no longer a directory inside root.
		return false, nil //nolint:nilerr
	}
	switch {
	case info.IsDir():
		if entry != (bundleEntry{}) {
			return false, nil
		}
		left, err := fs.ReadDir(root.FS(), name)
		return len(left) == 0, err
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(name)
		return entry.target != "" && target == entry.target, err
	case info.Mode().IsRegular():
		f, err := root.Open(name)
		if err != nil {
			return false, err
		}
		defer f.Close()
		d, err := digest.FromReader(f)
		return d == entry.digest, err
	}
	return false, nil
}

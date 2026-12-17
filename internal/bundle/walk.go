// Package bundle reads app bundles.
package bundle

import (
	"archive/tar"
	"io"

	"github.com/moby/go-archive/compression"
)

// Walk decompresses the tar archive read from src and calls fn for each entry. Then
// it reads src to its end, because a verifying reader checks the blob digest and size only at
// EOF, and the archive can end before the blob does.
func Walk(src io.Reader, fn func(hdr *tar.Header, tr io.Reader) error) error {
	r, err := compression.DecompressStream(src)
	if err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break // End of archive
		}
		if err == nil {
			err = fn(hdr, tr)
		}
		if err != nil {
			r.Close()
			return err
		}
	}
	// The decompressor may still be reading src, so stop it before reading src directly.
	if err := r.Close(); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, src)
	return err
}

package e2e_tests

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	composectl "github.com/foundriesio/composeapp/cmd/composectl/cmd"
	f "github.com/foundriesio/composeapp/test/fixtures"
)

func TestPublishToDir(t *testing.T) {
	appComposeDef := `
services:
  busybox:
    image: ghcr.io/foundriesio/busybox:1.36
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	// Keep the digest file that publish writes out of the bundle, so both publishes pack the same files.
	f.Check(t, os.WriteFile(filepath.Join(app.Dir, ".composeappignores"), []byte("digest.sha256\n"), 0o644))

	app.Publish(t)
	_, registryDigest, _ := strings.Cut(app.PublishedUri, "@")

	// The app is never pushed to registry-org, so pull can only find it in the directory.
	dir := t.TempDir()
	app.Publish(t, f.WithRegistry("registry-org"), f.WithOutputDir(dir))
	if _, dirDigest, _ := strings.Cut(app.PublishedUri, "@"); dirDigest != registryDigest {
		t.Fatalf("app published to a directory has digest %s, to a registry %s", dirDigest, registryDigest)
	}

	// Publish registers the app in the store before any pull.
	uriFile := filepath.Join(dir, "apps", app.Name, strings.TrimPrefix(registryDigest, "sha256:"), "uri")
	if b, err := os.ReadFile(uriFile); err != nil || string(b) != app.PublishedUri {
		t.Fatalf("store entry %s holds %q (error: %v), want %s", uriFile, b, err, app.PublishedUri)
	}

	f.RunCmd(t, "--store", dir, "pull", app.PublishedUri, "-u", "90")
	// Publishing again keeps the blobs the store already has.
	app.Publish(t, f.WithRegistry("registry-org"), f.WithOutputDir(dir))
	var res composectl.CheckAndInstallResult
	f.Check(t, json.Unmarshal(f.RunCmd(t, "--store", dir, "check", "--local", app.PublishedUri, "--format", "json"), &res))
	if len(res.FetchCheck.MissingBlobs) > 0 {
		t.Fatalf("app blobs are missing: %+v", res.FetchCheck.MissingBlobs)
	}

	f.RunCmdExpectFail(t, app.Dir, "publish", "--output-dir", dir, "--layers-manifest", app.PublishedUri)
}

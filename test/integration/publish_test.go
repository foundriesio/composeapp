package e2e_tests

import (
	"encoding/json"
	"os"
	"os/exec"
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
	// Publishing to a registry needs a full reference.
	f.RunCmdExpectFail(t, app.Dir, "publish", app.Name)
}

// TestPublishLocalImage: an image whose blobs are in the output directory is not looked for in a registry.
func TestPublishLocalImage(t *testing.T) {
	dir, index := copyImageToDir(t)
	manifests := index["manifests"].([]interface{})
	publishLocalImage(t, dir, "@"+manifests[0].(map[string]interface{})["digest"].(string))
}

// TestPublishLocalImageByTag: a tag is resolved from the image names in the output directory's index.
func TestPublishLocalImageByTag(t *testing.T) {
	dir, index := copyImageToDir(t)
	manifests := index["manifests"].([]interface{})
	manifests[0].(map[string]interface{})["annotations"] = map[string]string{
		"io.containerd.image.name": "no-such-registry.invalid/factory/runner-image:v0.1"}
	b, err := json.Marshal(index)
	f.Check(t, err)
	f.Check(t, os.WriteFile(filepath.Join(dir, "index.json"), b, 0o644))
	publishLocalImage(t, dir, ":v0.1")
}

// copyImageToDir copies the test image into a new OCI layout and returns the layout's directory and index.
func copyImageToDir(t *testing.T) (string, map[string]interface{}) {
	dir := t.TempDir()
	out, err := exec.Command("skopeo", "copy", "--insecure-policy", "--all",
		"docker://registry:5000/factory/runner-image:v0.1", "oci:"+dir+":v0.1").CombinedOutput()
	f.Checkf(t, err, "failed to copy image: %s", out)
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	f.Check(t, err)
	var index map[string]interface{}
	f.Check(t, json.Unmarshal(b, &index))
	return dir, index
}

// publishLocalImage publishes an app to dir whose image is the test image with the given tag or digest
// suffix. The image's registry does not exist, so publishing succeeds only if it is not contacted.
func publishLocalImage(t *testing.T, dir string, suffix string) {
	app := f.NewApp(t, "services:\n  srv:\n    image: no-such-registry.invalid/factory/runner-image"+suffix+"\n")
	digestFile := filepath.Join(t.TempDir(), "digest")
	t.Chdir(app.Dir)
	// With an output directory the app's name is enough.
	f.RunCmd(t, "publish", "--output-dir", dir, "-d", digestFile, app.Name, "amd64")
	b, err := os.ReadFile(digestFile)
	f.Check(t, err)
	uri := "localhost/" + app.Name + "@" + string(b)
	uriFile := filepath.Join(dir, "apps", app.Name, strings.TrimPrefix(string(b), "sha256:"), "uri")
	if got, err := os.ReadFile(uriFile); err != nil || string(got) != uri {
		t.Fatalf("store entry %s holds %q (error: %v), want %s", uriFile, got, err, uri)
	}

	// The directory holds the whole app with no pull.
	var res composectl.CheckAndInstallResult
	f.Check(t, json.Unmarshal(f.RunCmd(t, "--store", dir, "check", "--local", uri, "--format", "json"), &res))
	if len(res.FetchCheck.MissingBlobs) > 0 {
		t.Fatalf("app blobs are missing: %+v", res.FetchCheck.MissingBlobs)
	}
}

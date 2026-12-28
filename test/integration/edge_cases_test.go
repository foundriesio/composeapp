package e2e_tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	composectl "github.com/foundriesio/composeapp/cmd/composectl/cmd"
	"github.com/foundriesio/composeapp/pkg/compose"
	v1 "github.com/foundriesio/composeapp/pkg/compose/v1"
	f "github.com/foundriesio/composeapp/test/fixtures"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
)

func TestAppImageMultiUse(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    ports:
    - 8080:80
  srvs-02:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	app.Install(t)
	defer app.Uninstall(t)

	app.Run(t)
	defer app.Stop(t)
	app.CheckRunning(t)
}

func TestAppMultipleVersionsInStore(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    environment:
    - VERSION=0.1
`
	appComposeDef02 := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    environment:
    - VERSION=0.2
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app02 := f.NewApp(t, appComposeDef02, app.Name)
	app02.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	app02.Pull(t)
	defer app02.Remove(t)

	app.Install(t)
	defer app.Uninstall(t)

	app.Up(t)
	defer app.Stop(t)
	app.CheckRunning(t)
}

func TestAppBundleBroken(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    ports:
    - 8080:80
  srvs-02:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	app.Install(t)
	defer app.Uninstall(t)
	app.CheckInstalled(t)

	cfg := f.NewTestConfig(t)
	composeFilePath := path.Join(cfg.GetAppComposeDir(app.Name), "docker-compose.yml")
	if err := os.WriteFile(composeFilePath, []byte("foo bar"), 0x644); err != nil {
		t.Fatal(err)
	}
	checkRes := app.GetInstallCheckRes(t)
	if len(checkRes.BundleErrors) != 1 {
		t.Fatalf("expected 1 app bundle integrity error, got: %d", len(checkRes.BundleErrors))
	}
	if _, ok := checkRes.BundleErrors["docker-compose.yml"]; !ok {
		t.Fatalf("expected error for: %s, got: %+v", "docker-compose.yml", checkRes.BundleErrors)
	}

	app.Run(t)
	defer app.Stop(t)
	app.CheckRunning(t)

	if err := os.WriteFile(composeFilePath, []byte("foo bar"), 0x644); err != nil {
		t.Fatal(err)
	}
	appStatus := app.GetRunningStatus(t)
	if appStatus.State != "running with an invalid app bundle" {
		t.Fatalf("expected `running with an invalid app bundle`, got: %s", appStatus.State)
	}
	// Install app again, so it can be stopped without any error
	app.Install(t)
}

func TestAppRunIfPulledBySkopeo(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    ports:
    - 8080:80
  srvs-02:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.PullAppImagesWithSkopeo(t)
	defer app.Remove(t)
	app.CheckFetched(t)

	app.Install(t)
	defer app.Uninstall(t)

	app.Run(t)
	app.CheckRunning(t)
	defer app.Stop(t)
}

func TestAppWithoutBundleIndexes(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    environment:
    - VERSION=0.1
`
	appComposeDef02 := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    environment:
    - VERSION=0.2
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t, f.WithAppBundleIndexes(false))

	app02 := f.NewApp(t, appComposeDef02, app.Name)
	app02.Publish(t, f.WithAppBundleIndexes(false))

	app.Pull(t)
	defer app.Remove(t)

	app02.Pull(t)
	defer app02.Remove(t)

	app.Install(t)
	defer app.Uninstall(t)

	app.Up(t)
	defer app.Stop(t)
	// Check that the app is running
	app.CheckRunning(t)

	// Make sure that another app with the same image is not running
	appRunStatus := app02.GetRunningStatus(t)
	if appRunStatus.State != "not running" {
		t.Fatalf("expected %s is at state `not running`, got: %s", app02.Name, appRunStatus.State)
	}

	installCheckRes := app02.GetInstallCheckRes(t)
	if len(installCheckRes.BundleErrors) != 1 {
		t.Fatalf("expected app bundle integrity error, got: %d", len(installCheckRes.BundleErrors))
	}
	expectedErrMsg := "blob digest mismatch"
	for _, errMsg := range installCheckRes.BundleErrors {
		if !strings.HasPrefix(errMsg, expectedErrMsg) {
			t.Fatalf("unexpected app bundle integrity error, got: %s, expected: %s", errMsg, expectedErrMsg)
		}
		break
	}
}

func TestAppWithOneTimeService(t *testing.T) {
	app := f.NewApp(t, `
services:
  main:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
    depends_on:
      setup:
        condition: service_completed_successfully
  setup:
    image: registry:5000/factory/runner-image:v0.1
    command: "true"
`)
	app.Publish(t)
	app.Pull(t)
	defer app.Remove(t)
	app.Install(t)
	defer app.Uninstall(t)
	app.Up(t)
	defer app.Stop(t)

	app.CheckRunning(t)

	var all map[string]composectl.App
	f.Check(t, json.Unmarshal(aklite(t, "ps", "--format", "json"), &all))
	if status := all[app.Name]; status.State != "running" || len(status.Services) != 2 {
		t.Errorf("ps does not report app %s running with two services: %+v", app.Name, status)
	}
}

func TestCheckAndPullOffline(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	if output, err := f.RunCmdOffline(t, "check", app.PublishedUri); err == nil {
		t.Fatalf("expected check of a not fetched app to fail offline; output: %s", output)
	}

	app.Pull(t)
	defer app.Remove(t)

	output, err := f.RunCmdOffline(t, "check", app.PublishedUri, "--format", "json")
	f.Checkf(t, err, "check of a fetched app failed offline: %s\n", output)
	checkResult := composectl.CheckAndInstallResult{}
	f.Check(t, json.Unmarshal(output, &checkResult))
	if len(checkResult.FetchCheck.MissingBlobs) > 0 {
		t.Errorf("there are missing app blobs: %+v\n", checkResult.FetchCheck.MissingBlobs)
	}

	output, err = f.RunCmdOffline(t, "pull", app.PublishedUri)
	f.Checkf(t, err, "pull of a fetched app failed offline: %s\n", output)
}

func TestCheckAndPullRepairCorruptManifest(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	// Overwrite the stored app manifest with bytes of the same size but another digest.
	appRef, err := compose.ParseAppRef(app.PublishedUri)
	f.Check(t, err)
	manifestPath := path.Join(compose.GetBlobsRootFor(f.AppStoreRoot), appRef.Digest.Encoded())
	manifest, err := os.ReadFile(manifestPath)
	f.Check(t, err)
	f.Check(t, os.WriteFile(manifestPath, bytes.Repeat([]byte("x"), len(manifest)), 0644))

	checkRepairedBlob(t, app, appRef.Digest)
}

// readStoredAppManifest returns the app manifest as stored in the app store.
func readStoredAppManifest(t *testing.T, app *f.App) ocispec.Manifest {
	t.Helper()
	appRef, err := compose.ParseAppRef(app.PublishedUri)
	f.Check(t, err)
	b, err := os.ReadFile(path.Join(compose.GetBlobsRootFor(f.AppStoreRoot), appRef.Digest.Encoded()))
	f.Check(t, err)
	manifest := ocispec.Manifest{}
	f.Check(t, json.Unmarshal(b, &manifest))
	return manifest
}

// checkRepairedBlob checks that `check` lists the given blob as missing, `pull` repairs it,
// and `check` of the repaired app then passes offline.
func checkRepairedBlob(t *testing.T, app *f.App, dgst digest.Digest) {
	t.Helper()
	output := f.RunCmd(t, "check", app.PublishedUri, "--format", "json")
	checkResult := composectl.CheckAndInstallResult{}
	f.Check(t, json.Unmarshal(output, &checkResult))
	if _, ok := checkResult.FetchCheck.MissingBlobs[dgst]; !ok {
		t.Fatalf("expected %s among missing blobs, got: %+v\n", dgst, checkResult.FetchCheck.MissingBlobs)
	}

	app.Pull(t)
	app.CheckFetched(t)
	output, err := f.RunCmdOffline(t, "check", app.PublishedUri, "--format", "json")
	f.Checkf(t, err, "check of a repaired app failed offline: %s\n", output)
	checkResult = composectl.CheckAndInstallResult{}
	f.Check(t, json.Unmarshal(output, &checkResult))
	if len(checkResult.FetchCheck.MissingBlobs) > 0 {
		t.Fatalf("there are missing app blobs: %+v\n", checkResult.FetchCheck.MissingBlobs)
	}
}

func TestCheckAndPullRepairMissingBundleIndex(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	// Remove the stored app bundle index, which the bundle descriptor refers to.
	manifest := readStoredAppManifest(t, app)
	indexDigest, err := digest.Parse(manifest.Layers[0].Annotations[v1.AnnotationKeyAppBundleIndexDigest])
	f.Check(t, err)
	f.Check(t, os.Remove(path.Join(compose.GetBlobsRootFor(f.AppStoreRoot), indexDigest.Encoded())))

	checkRepairedBlob(t, app, indexDigest)
}

func TestCheckAndPullRepairCorruptBundle(t *testing.T) {
	appComposeDef := `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	// Overwrite the stored app bundle with bytes of the same size but another digest.
	bundleDesc := readStoredAppManifest(t, app).Layers[0]
	bundlePath := path.Join(compose.GetBlobsRootFor(f.AppStoreRoot), bundleDesc.Digest.Encoded())
	f.Check(t, os.WriteFile(bundlePath, bytes.Repeat([]byte("x"), int(bundleDesc.Size)), 0644))

	checkRepairedBlob(t, app, bundleDesc.Digest)
}

// Neither uninstall nor rm may touch an app that has a running service, also when another service
// of it failed or when another app in the same command is not running.
func TestRunningAppIsNotUninstalledOrRemoved(t *testing.T) {
	const service = `
  %s:
    image: registry:5000/factory/runner-image:v0.1
    command: %s
`
	running := f.NewApp(t, "services:"+fmt.Sprintf(service, "main", `sh -c "while true; do sleep 60; done"`)+
		fmt.Sprintf(service, "failed", `"false"`))
	// the same service as in the running app: its container must not count for this app
	stopped := f.NewApp(t, "services:"+fmt.Sprintf(service, "main", `sh -c "while true; do sleep 60; done"`))
	for _, app := range []*f.App{running, stopped} {
		app.Publish(t)
		app.Pull(t)
		defer app.Remove(t)
	}
	// another version of the running app, pulled later and never installed
	fetched := f.NewApp(t, "services:"+fmt.Sprintf(service, "main", `sh -c "while true; do sleep 61; done"`), running.Name)
	fetched.Publish(t)
	defer fetched.Remove(t)
	running.Install(t)
	defer running.Uninstall(t)
	running.Up(t)
	defer running.Stop(t)

	expectRunningErr := func(args ...string) {
		t.Helper()
		if out := f.RunCmdExpectFail(t, "", args...); !bytes.Contains(out, []byte("running")) {
			t.Fatalf("`%s` failed for another reason: %s", args[0], out)
		}
	}
	expectRunningErr("rm", running.PublishedUri, stopped.PublishedUri)
	for _, app := range []*f.App{running, stopped} {
		if !bytes.Contains(f.RunCmd(t, "ls"), []byte(app.Name)) {
			t.Fatalf("app %s is removed from the store", app.Name)
		}
	}

	stopped.Install(t)
	// runs while the other app is still running, which must not block it
	defer stopped.Uninstall(t)
	expectRunningErr("uninstall", "--prune=false", running.Name)
	expectRunningErr("uninstall", "--prune=false", running.Name, stopped.Name)
	// a changed compose project makes the app count as not installed; it is still running
	composeFile := path.Join(f.AppComposeRootRoot, running.Name, "docker-compose.yml")
	content, err := os.ReadFile(composeFile)
	f.Check(t, err)
	f.Check(t, os.WriteFile(composeFile, append(content, "\n# changed\n"...), 0o640))
	expectRunningErr("uninstall", "--prune=false", running.Name)
	// a version that is only pulled does not make the running one removable
	fetched.Pull(t)
	expectRunningErr("rm", running.PublishedUri)
	for _, app := range []*f.App{running, stopped} {
		if _, err := os.Stat(path.Join(f.AppComposeRootRoot, app.Name)); err != nil {
			t.Fatalf("app %s is uninstalled: %v", app.Name, err)
		}
	}
}

func TestInstallRefusedWithoutSpace(t *testing.T) {
	// An image with a layer that no other test has installed, so that there is something to add.
	image := f.PublishDerivedImage(t, "ghcr.io/foundriesio/busybox:1.36", 1)
	app := f.NewApp(t, fmt.Sprintf(`
services:
  srvs-01:
    image: %s
    command: sh -c "while true; do sleep 60; done"
`, image))
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)

	// More free space is reserved than the image store's filesystem has.
	c := exec.Command(os.Getenv("COMPOSECTL_EXE"), "install", app.PublishedUri, "--reserved-storage", "1000000GiB")
	c.Dir = app.Dir
	output, err := c.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 100 || !strings.Contains(string(output), "not enough storage available") {
		t.Fatalf("expected the install to be refused with exit code 100, got %v: %s", err, output)
	}
	if checkRes := app.GetInstallCheckRes(t); len(checkRes.MissingImages) == 0 {
		t.Fatal("the refused install must not load the app images")
	}

	app.Install(t)
	defer app.Uninstall(t)
	app.CheckInstalled(t)
}

// An app store on another filesystem than dockerd's image store: no layer can be linked from it,
// so the images are loaded with `docker load` on every daemon.
func TestInstallFromStoreOnAnotherFilesystem(t *testing.T) {
	// An image with a layer that no other test has installed: it cannot be installed without its
	// layer being read from the store.
	image := f.PublishDerivedImage(t, "ghcr.io/foundriesio/busybox:1.36", 1)
	app := f.NewApp(t, fmt.Sprintf(`
services:
  srvs-01:
    image: %s
    command: sh -c "while true; do sleep 60; done"
`, image))
	app.Publish(t)

	roots := []string{"--store", t.TempDir(), "--compose", t.TempDir()}
	run := func(args ...string) []byte { return f.RunCmd(t, append(roots, args...)...) }
	run("pull", app.PublishedUri)
	defer run("rm", app.PublishedUri)
	output := run("install", app.PublishedUri)
	defer run("uninstall", "--prune=false", app.Name)

	cli, err := compose.GetDockerClient("")
	f.Check(t, err)
	defer cli.Close()
	info, err := compose.GetDockerInfo(context.Background(), cli)
	f.Check(t, err)
	if info.Snapshotter() != "" && !strings.Contains(string(output), "are on different filesystems") {
		t.Fatalf("the install did not say that it uses docker load for a store on another filesystem: %s", output)
	}

	var res composectl.CheckAndInstallResult
	f.Check(t, json.Unmarshal(run("check", "--local", "--install", "--format", "json", app.PublishedUri), &res))
	installed := (*res.InstallCheck)[app.PublishedUri]
	if installed == nil || len(installed.MissingImages) != 0 || len(installed.BundleErrors) != 0 {
		t.Fatalf("the app is not installed: %+v", installed)
	}
}

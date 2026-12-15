package e2e_tests

import (
	"os/exec"
	"testing"

	f "github.com/foundriesio/composeapp/test/fixtures"
)

func TestSmoke(t *testing.T) {
	appComposeDef := `
services:
  busybox:
    image: ghcr.io/foundriesio/busybox:1.36
    command: sh -c "while true; do sleep 60; done"
`
	app := f.NewApp(t, appComposeDef)

	smokeTest := func(registry string, layersManifest bool) {
		app.Publish(t, f.WithRegistry(registry), f.WithLayersManifest(layersManifest))

		app.Pull(t)
		defer app.Remove(t)
		app.CheckFetched(t)

		app.Install(t)
		defer app.Uninstall(t)
		app.CheckInstalled(t)

		app.Run(t)
		defer app.Stop(t)
		app.CheckRunning(t)
	}

	for _, param := range []struct {
		Registry       string
		LayersManifest bool
	}{
		{"registry", true},
		{"registry-org", false},
	} {
		smokeTest(param.Registry, param.LayersManifest)
	}
}

// TestSmokeOCIManifestImage: an app works with an image that is a plain OCI manifest, not an index,
// which is what a single-platform buildx build produces.
func TestSmokeOCIManifestImage(t *testing.T) {
	const image = "registry:5000/factory/runner-image-oci:v0.1"
	// Without --all skopeo copies the manifest of the host platform only.
	out, err := exec.Command("skopeo", "copy", "--insecure-policy", "-f", "oci",
		"docker://registry:5000/factory/runner-image:v0.1", "docker://"+image).CombinedOutput()
	f.Checkf(t, err, "failed to copy image: %s", out)

	app := f.NewApp(t, `
services:
  srv:
    image: `+image+`
    command: sh -c "while true; do sleep 60; done"
`)
	app.Publish(t)

	app.Pull(t)
	defer app.Remove(t)
	app.CheckFetched(t)

	app.Install(t)
	defer app.Uninstall(t)
	app.CheckInstalled(t)

	app.Run(t)
	defer app.Stop(t)
	app.CheckRunning(t)
}

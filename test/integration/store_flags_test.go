package e2e_tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	f "github.com/foundriesio/composeapp/test/fixtures"
)

// A home directory in which the default roots cannot be created, not even
// by root.
const homeWithoutRoots = "/proc/no-home"

func runWithHome(t *testing.T, home string, dir string, args ...string) {
	t.Helper()
	c := exec.Command(os.Getenv("COMPOSECTL_EXE"), args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "HOME="+home)
	output, err := c.CombinedOutput()
	f.Checkf(t, err, "composectl %v failed: %s", args, output)
}

// The default roots must not be needed when both are set by flags.
func TestStoreFlagsWithoutDefaultRoots(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	compose := filepath.Join(t.TempDir(), "projects")
	runWithHome(t, homeWithoutRoots, "", "--store", store, "--compose", compose, "ls")

	for _, dir := range []string{store, compose} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("the root set by a flag was not created: %v", err)
		}
	}
}

// Publishing uses neither root, so it must work without them.
func TestPublishWithoutRoots(t *testing.T) {
	runWithHome(t, homeWithoutRoots, "", "version")

	appDir := t.TempDir()
	f.Check(t, os.WriteFile(filepath.Join(appDir, "docker-compose.yml"), []byte(`
services:
  busybox:
    image: ghcr.io/foundriesio/busybox:1.36
    command: sh -c "while true; do sleep 60; done"
`), 0o644))
	runWithHome(t, homeWithoutRoots, appDir, "publish", "--output-dir", t.TempDir(), "app-without-roots")
}

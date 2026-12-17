package e2e_tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/foundriesio/composeapp/pkg/compose"
	f "github.com/foundriesio/composeapp/test/fixtures"
)

// TestInstallRemovesStaleFiles: installing a version removes the files only the previous one had,
// and keeps what the app created or changed.
func TestInstallRemovesStaleFiles(t *testing.T) {
	ctx := context.Background()
	cfg := f.NewTestConfig(t)
	app := f.NewApp(t, `
services:
  srvs-01:
    image: registry:5000/factory/runner-image:v0.1
    command: sh -c "while true; do sleep 60; done"
`)
	write := func(dir, name, content string) {
		t.Helper()
		f.Check(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		f.Check(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	write(app.Dir, "main.py", "v1")
	write(app.Dir, "old/module.py", "v1")
	write(app.Dir, "data/settings", "default")
	f.Check(t, os.Symlink("main.py", filepath.Join(app.Dir, "link")))
	app.Publish(t)
	v1URI := app.PublishedUri

	write(app.Dir, "main.py", "v2")
	for _, name := range []string{"old", "data", "link"} {
		f.Check(t, os.RemoveAll(filepath.Join(app.Dir, name)))
	}
	app.Publish(t)
	v2URI := app.PublishedUri

	for _, uri := range []string{v1URI, v2URI} {
		f.RunCmd(t, "pull", uri, "-u", "90")
		defer f.RunCmd(t, "rm", uri)
	}
	defer app.Uninstall(t)

	installDir := cfg.GetAppComposeDir(app.Name)
	check := func(name, want string) {
		t.Helper()
		if b, err := os.ReadFile(filepath.Join(installDir, name)); err != nil || string(b) != want {
			t.Fatalf("%s: expected %q, got %q, %v", name, want, b, err)
		}
	}

	f.Check(t, compose.Install(ctx, cfg, v1URI))
	check("old/module.py", "v1")
	write(installDir, "data/settings", "changed")
	write(installDir, "data/created", "by the app")

	f.Check(t, compose.Install(ctx, cfg, v2URI))
	check("main.py", "v2")
	check("data/settings", "changed")
	check("data/created", "by the app")
	for _, name := range []string{"old", "link"} {
		if _, err := os.Lstat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be removed: %v", name, err)
		}
	}

	// Installing the same version again changes nothing.
	f.Check(t, compose.Install(ctx, cfg, v2URI))
	check("main.py", "v2")
	check("data/settings", "changed")
	check("data/created", "by the app")

	// A rollback brings the files back.
	f.Check(t, compose.Install(ctx, cfg, v1URI))
	check("main.py", "v1")
	check("old/module.py", "v1")
	check("link", "v1")
}

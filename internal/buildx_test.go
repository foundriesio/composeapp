package internal

import (
	"reflect"
	"testing"

	"github.com/containerd/containerd/platforms"
)

func TestParsePlatforms(t *testing.T) {
	ps, err := ParsePlatforms([]string{"amd64", " arm", "linux/arm64", "linux/arm/v6", "linux/amd64"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range ps {
		got = append(got, platforms.Format(p))
	}
	expected := []string{"linux/amd64", "linux/arm", "linux/arm64", "linux/arm/v6"}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("expected %q, got %q", expected, got)
	}
	for _, arch := range []string{"", "foo", "linux/amd64;rm", "linux/amd64,linux/arm64", "windows/amd64"} {
		if _, err := ParsePlatforms([]string{arch}); err == nil {
			t.Errorf("expected error for arch %q", arch)
		}
	}
	if _, err := ParsePlatforms(nil); err == nil {
		t.Error("expected error for no architectures")
	}
}

func TestBakeArgs(t *testing.T) {
	args, err := bakeArgs(&BakeOptions{
		ComposeFile:  "docker-compose.yml",
		Builder:      "composectl",
		Platforms:    []string{"linux/amd64", "linux/arm64"},
		Services:     []string{"web", "api"},
		OutputRoot:   "/tmp/b",
		AllowFsWrite: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{
		"buildx", "bake", "--file", "docker-compose.yml", "--provenance=false",
		"--allow=fs.write=/tmp/b", "--builder", "composectl",
		"--set", "api.platform=linux/amd64,linux/arm64",
		"--set", "api.output=type=oci,tar=false,dest=/tmp/b/api",
		"--set", "web.platform=linux/amd64,linux/arm64",
		"--set", "web.output=type=oci,tar=false,dest=/tmp/b/web",
		"api", "web",
	}
	if !reflect.DeepEqual(args, expected) {
		t.Errorf("unexpected bake args:\n%q\nexpected:\n%q", args, expected)
	}
}

func TestBakeArgsWithoutAllow(t *testing.T) {
	args, err := bakeArgs(&BakeOptions{
		ComposeFile: "docker-compose.yml",
		Builder:     "composectl",
		Platforms:   []string{"linux/amd64"},
		Services:    []string{"web"},
		OutputRoot:  "/tmp/b",
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{
		"buildx", "bake", "--file", "docker-compose.yml", "--provenance=false",
		"--builder", "composectl",
		"--set", "web.platform=linux/amd64",
		"--set", "web.output=type=oci,tar=false,dest=/tmp/b/web",
		"web",
	}
	if !reflect.DeepEqual(args, expected) {
		t.Errorf("unexpected bake args:\n%q\nexpected:\n%q", args, expected)
	}
}

func TestHelpHasFlag(t *testing.T) {
	// excerpts of `docker buildx bake --help` from buildx v0.13 and v0.19
	old := `Options:
      --builder string         Override the configured builder instance
      --load                   Shorthand for "--set=*.output=type=docker"
      --set stringArray        Override target value (e.g.,
                               "targetpattern.key=value")`
	current := `Options:
      --allow stringArray      Allow build to access specified
                               resources
      --builder string         Override the configured builder instance`
	if helpHasFlag(old, "--allow") {
		t.Error("buildx v0.13 help must not report --allow")
	}
	if !helpHasFlag(current, "--allow") {
		t.Error("buildx v0.19 help must report --allow")
	}
	if helpHasFlag("  --allowed string  something", "--allow") {
		t.Error("a flag sharing the prefix must not match")
	}
}

func TestBakeArgsRejectsInvalidInput(t *testing.T) {
	valid := func() *BakeOptions {
		return &BakeOptions{
			ComposeFile: "docker-compose.yml",
			Builder:     "composectl",
			Platforms:   []string{"linux/amd64"},
			Services:    []string{"web"},
			OutputRoot:  "/tmp/b",
		}
	}
	for name, mutate := range map[string]func(o *BakeOptions){
		"flag as compose file":   func(o *BakeOptions) { o.ComposeFile = "--allow=fs=/" },
		"builder name":           func(o *BakeOptions) { o.Builder = "x --push" },
		"no builder":             func(o *BakeOptions) { o.Builder = "" },
		"platform":               func(o *BakeOptions) { o.Platforms = []string{"linux/amd64,linux/mips"} },
		"no platforms":           func(o *BakeOptions) { o.Platforms = nil },
		"service name":           func(o *BakeOptions) { o.Services = []string{"web.output=x"} },
		"no services":            func(o *BakeOptions) { o.Services = nil },
		"output root with comma": func(o *BakeOptions) { o.OutputRoot = "/tmp/b,push=true" },
		"relative output root":   func(o *BakeOptions) { o.OutputRoot = "b" },
	} {
		opts := valid()
		mutate(opts)
		if _, err := bakeArgs(opts); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

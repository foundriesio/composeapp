package internal

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/containerd/containerd/platforms"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

type (
	// BakeOptions describes a `docker buildx bake` run that builds compose services for
	// one or more platforms and exports each service image as an OCI layout directory.
	BakeOptions struct {
		ComposeFile string
		Builder     string
		Platforms   []string
		// Services are the compose services to build; each one is exported to <OutputRoot>/<service>
		Services []string
		// OutputRoot is the directory all outputs are in; bake is allowed to write to it only
		OutputRoot string
		DockerHost string
		// AllowFsWrite grants bake write access to OutputRoot; buildx before v0.19 has no
		// filesystem entitlements and rejects the flag, so it is only set when supported
		AllowFsWrite bool
	}
)

// compose service names and buildx builder names share the same allowed character set
var nameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ParsePlatforms parses the architectures given to `publish` and `build`, e.g. "arm64" or
// "linux/arm/v6", into de-duplicated linux platforms.
func ParsePlatforms(archs []string) ([]ocispec.Platform, error) {
	if len(archs) == 0 {
		return nil, fmt.Errorf("at least one architecture must be specified")
	}
	var out []ocispec.Platform
	seen := map[string]bool{}
	for _, a := range archs {
		a = strings.TrimSpace(a)
		p, err := platforms.Parse(a)
		if err != nil {
			return nil, fmt.Errorf("unsupported architecture %q: %w", a, err)
		}
		if !strings.Contains(a, "/") {
			// a bare architecture is given the OS of the host by the parser
			p.OS = "linux"
		}
		if p.OS != "linux" {
			return nil, fmt.Errorf("unsupported architecture %q: only linux platforms are supported", a)
		}
		if f := platforms.Format(p); !seen[f] {
			out = append(out, p)
			seen[f] = true
		}
	}
	return out, nil
}

// bakeArgs validates the options and returns the `docker` CLI arguments that run the bake.
func bakeArgs(opts *BakeOptions) ([]string, error) {
	if err := validateBakeOptions(opts); err != nil {
		return nil, err
	}
	args := []string{"buildx", "bake", "--file", opts.ComposeFile, "--provenance=false"}
	if opts.AllowFsWrite {
		args = append(args, "--allow=fs.write="+opts.OutputRoot)
	}
	args = append(args, "--builder", opts.Builder)
	services := append([]string(nil), opts.Services...)
	sort.Strings(services)
	platformList := strings.Join(opts.Platforms, ",")
	for _, svc := range services {
		args = append(args,
			"--set", svc+".platform="+platformList,
			"--set", svc+".output=type=oci,tar=false,dest="+filepath.Join(opts.OutputRoot, svc))
	}
	return append(args, services...), nil
}

func validateBakeOptions(opts *BakeOptions) error {
	if len(opts.ComposeFile) == 0 || strings.HasPrefix(opts.ComposeFile, "-") {
		return fmt.Errorf("invalid compose file path: %q", opts.ComposeFile)
	}
	if !nameRe.MatchString(opts.Builder) {
		return fmt.Errorf("invalid buildx builder name: %q", opts.Builder)
	}
	if len(opts.Platforms) == 0 {
		return fmt.Errorf("no platforms to build for")
	}
	for _, p := range opts.Platforms {
		// the parser rejects commas, so a platform cannot inject another one
		if _, err := platforms.Parse(p); err != nil {
			return fmt.Errorf("invalid platform %q: %w", p, err)
		}
	}
	// the output value is parsed by buildx as CSV, so a comma or quote would inject extra attributes
	if !filepath.IsAbs(opts.OutputRoot) || strings.ContainsAny(opts.OutputRoot, ",\"'\n") {
		return fmt.Errorf("invalid output root directory: %q", opts.OutputRoot)
	}
	if len(opts.Services) == 0 {
		return fmt.Errorf("no services to build")
	}
	for _, svc := range opts.Services {
		if !nameRe.MatchString(svc) {
			return fmt.Errorf("invalid compose service name: %q", svc)
		}
	}
	return nil
}

// RunBake builds the compose services with `docker buildx bake`, streaming its output.
// Write access to the output root is granted when the installed buildx supports it.
func RunBake(ctx context.Context, opts *BakeOptions) error {
	allow, err := bakeSupportsAllow(ctx, opts.DockerHost)
	if err != nil {
		return err
	}
	withAllow := *opts
	withAllow.AllowFsWrite = allow
	args, err := bakeArgs(&withAllow)
	if err != nil {
		return err
	}
	if err := runDocker(ctx, opts.DockerHost, true, args...); err != nil {
		return fmt.Errorf("failed to build app service images: %w", err)
	}
	return nil
}

// bakeSupportsAllow reports whether `docker buildx bake` accepts --allow. buildx added
// filesystem entitlements, and the flag that grants them, in v0.19; older versions
// neither check entitlements nor accept the flag.
func bakeSupportsAllow(ctx context.Context, dockerHost string) (bool, error) {
	cmd := exec.CommandContext(ctx, "docker", "buildx", "bake", "--help")
	cmd.Env = dockerEnv(dockerHost)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false, fmt.Errorf("failed to query docker buildx bake flags: %w: %s", err, out)
	}
	return helpHasFlag(string(out), "--allow"), nil
}

// helpHasFlag reports whether a cobra help text lists the given long flag.
func helpHasFlag(help string, flag string) bool {
	for _, line := range strings.Split(help, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && (fields[0] == flag || strings.HasPrefix(fields[0], flag+"=")) {
			return true
		}
	}
	return false
}

// EnsureBuilder creates a buildx builder using the docker-container driver unless one with
// the given name exists already. The docker driver cannot export multi-platform OCI images
// unless dockerd uses the containerd image store, the docker-container driver always can.
func EnsureBuilder(ctx context.Context, name string, dockerHost string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("invalid buildx builder name: %q", name)
	}
	if runDocker(ctx, dockerHost, false, "buildx", "inspect", name) == nil {
		return nil
	}
	fmt.Printf("Creating buildx builder %s...\n", name)
	if err := runDocker(ctx, dockerHost, true, "buildx", "create", "--name", name, "--driver", "docker-container"); err != nil {
		return fmt.Errorf("failed to create buildx builder %s: %w", name, err)
	}
	return nil
}

func runDocker(ctx context.Context, dockerHost string, verbose bool, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = dockerEnv(dockerHost)
	if verbose {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Run()
}

func dockerEnv(dockerHost string) []string {
	env := os.Environ()
	if len(dockerHost) > 0 {
		env = append(env, "DOCKER_HOST="+dockerHost)
	}
	return env
}

//go:build publish

package composectl

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/distribution/reference"
	"github.com/foundriesio/composeapp/pkg/compose"
	"github.com/foundriesio/composeapp/pkg/publish"
	"github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
)

const (
	banner = `
	   |\/|
	\__|__|__/
	`
)

type (
	publishOptions struct {
		ComposeFile             string
		DigestFile              string
		DryRun                  bool
		PinnedImageURIs         []string
		LayersMetaFile          string
		CreateAppLayersManifest bool
		OutputDir               string
	}
)

func init() {
	publishCmd := &cobra.Command{
		Use:         "publish <ref> [comma,separated,arch,list]",
		Short:       "publish <ref> [comma,separated,arch,list]",
		Args:        cobra.RangeArgs(1, 2),
		Annotations: map[string]string{noRootsAnnotation: ""},
	}
	opts := publishOptions{}
	publishCmd.Flags().StringVarP(&opts.ComposeFile, "file", "f", "docker-compose.yml", "A path to a compose project file")
	publishCmd.Flags().StringVarP(&opts.DigestFile, "digest-file", "d", "", "A file to store the published app sha256 digest to")
	publishCmd.Flags().BoolVar(&opts.DryRun, "dryrun", false, "Show what would be done, but don't actually publish")
	publishCmd.Flags().StringSliceVar(&opts.PinnedImageURIs, "pinned-images", nil, "A list of app images referred through digest URIs to pin app to")
	publishCmd.Flags().StringVarP(&opts.LayersMetaFile, "layers-meta", "l", "", "Json file containing App layers' metadata (size, usage)")
	publishCmd.Flags().BoolVar(&opts.CreateAppLayersManifest, "layers-manifest", false, "Add app layers manifests to the app manifest")

	publishCmd.Flags().StringVar(&opts.OutputDir, "output-dir", "", "Add the app to the store at <dir>, which must be outside the app directory, instead of pushing it to the registry; <ref> can then be just the app name")

	publishCmd.Run = func(cmd *cobra.Command, args []string) {
		fmt.Println(banner)
		ref := args[0]
		// Nothing is pushed to a registry, so the app's name is enough.
		if len(opts.OutputDir) > 0 && !strings.Contains(ref, "/") {
			ref = "localhost/" + ref
		}
		appRef, err := compose.ParseAppRef(ref)
		if err != nil {
			DieNotNil(err, "invalid app reference specified")
		}
		if len(appRef.Digest) > 0 {
			DieNotNil(fmt.Errorf("invalid app reference specified: cannot be a reference with digest"))
		}
		if len(appRef.Tag) == 0 && len(opts.OutputDir) == 0 {
			DieNotNil(fmt.Errorf("invalid app reference specified: must be reference with a tag"))
		}
		var archList []string
		if len(args) > 1 {
			archList = strings.Split(args[1], ",")
		}
		publishApp(cmd, appRef, archList, &opts)
	}
	rootCmd.AddCommand(publishCmd)
}

func publishApp(cmd *cobra.Command, appRef *compose.AppRef, archList []string, opts *publishOptions) {
	if len(archList) == 0 {
		log.Println("Architecture list is not specified," +
			" intersection of all App's images architectures will be supported by App")
	}

	if len(opts.OutputDir) > 0 && opts.CreateAppLayersManifest {
		DieNotNil(errors.New("--layers-manifest cannot be used with --output-dir: layers manifests are pushed to the registry"))
	}

	pinnedImages := map[string]digest.Digest{}
	for _, uri := range opts.PinnedImageURIs {
		named, err := reference.ParseNormalizedNamed(uri)
		if err != nil {
			DieNotNil(err, fmt.Sprintf("Invalid image URI specified in `pinned-images`; uri: %s, err: %s", uri, err.Error()))
		}
		if digested, ok := named.(reference.Digested); ok {
			pinnedImages[named.Name()] = digested.Digest()
		} else {
			DieNotNil(errors.New("Image URI specified in `pinned-images` is not digested: " + uri))
		}
	}

	DieNotNil(publish.DoPublish(cmd.Context(), appRef.Name, ".", opts.ComposeFile, appRef.String(), opts.DigestFile,
		opts.DryRun, archList, pinnedImages, opts.LayersMetaFile, opts.CreateAppLayersManifest, opts.OutputDir))
}

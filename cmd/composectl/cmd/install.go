package composectl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/foundriesio/composeapp/pkg/compose"
	"github.com/foundriesio/composeapp/pkg/update"
	"github.com/spf13/cobra"
)

type installOptions struct {
	UsageWatermark  uint
	ReservedStorage string
	PrintUsageStat  bool
}

func init() {
	installCmd := &cobra.Command{
		Use:   "install <ref>",
		Short: "install <ref>",
		Long: `Install the compose project and the images of an app that is in the store.

A file that another version of the app in the store has and this one does not
is removed from the compose project, unless it was changed since.`,
		Args: cobra.ExactArgs(1),
	}
	opts := installOptions{}
	installCmd.Flags().UintVarP(&opts.UsageWatermark, "storage-usage-watermark", "u", DefaultUsageWatermark,
		fmt.Sprintf("The maximum allowed usage of the image store's storage in percentage in range %d-%d", MinUsageWatermark, MaxUsageWatermark))
	installCmd.Flags().StringVar(&opts.ReservedStorage, "reserved-storage", "",
		"Absolute amount of free space to keep reserved, e.g. \"2GiB\" or \"500MB\"; takes precedence over --storage-usage-watermark")
	installCmd.Flags().BoolVarP(&opts.PrintUsageStat, "print-usage-stat", "p", false, "A flag to enable/disable usage statistic output to stderr")
	installCmd.Run = func(cmd *cobra.Command, args []string) {
		watermark, watermarkInBytes := resolveWatermark(cmd, opts.UsageWatermark, opts.ReservedStorage)
		installApp(cmd, args[0], &opts, watermark, watermarkInBytes)
	}
	rootCmd.AddCommand(installCmd)
}

func installApp(cmd *cobra.Command, appRef string, opts *installOptions, watermark uint64, watermarkInBytes bool) {
	err := compose.Install(cmd.Context(), config, appRef,
		compose.WithInstallProgress(update.GetInstallProgressPrinter()),
		compose.WithStorageWatermark(watermark, watermarkInBytes))
	var spaceErr *compose.InsufficientSpaceError
	if errors.As(err, &spaceErr) {
		if opts.PrintUsageStat {
			if b, err := json.Marshal(spaceErr.Usage); err == nil {
				fmt.Fprintln(os.Stderr, string(b))
			}
		}
		DieNotNilWithCode(err, exitCodeInsufficientSpace)
	}
	DieNotNil(err)
}

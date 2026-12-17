package composectl

import (
	"github.com/foundriesio/composeapp/pkg/compose"
	"github.com/foundriesio/composeapp/pkg/update"
	"github.com/spf13/cobra"
)

func init() {
	installCmd := &cobra.Command{
		Use:   "install <ref>",
		Short: "install <ref>",
		Long: `Install the compose project and the images of an app that is in the store.

A file that another version of the app in the store has and this one does not
is removed from the compose project, unless it was changed since.`,
		Args: cobra.ExactArgs(1),
		Run:  installApp,
	}
	rootCmd.AddCommand(installCmd)
}

func installApp(cmd *cobra.Command, args []string) {
	DieNotNil(compose.Install(cmd.Context(), config, args[0],
		compose.WithInstallProgress(update.GetInstallProgressPrinter())))
}

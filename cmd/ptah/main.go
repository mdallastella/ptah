// Command ptah records PipeWire system output and microphone into one file.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "ptah",
		Short:         "Record PipeWire system output and microphone into one file",
		SilenceUsage:  true,
		SilenceErrors: false,
	}
	root.AddCommand(newRecordCmd(), newDevicesCmd())
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the ptah version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version)
			return err
		},
	})
	return root
}

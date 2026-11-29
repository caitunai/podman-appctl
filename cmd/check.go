package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newCheckCommand() *cobra.Command {
	var bridge string
	command := &cobra.Command{
		Use:   "check",
		Short: "Check host network readiness without making changes",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			command.SilenceUsage = true
			if err := network.Check(command.Context(), command.ErrOrStderr(), bridge); err != nil {
				return err
			}
			_, err := fmt.Fprintln(command.OutOrStdout(), "Host network is ready")
			return err
		},
	}
	command.Flags().StringVar(&bridge, "bridge", "", "Check a single configured bridge (default all)")
	return command
}

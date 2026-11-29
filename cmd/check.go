package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newCheckCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Check host network readiness without making changes",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			command.SilenceUsage = true
			if err := network.Check(command.Context(), command.ErrOrStderr()); err != nil {
				return err
			}
			_, err := fmt.Fprintln(command.OutOrStdout(), "Host network is ready")
			return err
		},
	}
}

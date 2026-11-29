package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newInitCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Initialize the host bridge, IPv4 forwarding, SNAT, and supported DNS listener",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := network.Initialize(command.Context(), command.ErrOrStderr()); err != nil {
				return err
			}
			_, err := fmt.Fprintln(command.OutOrStdout(), "Host network is ready")
			return err
		},
	}
}

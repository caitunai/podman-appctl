package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newInitCommand() *cobra.Command {
	var bridge string
	command := &cobra.Command{
		Use:   "init",
		Short: "Initialize Appnet bridges, forwarding, NAT, and supported DNS listeners",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := network.Initialize(command.Context(), command.ErrOrStderr(), bridge); err != nil {
				return err
			}
			_, err := fmt.Fprintln(command.OutOrStdout(), "Host network is ready")
			return err
		},
	}
	command.Flags().StringVar(&bridge, "bridge", "", "Initialize a single configured bridge (default all)")
	return command
}

package cmd

import (
	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func Execute() error {
	root := &cobra.Command{
		Use:   "appnet",
		Short: "Manage host networking for rootless Podman containers",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	root.AddCommand(
		newConfigCommand(), newInitCommand(), newInstallCommand(), newCheckCommand(),
		newAttachCommand(), newDetachCommand(), newPodCommand(), newRemoveCommand(),
		newStatusCommand(network.ReadStatus), newIPCommand(network.ReadServiceIP), newInventoryCommand(),
		newListCommand("snat", "List bridge outbound IPv4 SNAT rules as JSON", network.ListSNAT), newDNATCommand(),
	)

	return root.Execute()
}

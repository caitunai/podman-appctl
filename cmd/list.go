package cmd

import (
	"context"
	"io"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newInventoryCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "list",
		Short: "List Appnet resources managed on this host",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newListCommand("pod", "List registered Podman pods and their IP and domain", network.ListPods),
		newListCommand("bridge", "List configured bridges, their IPv4 addresses and service domains", network.ListBridges),
		newListCommand("service", "List registered container and pod services and their IP and domain", network.ListServices),
		newListCommand("project", "List registered projects and their services", network.ListProjects),
		newContainerListCommand(),
		newListCommand("dns", "List gateway DNS listeners and Appnet service domains", network.ListDNS),
		newListCommand("veth", "List recorded Appnet veths and their attachment state", network.ListVeths),
		newListCommand("snat", "List bridge outbound IPv4 SNAT rules as JSON", network.ListSNAT),
	)
	return command
}

func newContainerListCommand() *cobra.Command {
	var podService string
	command := newListCommand("container", "List standalone containers and pod business containers",
		func(ctx context.Context, log io.Writer) (network.Inventory[network.ContainerListEntry], error) {
			return network.ListContainers(ctx, log, podService)
		})
	command.Flags().StringVar(&podService, "pod", "", "Select a pod by its Appnet service name")
	return command
}

func newListCommand[T any](name, description string, query func(context.Context, io.Writer) (T, error)) *cobra.Command {
	return &cobra.Command{
		Use:          name,
		Short:        description,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			result, err := query(command.Context(), command.ErrOrStderr())
			return writeJSONResult(command.OutOrStdout(), command.CommandPath(), result, err)
		},
	}
}

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newDNATCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "dnat",
		Short: "Manage inbound IPv4 port forwarding to Appnet services",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(newDNATAddCommand(), newDNATRemoveCommand())
	return command
}

func newDNATAddCommand() *cobra.Command {
	var forward network.DNATForward
	command := &cobra.Command{
		Use:          "add <service>",
		Short:        "Forward a port on physical host interfaces to a registered service",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			forward.Service = args[0]
			if err := network.AddDNAT(command.Context(), command.ErrOrStderr(), forward); err != nil {
				return err
			}
			_, err := fmt.Fprintf(command.OutOrStdout(), "Forwarding %s port %d to %s:%d\n", forward.Protocol, forward.HostPort, forward.Service, forward.ContainerPort)
			return err
		},
	}
	command.Flags().StringVar(&forward.Protocol, "protocol", "tcp", "Transport protocol (tcp or udp)")
	command.Flags().Uint16Var(&forward.HostPort, "host-port", 0, "Port on physical host interfaces")
	command.Flags().Uint16Var(&forward.ContainerPort, "container-port", 0, "Port inside the service container")
	command.Flags().StringArrayVar(&forward.ExcludeInterfaces, "exclude-interface", nil, "Exclude a physical ingress interface (repeat for each interface)")
	_ = command.MarkFlagRequired("host-port")
	_ = command.MarkFlagRequired("container-port")
	return command
}

func newDNATRemoveCommand() *cobra.Command {
	var protocol string
	var port uint16
	command := &cobra.Command{
		Use:          "remove",
		Short:        "Withdraw a saved host port mapping",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			if err := network.RemoveDNAT(command.Context(), command.ErrOrStderr(), protocol, port); err != nil {
				return err
			}
			_, err := fmt.Fprintf(command.OutOrStdout(), "Appnet DNAT withdrawn for %s port %d\n", protocol, port)
			return err
		},
	}
	command.Flags().StringVar(&protocol, "protocol", "tcp", "Transport protocol (tcp or udp)")
	command.Flags().Uint16Var(&port, "host-port", 0, "Host port of the saved mapping")
	_ = command.MarkFlagRequired("host-port")
	return command
}

package cmd

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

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
	command.AddCommand(
		newDNATAddCommand(),
		newDNATRemoveCommand(),
		newDNATApplyCommand(network.ApplyDNATBatch),
		newListCommand("list", "List registered inbound IPv4 mappings as JSON", network.ListDNAT),
	)
	return command
}

func newDNATApplyCommand(apply func(context.Context, io.Writer, network.DNATBatch) (network.DNATBatchResult, error)) *cobra.Command {
	var additions, removals []string
	command := &cobra.Command{
		Use:          "apply",
		Short:        "Apply a batch of changes to registered IPv4 port mappings",
		Example:      "  appnet dnat apply --add web:tcp:18080:80 --add dns:udp:15353:53",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(command *cobra.Command, _ []string) error {
			add, err := parseDNATForwards("--add", additions)
			if err != nil {
				return err
			}
			remove, err := parseDNATForwards("--remove", removals)
			if err != nil {
				return err
			}
			result, err := apply(command.Context(), command.ErrOrStderr(), network.DNATBatch{Add: add, Remove: remove})
			if err != nil && !result.Rejected {
				return err
			}
			return writeJSONResult(command.OutOrStdout(), "DNAT batch", result, err)
		},
	}
	const mapping = "SERVICE:PROTOCOL:HOST_PORT:CONTAINER_PORT[:EXCLUDED_IFACE...]"
	command.Flags().StringArrayVar(&additions, "add", nil, "Add or replace "+mapping+" (repeatable)")
	command.Flags().StringArrayVar(&removals, "remove", nil, "Withdraw the matching "+mapping+" (repeatable)")
	return command
}

func parseDNATForwards(flag string, values []string) ([]network.DNATForward, error) {
	forwards := make([]network.DNATForward, 0, len(values))
	for _, value := range values {
		fields := strings.Split(value, ":")
		if len(fields) < 4 {
			return nil, fmt.Errorf("%s %q: expected SERVICE:PROTOCOL:HOST_PORT:CONTAINER_PORT[:EXCLUDED_IFACE...]", flag, value)
		}
		host, hostErr := strconv.ParseUint(fields[2], 10, 16)
		container, containerErr := strconv.ParseUint(fields[3], 10, 16)
		if hostErr != nil || containerErr != nil || host == 0 || container == 0 {
			return nil, fmt.Errorf("%s %q: host and container ports must be between 1 and 65535", flag, value)
		}
		forward := network.DNATForward{
			Service:       fields[0],
			Protocol:      fields[1],
			HostPort:      uint16(host),
			ContainerPort: uint16(container),
		}
		if len(fields) > 4 {
			forward.ExcludeInterfaces = fields[4:]
		}
		forwards = append(forwards, forward)
	}
	return forwards, nil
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

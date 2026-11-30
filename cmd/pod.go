package cmd

import (
	"fmt"
	"net/netip"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newPodCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "pod",
		Short: "Create and remove rootless Podman pods with Appnet networking",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(newPodCreateCommand(), &cobra.Command{
		Use:          "remove <service>",
		Aliases:      []string{"rm"},
		Short:        "Remove a registered pod after its business containers have stopped",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if err := network.RemovePod(command.Context(), command.ErrOrStderr(), args[0]); err != nil {
				return err
			}
			result := struct {
				Version            int    `json:"version"`
				Service            string `json:"service"`
				RegistrationAbsent bool   `json:"registration_absent"`
			}{Version: 1, Service: args[0], RegistrationAbsent: true}
			return writeJSONResult(command.OutOrStdout(), "pod removal", result, nil)
		},
	})
	return command
}

func newPodCreateCommand() *cobra.Command {
	var project, bridge, address string
	var owner uint32
	command := &cobra.Command{
		Use:          "create <pod>",
		Short:        "Create a rootless pod and attach its initialized infra container",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			var addr netip.Addr
			if command.Flags().Changed("ipv4") {
				parsed, err := netip.ParseAddr(address)
				if err != nil {
					return fmt.Errorf("parse --ipv4: %w", err)
				}
				addr = parsed
			}
			result, err := network.CreatePod(command.Context(), command.ErrOrStderr(), args[0], project, bridge, owner, addr)
			if err != nil {
				return err
			}
			return writeServiceNetwork(command.OutOrStdout(), result)
		},
	}
	command.Flags().StringVar(&bridge, "bridge", "", "Configured Appnet bridge")
	command.Flags().StringVar(&address, "ipv4", "", "Fixed IPv4 in the selected bridge subnet (allocated automatically if omitted)")
	command.Flags().StringVar(&project, "project", "", "Project name (defaults to the pod name)")
	command.Flags().Uint32Var(&owner, "owner-uid", 0, "Rootless deployment UID when using the administrator root entry point")
	_ = command.MarkFlagRequired("bridge")
	return command
}

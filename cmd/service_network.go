package cmd

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/netip"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newAttachCommand() *cobra.Command {
	var entry network.Registration
	var address, bridge string
	command := &cobra.Command{
		Use:          "attach <service>",
		Short:        "Connect an initialized rootless Podman container or pod to the Appnet bridge",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			var requested *network.Registration
			flags := command.Flags()
			targetSpecified := flags.Changed("container-name") || flags.Changed("pod-name")
			if targetSpecified || flags.Changed("project") || flags.Changed("owner-uid") || flags.Changed("ipv4") {
				if !targetSpecified || !flags.Changed("project") || !flags.Changed("owner-uid") {
					return errors.New("first registration requires --project, --owner-uid and either --container-name or --pod-name")
				}
				registration := entry
				if flags.Changed("ipv4") {
					ipv4, err := netip.ParseAddr(address)
					if err != nil {
						return fmt.Errorf("parse --ipv4: %w", err)
					}
					registration.IPv4 = ipv4
				}
				requested = &registration
			}
			result, err := network.Attach(command.Context(), command.ErrOrStderr(), args[0], bridge, requested)
			if err != nil {
				return err
			}
			return writeServiceNetwork(command.OutOrStdout(), result)
		},
	}
	command.Flags().StringVar(&entry.Project, "project", "", "Project name for first registration")
	command.Flags().Uint32Var(&entry.OwnerUID, "owner-uid", 0, "Rootless Podman owner UID for first registration")
	command.Flags().StringVar(&entry.ContainerName, "container-name", "", "Podman container name for first registration")
	command.Flags().StringVar(&entry.PodName, "pod-name", "", "Podman pod name for first registration")
	command.Flags().StringVar(&address, "ipv4", "", "Fixed IPv4 for first registration (allocated automatically if omitted)")
	command.Flags().StringVar(&bridge, "bridge", "", "Appnet bridge (default or registered bridge if omitted)")
	command.MarkFlagsMutuallyExclusive("container-name", "pod-name")
	return command
}

func newDetachCommand() *cobra.Command {
	var remove bool
	var bridge string
	command := &cobra.Command{
		Use:          "detach <service>",
		Short:        "Disconnect a stopped container or pod from the Appnet bridge",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			result, err := network.Detach(command.Context(), command.ErrOrStderr(), args[0], bridge, remove)
			if err != nil {
				return err
			}
			return writeServiceNetwork(command.OutOrStdout(), result)
		},
	}
	command.Flags().BoolVar(&remove, "remove", false, "Remove the service registration and release its IPv4 address")
	command.Flags().StringVar(&bridge, "bridge", "", "Verify that the service belongs to this bridge before detaching")
	return command
}

func writeServiceNetwork(output io.Writer, result network.ServiceNetwork) error {
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode service network: %w", err)
	}
	if _, err := output.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write service network: %w", err)
	}
	return nil
}

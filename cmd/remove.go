package cmd

import (
	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newRemoveCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "remove",
		Short: "Remove Appnet services or bridges and their managed network resources",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(&cobra.Command{
		Use:          "service <service>",
		Short:        "Delete a registered Podman container or pod and its Appnet resources",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if err := network.RemoveService(command.Context(), command.ErrOrStderr(), args[0]); err != nil {
				return err
			}
			command.Println("Service absent from Appnet registration", args[0])
			return nil
		},
	}, &cobra.Command{
		Use:          "bridge <bridge>",
		Short:        "Delete a configured bridge and all containers or pods registered on it",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			result, err := network.RemoveBridge(command.Context(), command.ErrOrStderr(), args[0])
			if result.BackupPath != "" {
				command.PrintErrln("Configuration backup saved at", result.BackupPath)
			}
			if result.ResolverBackupPath != "" {
				command.PrintErrln("Container resolver backup saved at", result.ResolverBackupPath)
			}
			if err != nil {
				return err
			}
			command.Println("Bridge absent from Appnet configuration", args[0])
			return nil
		},
	})
	return command
}

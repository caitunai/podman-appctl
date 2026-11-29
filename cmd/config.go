package cmd

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/config"
)

func newConfigCommand() *cobra.Command {
	var preview, overwrite bool
	command := &cobra.Command{
		Use:   "config",
		Short: "Generate or validate host configuration",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			mode := config.Create
			switch {
			case preview:
				mode = config.Preview
			case overwrite:
				mode = config.Overwrite
			}

			result, err := config.Generate(mode)
			if result.BackupPath != "" {
				command.Println("Backup saved at", result.BackupPath)
			}
			if result.ResolverBackupPath != "" {
				command.Println("Container resolver backup saved at", result.ResolverBackupPath)
			}
			if err != nil {
				return err
			}
			if result.Path != "" {
				command.Println("Configuration template written to", result.Path)
			}
			if result.ResolverWritten {
				command.Println("Container resolver configuration written to", result.ResolverPath)
			} else if result.ResolverPath != "" {
				command.Println("Existing container resolver configuration kept at", result.ResolverPath)
			}
			if result.ResolverNeedsNameserver {
				command.PrintErrln("Before using the resolver configuration, set a reachable nameserver in", result.ResolverPath)
			}
			if len(result.MissingFields) != 0 {
				command.PrintErrln("Before initialization, fill in", strings.Join(result.MissingFields, ", "))
			}
			return nil
		},
	}
	command.Flags().BoolVar(&preview, "new", false, "Back up existing files and generate separate host and resolver templates")
	command.Flags().BoolVar(&overwrite, "overwrite", false, "Back up existing files and replace the active host and resolver configuration")
	command.MarkFlagsMutuallyExclusive("new", "overwrite")
	command.AddCommand(newConfigValidateCommand(), newConfigBridgeCommand())
	return command
}

func newConfigBridgeCommand() *cobra.Command {
	var subnet, gateway, lanInterface, lanAddress string
	command := &cobra.Command{
		Use:          "add-bridge <bridge>",
		Short:        "Add an Appnet bridge configuration and its resolver file",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if command.Flags().Changed("lan-interface") && (lanInterface == "" || lanAddress == "") {
				return errors.New("--lan-interface and --lan-address must both be non-empty")
			}
			result, err := config.AddBridge(args[0], subnet, gateway, lanInterface, lanAddress)
			if result.BackupPath != "" {
				command.Println("Backup saved at", result.BackupPath)
			}
			if err != nil {
				return err
			}
			command.Println("Bridge configured in", result.Path)
			command.Println("Container resolver configuration at", result.ResolverPath)
			return nil
		},
	}
	command.Flags().StringVar(&subnet, "subnet", "", "IPv4 subnet for the bridge")
	command.Flags().StringVar(&gateway, "gateway", "", "IPv4 gateway address for the bridge")
	command.Flags().StringVar(&lanInterface, "lan-interface", "", "Outbound interface for SNAT (defaults to host.lan_interface)")
	command.Flags().StringVar(&lanAddress, "lan-address", "", "Source IPv4 for SNAT (defaults to host.lan_address)")
	command.MarkFlagsRequiredTogether("lan-interface", "lan-address")
	_ = command.MarkFlagRequired("subnet")
	_ = command.MarkFlagRequired("gateway")
	return command
}

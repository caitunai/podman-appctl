package cmd

import (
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
			} else {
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
	command.AddCommand(newConfigValidateCommand())
	return command
}

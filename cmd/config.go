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
			if err != nil {
				return err
			}
			command.Println("Configuration template written to", result.Path)
			if len(result.MissingFields) != 0 {
				command.PrintErrln("Before initialization, fill in", strings.Join(result.MissingFields, ", "))
			}
			return nil
		},
	}
	command.Flags().BoolVar(&preview, "new", false, "Generate a separate template, backing up the active configuration if it exists")
	command.Flags().BoolVar(&overwrite, "overwrite", false, "Back up and replace the active configuration with the default template")
	command.MarkFlagsMutuallyExclusive("new", "overwrite")
	command.AddCommand(&cobra.Command{
		Use:   "validate [file]",
		Short: "Validate a host configuration file",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			path := config.DefaultPath
			if len(args) == 1 {
				path = args[0]
			}
			if err := config.Validate(path); err != nil {
				return err
			}
			command.Println("Configuration is valid at", path)
			return nil
		},
	})
	return command
}

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/config"
)

func newConfigValidateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "validate [file]",
		Short: "Validate a host configuration file",
		Long:  "Check a host TOML file with the current user's permissions. If no file is given, check " + config.DefaultPath + ".",
		Example: `  sudo appnet config validate
  appnet config validate ./candidate.toml`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			path := config.DefaultPath
			var err error
			if len(args) == 1 {
				path = args[0]
				err = config.Validate(path)
			} else {
				_, err = config.LoadNetworks()
			}
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(command.OutOrStdout(), "Configuration is valid at", path); err != nil {
				return fmt.Errorf("write validation result: %w", err)
			}
			return nil
		},
	}
}

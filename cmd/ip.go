package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newIPCommand(readIP func(context.Context, io.Writer, string, string) (network.ServiceIP, error)) *cobra.Command {
	var member string
	command := &cobra.Command{
		Use:          "ip <service>",
		Short:        "Report a registered container or pod's live Appnet IPv4 as JSON",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if command.Flags().Changed("member") && member == "" {
				return errors.New("--member must not be empty")
			}
			result, err := readIP(command.Context(), command.ErrOrStderr(), args[0], member)
			if err != nil {
				return fmt.Errorf("query IP for service %q: %w", args[0], err)
			}
			return writeJSONResult(command.OutOrStdout(), "IP result", result, nil)
		},
	}
	command.Flags().StringVar(&member, "member", "", "Select a running pod member by name or full container ID")
	return command
}

package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/network"
)

func newStatusCommand(readStatus func(context.Context, io.Writer, network.StatusFilter) (network.StatusReport, error)) *cobra.Command {
	var filter network.StatusFilter
	command := &cobra.Command{
		Use:          "status [service]",
		Short:        "Report Appnet networking and Podman status as JSON",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 1 && command.Flags().Changed("project") {
				return errors.New("select a service or use --project")
			}
			if command.Flags().Changed("project") && filter.Project == "" {
				return errors.New("--project must not be empty")
			}
			if len(args) == 1 {
				if args[0] == "" {
					return errors.New("service must not be empty")
				}
				filter.Service = args[0]
			}
			report, queryErr := readStatus(command.Context(), command.ErrOrStderr(), filter)
			data, err := json.Marshal(report)
			if err != nil {
				return errors.Join(queryErr, fmt.Errorf("encode status: %w", err))
			}
			if _, err := command.OutOrStdout().Write(append(data, '\n')); err != nil {
				return errors.Join(queryErr, fmt.Errorf("write status: %w", err))
			}
			return queryErr
		},
	}
	command.Flags().StringVar(&filter.Project, "project", "", "Report all registered services in this project")
	return command
}

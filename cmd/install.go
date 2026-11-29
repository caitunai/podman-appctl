package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/caitunai/appnet/internal/systemd"
)

func newInstallCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "install",
		Short: "Install Appnet support files",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(&cobra.Command{
		Use:   "service",
		Short: "Create the systemd host service file and print manual setup steps",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			path, err := systemd.InstallHostUnit()
			if err != nil {
				return err
			}
			return writeServiceSetup(command.OutOrStdout(), path)
		},
	})
	return command
}

func writeServiceSetup(output io.Writer, path string) error {
	_, err := fmt.Fprintf(output, `Created %[1]s

Run these steps manually on this host:

1. Review the unit and validate the Appnet configuration.
   ExecStart uses /usr/local/bin/appnet. If your root-managed binary is elsewhere,
   adjust both ExecStart and the validation command to use its absolute path.
   sudoedit %[1]s
   sudo /usr/local/bin/appnet config validate

2. Reload the systemd unit files.
   sudo systemctl daemon-reload

3. Enable the unit at boot and start it now.
   sudo systemctl enable --now %[2]s

4. Check for active (exited) and Host network is ready in the journal.
   sudo systemctl status %[2]s --no-pager
   sudo journalctl -u %[2]s -b --no-pager

5. After the next planned reboot, verify initialization in the current boot journal.
   sudo journalctl -u %[2]s -b --no-pager
`, path, systemd.HostUnitName)
	if err != nil {
		return fmt.Errorf("print setup steps for %q: %w", path, err)
	}
	return nil
}

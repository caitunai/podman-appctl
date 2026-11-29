package cmd

import (
	"strings"
	"testing"
)

func TestServiceSetupPrintsManualStepsInOrder(t *testing.T) {
	const path = "/etc/systemd/system/appnet.service"
	var output strings.Builder
	if err := writeServiceSetup(&output, path); err != nil {
		t.Fatal(err)
	}
	remaining := output.String()
	for _, step := range []string{
		"Created " + path,
		"sudoedit " + path,
		"sudo /usr/local/bin/appnet config validate",
		"sudo systemctl daemon-reload",
		"sudo systemctl enable --now appnet.service",
		"sudo systemctl status appnet.service --no-pager",
		"sudo journalctl -u appnet.service -b --no-pager",
		"After the next planned reboot",
		"sudo journalctl -u appnet.service -b --no-pager",
	} {
		_, rest, found := strings.Cut(remaining, step)
		if !found {
			t.Fatalf("missing or out-of-order step %q in %q", step, output.String())
		}
		remaining = rest
	}
}

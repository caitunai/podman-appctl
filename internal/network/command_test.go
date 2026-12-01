package network

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestRunCommandLogsOutputAndExit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var log bytes.Buffer
	stdout, err := runCommand(t.Context(), &log, "sh", "-c", `printf 'result\n'; printf 'diagnostic\n' >&2; exit 7`)
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 7 {
		t.Fatalf("runCommand returned %v, want exit status 7", err)
	}
	if string(stdout) != "result\n" {
		t.Errorf("stdout = %q, want result", stdout)
	}
	line, output, found := strings.Cut(log.String(), "\n")
	if !found || !strings.HasPrefix(line, "$ ") || !strings.Contains(line, `"-c"`) || !strings.Contains(line, "exit 7") {
		t.Errorf("missing command and arguments in log: %q", log.String())
	}
	if want := "stdout:\nresult\nstderr:\ndiagnostic\nexit status 7\n"; output != want {
		t.Errorf("logged result = %q, want %q", output, want)
	}
}

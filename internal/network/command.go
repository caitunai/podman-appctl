package network

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

const hostCommandPath = "/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin"

type commandRunner func(context.Context, string, ...string) ([]byte, error)

func systemProgram(name string) (string, error) {
	for dir := range strings.SplitSeq(hostCommandPath, ":") {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("required program %q was not found in the system paths", name)
}

func loggedCommands(log io.Writer) commandRunner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return runCommand(ctx, log, name, args...)
	}
}

func runCommand(ctx context.Context, log io.Writer, name string, args ...string) ([]byte, error) {
	path, err := systemProgram(name)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, path, args...)
	command.Env = []string{"PATH=" + hostCommandPath, "LANG=C"}
	command.Dir = "/"
	return runProcess(log, command)
}

func runProcess(log io.Writer, command *exec.Cmd) ([]byte, error) {
	var invocation strings.Builder
	fmt.Fprintf(&invocation, "%q", command.Path)
	for _, arg := range command.Args[1:] {
		fmt.Fprintf(&invocation, " %q", arg)
	}
	if _, err := fmt.Fprintln(log, "$ "+invocation.String()); err != nil {
		return nil, fmt.Errorf("log command: %w", err)
	}

	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	commandErr := command.Run()
	var result bytes.Buffer
	if stdout.Len() != 0 {
		fmt.Fprintf(&result, "stdout:\n%s\n", bytes.TrimSuffix(stdout.Bytes(), []byte("\n")))
	}
	if stderr.Len() != 0 {
		fmt.Fprintf(&result, "stderr:\n%s\n", bytes.TrimSuffix(stderr.Bytes(), []byte("\n")))
	}
	if commandErr != nil {
		fmt.Fprintln(&result, commandErr)
		commandErr = fmt.Errorf("run %s: %w", invocation.String(), commandErr)
	} else {
		fmt.Fprintln(&result, "exit status 0")
	}
	if _, err := result.WriteTo(log); err != nil {
		return nil, errors.Join(commandErr, fmt.Errorf("log command result: %w", err))
	}
	return stdout.Bytes(), commandErr
}

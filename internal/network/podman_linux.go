package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	hostCommandPath        = "/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin"
	podmanStateInitialized = "initialized"
)

func systemProgram(name string) (string, error) {
	for dir := range strings.SplitSeq(hostCommandPath, ":") {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("required program %q was not found in the system paths", name)
}

type podmanClient struct {
	path       string
	env        []string
	credential *syscall.Credential
	log        io.Writer
}

func newPodmanClient(uid uint32, log io.Writer) (podmanClient, error) {
	path, err := systemProgram("podman")
	if err != nil {
		return podmanClient{}, err
	}
	uidString := strconv.FormatUint(uint64(uid), 10)
	account, err := user.LookupId(uidString)
	if err != nil {
		return podmanClient{}, fmt.Errorf("look up rootless Podman owner %d: %w", uid, err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return podmanClient{}, fmt.Errorf("invalid account details for UID %d", uid)
	}
	groupIDs, err := account.GroupIds()
	if err != nil {
		return podmanClient{}, fmt.Errorf("look up groups for UID %d: %w", uid, err)
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, id := range groupIDs {
		group, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return podmanClient{}, fmt.Errorf("parse group for UID %d: %w", uid, err)
		}
		groups = append(groups, uint32(group))
	}
	return podmanClient{
		path: path,
		env: []string{
			"PATH=" + hostCommandPath,
			"LANG=C",
			"HOME=" + account.HomeDir,
			"USER=" + account.Username,
			"LOGNAME=" + account.Username,
			"XDG_RUNTIME_DIR=/run/user/" + uidString,
		},
		credential: &syscall.Credential{Uid: uid, Gid: uint32(gid), Groups: groups},
		log:        log,
	}, nil
}

func (client podmanClient) run(ctx context.Context, group string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, client.path, append([]string{"--remote=false", group}, args...)...)
	command.Env = client.env
	command.Dir = "/"
	command.SysProcAttr = &syscall.SysProcAttr{Credential: client.credential}
	return runProcess(client.log, command)
}

type inspectedContainer struct {
	ID    string
	State string
	Mode  string
	PID   int
	PodID string
	Infra bool
}

func (container inspectedContainer) readyForAttach() bool {
	return container.State == podmanStateInitialized && container.Mode == "none" && container.PID > 0
}

func (client podmanClient) inspect(ctx context.Context, name string) (inspectedContainer, error) {
	// Limit logged inspect data to identity, lifecycle and namespace inputs.
	const format = `{{.ID}} {{.Name}} {{.State.Status}} {{.HostConfig.NetworkMode}} {{.State.Pid}} {{if .Pod}}{{.Pod}}{{else}}-{{end}} {{.IsInfra}}`
	data, err := client.run(ctx, "container", "inspect", "--format", format, "--", name)
	if err != nil {
		return inspectedContainer{}, err
	}
	return parseInspectedContainer(data, name)
}

func parseInspectedContainer(data []byte, name string) (inspectedContainer, error) {
	fields := strings.Fields(string(data))
	if len(fields) != 7 || !containerID.MatchString(fields[0]) || (fields[1] != name && fields[0] != name) {
		return inspectedContainer{}, fmt.Errorf("invalid Podman inspection result for %q", name)
	}
	pid, err := strconv.Atoi(fields[4])
	if err != nil || pid < 0 {
		return inspectedContainer{}, fmt.Errorf("invalid Podman PID for %q", name)
	}
	podID := fields[5]
	if podID == "-" {
		podID = ""
	} else if !containerID.MatchString(podID) || podID == fields[0] {
		return inspectedContainer{}, fmt.Errorf("invalid Podman pod ID for container %q", name)
	}
	infra, err := strconv.ParseBool(fields[6])
	if err != nil || infra && podID == "" {
		return inspectedContainer{}, fmt.Errorf("invalid Podman infra flag for container %q", name)
	}
	return inspectedContainer{ID: fields[0], State: fields[2], Mode: fields[3], PID: pid, PodID: podID, Infra: infra}, nil
}

func (client podmanClient) lookup(ctx context.Context, name string) (inspectedContainer, bool, error) {
	if _, err := client.run(ctx, "container", "exists", "--", name); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
			return inspectedContainer{}, false, nil
		}
		return inspectedContainer{}, false, err
	}
	container, err := client.inspect(ctx, name)
	return container, true, err
}

func (client podmanClient) requireStopped(ctx context.Context, name string) error {
	container, found, err := client.lookup(ctx, name)
	if err != nil || !found {
		return err
	}
	switch container.State {
	case "configured", "exited", "stopped", "dead":
		if container.PID == 0 {
			return nil
		}
	}
	return fmt.Errorf("stop or clean up container %q before detaching it (state %s, PID %d)", name, container.State, container.PID)
}

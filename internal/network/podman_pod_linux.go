package network

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

type inspectedPod struct {
	ID        string
	Name      string
	State     string
	InfraID   string
	SharesNet bool
	Members   []podMember
}

type podMember struct {
	ID    string
	Name  string
	State string
}

func (client podmanClient) inspectPod(ctx context.Context, selector string) (inspectedPod, error) {
	const format = `{{.ID}} {{.Name}} {{if .InfraContainerID}}{{.InfraContainerID}}{{else}}-{{end}} {{.State}}{{range .SharedNamespaces}} {{.}}{{end}}{{range .Containers}}{{printf "\n%s %s %s" .ID .Name .State}}{{end}}`
	data, err := client.run(ctx, "pod", "inspect", "--format", format, "--", selector)
	if err != nil {
		return inspectedPod{}, err
	}
	return parseInspectedPod(data, selector)
}

func parseInspectedPod(data []byte, selector string) (inspectedPod, error) {
	header, members, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	fields := strings.Fields(header)
	if len(fields) < 4 || !containerID.MatchString(fields[0]) || (fields[0] != selector && fields[1] != selector) {
		return inspectedPod{}, fmt.Errorf("invalid Podman inspection result for pod %q", selector)
	}
	pod := inspectedPod{ID: fields[0], Name: fields[1], State: strings.ToLower(fields[3]), SharesNet: slices.Contains(fields[4:], "net")}
	if fields[2] != "-" {
		if !containerID.MatchString(fields[2]) || fields[2] == pod.ID {
			return inspectedPod{}, fmt.Errorf("invalid Podman infra container ID for pod %q", selector)
		}
		pod.InfraID = fields[2]
	}
	for line := range strings.Lines(members) {
		fields := strings.Fields(line)
		if len(fields) != 3 || !containerID.MatchString(fields[0]) || fields[0] == pod.ID {
			return inspectedPod{}, fmt.Errorf("invalid Podman member inspection result for pod %q", selector)
		}
		pod.Members = append(pod.Members, podMember{ID: fields[0], Name: fields[1], State: strings.ToLower(fields[2])})
	}
	return pod, nil
}

func (pod inspectedPod) requireRemovableMembers() error {
	var blocking []string
	for _, member := range pod.Members {
		if member.ID == pod.InfraID {
			continue
		}
		switch member.State {
		case "configured", "created", podmanStateInitialized, "exited", "stopped", "dead":
			continue
		}
		blocking = append(blocking, fmt.Sprintf("%s (%s, %s)", member.Name, member.ID, member.State))
	}
	if len(blocking) == 0 {
		return nil
	}
	slices.Sort(blocking)
	return fmt.Errorf("stop or finish these containers before removing pod %q: %s", pod.Name, strings.Join(blocking, "; "))
}

func (client podmanClient) removePod(ctx context.Context, id string) error {
	_, err := client.run(ctx, "pod", "rm", "--ignore", "--", id)
	if err == nil {
		return nil
	}
	// Podman checks container state again during removal. Report members that started after inspection.
	pod, found, inspectErr := client.lookupPod(ctx, id)
	if inspectErr != nil || !found {
		return errors.Join(err, inspectErr)
	}
	return errors.Join(pod.requireRemovableMembers(), err)
}

func (client podmanClient) lookupPod(ctx context.Context, selector string) (inspectedPod, bool, error) {
	if _, err := client.run(ctx, "pod", "exists", "--", selector); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
			return inspectedPod{}, false, nil
		}
		return inspectedPod{}, false, err
	}
	pod, err := client.inspectPod(ctx, selector)
	return pod, true, err
}

func (client podmanClient) lookupPodInfra(ctx context.Context, pod inspectedPod) (inspectedContainer, error) {
	if !pod.SharesNet || pod.InfraID == "" {
		return inspectedContainer{}, nil
	}
	infra, found, err := client.lookup(ctx, pod.InfraID)
	if err != nil || !found {
		return inspectedContainer{}, err
	}
	if !infra.Infra || infra.PodID != pod.ID {
		return inspectedContainer{}, fmt.Errorf("infra container %q does not belong to pod %q", infra.ID, pod.Name)
	}
	return infra, nil
}

func (client podmanClient) memberSharesNetwork(ctx context.Context, podID string, member podMember, namespace *pinnedNetwork) (bool, error) {
	container, found, err := client.lookup(ctx, member.ID)
	if err != nil {
		return false, fmt.Errorf("inspect pod member %q: %w", member.Name, err)
	}
	if !found || container.State != member.State || container.PID <= 0 || container.PodID != podID || container.Infra {
		return false, nil
	}
	shared, err := namespace.matchesProcess(container.PID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check network for pod member %q: %w", member.Name, err)
	}
	return shared, nil
}

func (pod inspectedPod) requireInactiveMembers() error {
	for _, member := range pod.Members {
		if member.ID == pod.InfraID {
			continue
		}
		switch member.State {
		case "configured", "created", "exited", "stopped", "dead":
			continue
		}
		return fmt.Errorf("stop pod %q member %s before changing its network (state %s)", pod.Name, member.ID, member.State)
	}
	return nil
}

func (client podmanClient) requirePodStopped(ctx context.Context, selector string) (string, error) {
	pod, found, err := client.lookupPod(ctx, selector)
	if err != nil || !found {
		return "", err
	}
	if err := pod.requireInactiveMembers(); err != nil {
		return "", err
	}
	// Inspect each member by ID to verify its PID has been cleared as well.
	for _, member := range pod.Members {
		if err := client.requireStopped(ctx, member.ID); err != nil {
			return "", fmt.Errorf("pod %q: %w", pod.Name, err)
		}
	}
	if pod.InfraID != "" && !slices.ContainsFunc(pod.Members, func(member podMember) bool { return member.ID == pod.InfraID }) {
		if err := client.requireStopped(ctx, pod.InfraID); err != nil {
			return "", fmt.Errorf("pod %q: %w", pod.Name, err)
		}
	}
	return pod.ID, nil
}

type inspectedEndpoint struct {
	Container inspectedContainer
	PodID     string
}

func (client podmanClient) inspectEndpoint(ctx context.Context, entry Registration) (inspectedEndpoint, error) {
	if entry.PodName == "" {
		container, err := client.inspect(ctx, entry.ContainerName)
		if err != nil {
			return inspectedEndpoint{}, err
		}
		if container.Infra {
			return inspectedEndpoint{}, fmt.Errorf("container %q is a pod's infra container, register the pod with --pod-name", entry.ContainerName)
		}
		if container.PodID != "" {
			pod, err := client.inspectPod(ctx, container.PodID)
			if err != nil {
				return inspectedEndpoint{}, err
			}
			if pod.SharesNet {
				return inspectedEndpoint{}, fmt.Errorf("container %q shares a pod network, register the pod with --pod-name", entry.ContainerName)
			}
		}
		return inspectedEndpoint{Container: container}, nil
	}
	pod, err := client.inspectPod(ctx, entry.PodName)
	if err != nil {
		return inspectedEndpoint{}, err
	}
	if !pod.SharesNet || pod.InfraID == "" {
		return inspectedEndpoint{}, fmt.Errorf("pod %q must share its network namespace through an infra container", pod.Name)
	}
	if err := pod.requireInactiveMembers(); err != nil {
		return inspectedEndpoint{}, err
	}
	infra, err := client.inspect(ctx, pod.InfraID)
	if err != nil {
		return inspectedEndpoint{}, err
	}
	if !infra.Infra || infra.PodID != pod.ID {
		return inspectedEndpoint{}, fmt.Errorf("infra container %q does not belong to pod %q", pod.InfraID, pod.Name)
	}
	return inspectedEndpoint{Container: infra, PodID: pod.ID}, nil
}

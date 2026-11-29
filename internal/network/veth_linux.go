package network

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
)

const namespaceArgument = "/proc/self/fd/3"

type serviceCommands struct {
	log io.Writer
}

func (commands serviceCommands) host(ctx context.Context, name string, args ...string) ([]byte, error) {
	path, err := systemProgram(name)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, path, args...)
	command.Env = []string{"PATH=" + hostCommandPath, "LANG=C"}
	command.Dir = "/"
	return runProcess(commands.log, command)
}

func (commands serviceCommands) ipWithNamespace(ctx context.Context, ns *pinnedNetwork, enter bool, args ...string) ([]byte, error) {
	return commands.withNetwork(ctx, ns, enter, "ip", args...)
}

func (commands serviceCommands) withNetwork(ctx context.Context, ns *pinnedNetwork, enter bool, name string, args ...string) ([]byte, error) {
	path, err := systemProgram(name)
	if err != nil {
		return nil, err
	}
	program := path
	if enter {
		program, err = systemProgram("nsenter")
		if err != nil {
			return nil, err
		}
		args = append([]string{"--net=" + namespaceArgument, "--", path}, args...)
	}
	command := exec.CommandContext(ctx, program, args...)
	command.Env = []string{"PATH=" + hostCommandPath, "LANG=C"}
	command.Dir = "/"
	command.ExtraFiles = []*os.File{ns.file}
	return runProcess(commands.log, command)
}

func (commands serviceCommands) links(ctx context.Context, ns *pinnedNetwork) ([]link, error) {
	args := []string{"-j", "-N", "-d", "link", "show"}
	var data []byte
	var err error
	if ns == nil {
		data, err = commands.host(ctx, "ip", args...)
	} else {
		data, err = commands.ipWithNamespace(ctx, ns, true, args...)
	}
	if err != nil {
		return nil, err
	}
	var links []link
	if err := json.Unmarshal(data, &links); err != nil {
		return nil, fmt.Errorf("decode veth link state: %w", err)
	}
	return links, nil
}

func findLink(links []link, name string) (link, bool) {
	for _, entry := range links {
		if entry.Name == name {
			return entry, true
		}
	}
	return link{}, false
}

func (commands serviceCommands) ownedVeth(ctx context.Context, current attachment) (link, bool, error) {
	links, err := commands.links(ctx, nil)
	if err != nil {
		return link{}, false, err
	}
	entry, found := findLink(links, current.HostInterface)
	if found && (entry.LinkInfo.Kind != "veth" || entry.Group != strconv.FormatUint(uint64(current.VethGroup), 10) || (entry.Master != "" && entry.Master != current.Bridge)) {
		return link{}, false, fmt.Errorf("interface %q does not match the Appnet veth record", current.HostInterface)
	}
	return entry, found, nil
}

func (commands serviceCommands) removeVeth(ctx context.Context, current attachment) error {
	_, found, err := commands.ownedVeth(ctx, current)
	if err != nil || !found {
		return err
	}
	_, err = commands.host(ctx, "ip", "link", "delete", "dev", current.HostInterface)
	if err != nil {
		// Podman may finish tearing down the peer while the deletion is in flight.
		if _, remains, probeErr := commands.ownedVeth(ctx, current); probeErr == nil && !remains {
			return nil
		}
	}
	return err
}

func (commands serviceCommands) connect(ctx context.Context, ns *pinnedNetwork, current attachment) error {
	endpoint, present, err := commands.ownedVeth(ctx, current)
	if err != nil {
		return err
	}
	links, err := commands.links(ctx, ns)
	if err != nil {
		return err
	}
	for _, entry := range links {
		if entry.Name != "lo" && (!present || entry.Name != containerInterface) {
			return fmt.Errorf("unexpected interface %q in container network namespace", entry.Name)
		}
	}
	if !present {
		if _, err := commands.ipWithNamespace(ctx, ns, false, "link", "add", "name", current.HostInterface,
			"group", strconv.FormatUint(uint64(current.VethGroup), 10), "type", "veth", "peer", "name", containerInterface, "netns", namespaceArgument); err != nil {
			return err
		}
		endpoint, present, err = commands.ownedVeth(ctx, current)
		if err != nil {
			return err
		}
		if !present {
			return fmt.Errorf("created veth %q was not found", current.HostInterface)
		}
		links, err = commands.links(ctx, ns)
		if err != nil {
			return err
		}
	}
	peer, found := findLink(links, containerInterface)
	if !found || peer.LinkInfo.Kind != "veth" || endpoint.Peer <= 0 || peer.Peer != endpoint.Index || peer.Index != endpoint.Peer {
		return fmt.Errorf("interface %q is not the peer of %q in the verified namespace", containerInterface, current.HostInterface)
	}
	if endpoint.Master == "" {
		if _, err := commands.host(ctx, "ip", "link", "set", "dev", current.HostInterface, "master", current.Bridge); err != nil {
			return err
		}
	}
	if !slices.Contains(endpoint.Flags, "UP") {
		if _, err := commands.host(ctx, "ip", "link", "set", "dev", current.HostInterface, "up"); err != nil {
			return err
		}
	}
	for _, args := range [][]string{
		{"link", "set", "dev", "lo", "up"},
		{"-4", "address", "replace", current.CIDR.String(), "broadcast", "+", "dev", containerInterface},
		{"link", "set", "dev", containerInterface, "up"},
		{"-4", "route", "replace", "default", "via", current.Gateway.String(), "dev", containerInterface},
	} {
		if _, err := commands.ipWithNamespace(ctx, ns, true, args...); err != nil {
			return err
		}
	}
	return nil
}

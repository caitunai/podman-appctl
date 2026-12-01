package network

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// CreatePod creates a rootless Pod, initializes its infra container and attaches it to Appnet.
func CreatePod(ctx context.Context, log io.Writer, name, project, bridge string, owner uint32, addr netip.Addr) (_ ServiceNetwork, resultErr error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return ServiceNetwork{}, err
	}
	if caller != 0 {
		if owner != 0 && owner != caller {
			return ServiceNetwork{}, fmt.Errorf("UID %d cannot create a pod for UID %d. %s", caller, owner, identity.AdministratorHint)
		}
		owner = caller
	} else if owner == 0 {
		return ServiceNetwork{}, errors.New("pod creation from the administrator root entry point requires --owner-uid")
	}
	entry := Registration{Project: cmp.Or(project, name), OwnerUID: owner, PodName: name, IPv4: addr}
	if err := entry.validate(name, false); err != nil {
		return ServiceNetwork{}, err
	}
	if !validServiceDNSName(name) {
		return ServiceNetwork{}, fmt.Errorf("pod name %q cannot form a valid .internal hostname", name)
	}
	if bridge == "" {
		return ServiceNetwork{}, errors.New("pod creation requires --bridge")
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return ServiceNetwork{}, err
	}
	defer store.close()
	networks, err := config.LoadNetworks()
	if err != nil {
		return ServiceNetwork{}, err
	}
	host, err := networks.Bridge(bridge)
	if err != nil {
		return ServiceNetwork{}, err
	}
	if err := authorizePodCreation(caller, host); err != nil {
		return ServiceNetwork{}, err
	}
	if _, exists := store.removalRegistration(name); exists {
		return ServiceNetwork{}, fmt.Errorf("service %q already has an Appnet registration or attachment", name)
	}
	entry, err = store.resolveServiceIPv4(name, entry, host)
	if err != nil {
		return ServiceNetwork{}, err
	}
	client, err := newPodmanClient(owner, log)
	if err != nil {
		return ServiceNetwork{}, err
	}
	output, createErr := client.run(ctx, "pod", "create", "--name", name, "--network=none", "--infra=true", "--share=ipc,net,uts", "--exit-policy=continue")
	podID := strings.TrimSpace(string(output))
	if !containerID.MatchString(podID) {
		if createErr != nil {
			return ServiceNetwork{}, fmt.Errorf("create pod %q: %w", name, createErr)
		}
		return ServiceNetwork{}, fmt.Errorf("creation of pod %q returned an invalid ID, inspect the pod before retrying", name)
	}
	commands := serviceCommands{log: log}
	defer func() {
		if resultErr == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		pod, found, err := client.lookupPod(cleanup, podID)
		if err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("inspect pod %q before rollback: %w", name, err))
			return
		}
		for _, member := range pod.Members {
			if member.ID != pod.InfraID {
				resultErr = errors.Join(resultErr, fmt.Errorf("pod %q was left in place because it already contains %q", name, member.Name))
				return
			}
		}
		if found {
			if err := client.removePod(cleanup, podID); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("roll back pod %q: %w", name, err))
				return
			}
		}
		if _, exists := store.removalRegistration(name); exists {
			if _, err := store.detach(cleanup, commands, caller, name, "", true); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("roll back Appnet state for pod %q: %w", name, err))
			}
		}
	}()
	if createErr != nil {
		return ServiceNetwork{}, fmt.Errorf("create pod %q: %w", name, createErr)
	}
	pod, err := client.inspectPod(ctx, podID)
	if err != nil {
		return ServiceNetwork{}, err
	}
	if pod.Name != name || !pod.SharesNet || pod.InfraID == "" {
		return ServiceNetwork{}, fmt.Errorf("created pod %q does not have the expected name or shared network infra", name)
	}
	if _, err := client.run(ctx, "container", "init", "--", pod.InfraID); err != nil {
		return ServiceNetwork{}, fmt.Errorf("initialize infra for pod %q: %w", name, err)
	}
	result, err := store.attach(ctx, commands, caller, name, bridge, &entry, podID)
	if err != nil {
		return ServiceNetwork{}, fmt.Errorf("attach new pod %q: %w", name, err)
	}
	return result, nil
}

func authorizePodCreation(caller uint32, bridge config.HostNetwork) error {
	if caller != 0 && caller != bridge.OwnerUID {
		return fmt.Errorf("UID %d is not authorized to register a pod on bridge %q. Administrator pod creation requires --owner-uid. %s", caller, bridge.Bridge, identity.AdministratorHint)
	}
	return nil
}

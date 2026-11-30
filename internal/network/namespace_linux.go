package network

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

type pinnedNetwork struct {
	file  *os.File
	pidfd int
	id    namespaceID
}

func pinContainerNetwork(pid int, uid uint32) (*pinnedNetwork, error) {
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, fmt.Errorf("pin container process %d: %w", pid, err)
	}
	file, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
	if err != nil {
		_ = unix.Close(pidfd)
		return nil, fmt.Errorf("open container network namespace: %w", err)
	}
	network := &pinnedNetwork{file: file, pidfd: pidfd}
	if err := network.verify(uid); err != nil {
		network.close()
		return nil, err
	}
	return network, nil
}

func (network *pinnedNetwork) verify(uid uint32) error {
	fd := int(network.file.Fd())
	kind, err := unix.IoctlRetInt(fd, unix.NS_GET_NSTYPE)
	if err != nil || kind != unix.CLONE_NEWNET {
		return errors.New("container network descriptor is not a network namespace")
	}
	network.id, err = identifyNamespace(fd)
	if err != nil {
		return fmt.Errorf("identify container network namespace: %w", err)
	}
	host, err := os.Open("/proc/self/ns/net")
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	hostID, err := identifyNamespace(int(host.Fd()))
	if err != nil {
		return err
	}
	if network.id == hostID {
		return errors.New("refusing to configure the host network namespace as a container")
	}
	if err := verifyNamespaceOwner(fd, uid); err != nil {
		return err
	}
	return network.alive()
}

func verifyNamespaceOwner(netfd int, want uint32) error {
	initial, err := os.Open("/proc/self/ns/user")
	if err != nil {
		return err
	}
	defer func() { _ = initial.Close() }()
	initialID, err := identifyNamespace(int(initial.Fd()))
	if err != nil {
		return err
	}
	owner, err := unix.IoctlRetInt(netfd, unix.NS_GET_USERNS)
	if err != nil {
		return fmt.Errorf("identify user namespace for the container network: %w", err)
	}
	defer func() { _ = unix.Close(owner) }()
	for {
		identity, err := identifyNamespace(owner)
		if err != nil {
			return err
		}
		if identity == initialID {
			return errors.New("container network namespace belongs to the host user namespace")
		}
		parent, err := unix.IoctlRetInt(owner, unix.NS_GET_PARENT)
		if err != nil {
			return fmt.Errorf("verify ancestry of container user namespace: %w", err)
		}
		parentID, err := identifyNamespace(parent)
		if err != nil || parentID == initialID {
			_ = unix.Close(parent)
			if err != nil {
				return err
			}
			uid, err := unix.IoctlGetUint32(owner, unix.NS_GET_OWNER_UID)
			if err != nil {
				return fmt.Errorf("get container user namespace owner: %w", err)
			}
			if uid != want {
				return fmt.Errorf("container namespace belongs to UID %d, expected %d", uid, want)
			}
			return nil
		}
		_ = unix.Close(owner)
		owner = parent
	}
}

func identifyNamespace(fd int) (namespaceID, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return namespaceID{}, err
	}
	return namespaceID{Device: uint64(stat.Dev), Inode: stat.Ino}, nil
}

func (network *pinnedNetwork) alive() error {
	if err := unix.PidfdSendSignal(network.pidfd, 0, nil, 0); err != nil {
		return fmt.Errorf("container process is no longer available: %w", err)
	}
	return nil
}

func (network *pinnedNetwork) confirm(pid int) error {
	matches, err := network.matchesProcess(pid)
	if err != nil {
		return err
	}
	if !matches {
		return errors.New("container changed its network namespace")
	}
	return network.alive()
}

func (network *pinnedNetwork) matchesProcess(pid int) (bool, error) {
	file, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
	if err != nil {
		return false, fmt.Errorf("open network namespace for process %d: %w", pid, err)
	}
	defer func() { _ = file.Close() }()
	current, err := identifyNamespace(int(file.Fd()))
	if err != nil {
		return false, err
	}
	return current == network.id, nil
}

func (network *pinnedNetwork) close() {
	_ = network.file.Close()
	_ = unix.Close(network.pidfd)
}

func ownerUID(info os.FileInfo) uint32 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Uid
	}
	return ^uint32(0)
}

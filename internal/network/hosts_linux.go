package network

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/caitunai/appnet/internal/atomicfile"
)

const (
	hostsFile        = "hosts"
	serviceDNSSuffix = ".internal"
	serviceHostsTag  = "Appnet managed service"
)

func validServiceDNSName(service string) bool {
	if !serviceName.MatchString(service) {
		return false
	}
	for label := range strings.SplitSeq(service, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.ContainsRune(label, '_') {
			return false
		}
	}
	return true
}

func managedServiceHost(line string) (string, netip.Addr) {
	entry, comment, _ := strings.Cut(line, "#")
	if strings.TrimSpace(comment) != serviceHostsTag {
		return "", netip.Addr{}
	}
	fields := strings.Fields(entry)
	if len(fields) != 2 {
		return "", netip.Addr{}
	}
	service, hasSuffix := strings.CutSuffix(fields[1], serviceDNSSuffix)
	addr, err := netip.ParseAddr(fields[0])
	if !hasSuffix || !validServiceDNSName(service) || err != nil || !addr.Is4() {
		return "", netip.Addr{}
	}
	return service, addr
}

// An invalid address removes the record for the service.
func updateServiceHost(contents, service string, addr netip.Addr) (string, error) {
	name := service + serviceDNSSuffix
	var record string
	if addr.IsValid() {
		record = addr.String() + "\t" + name + "\t# " + serviceHostsTag + "\n"
	}
	var result strings.Builder
	var written bool
	for line := range strings.Lines(contents) {
		managed, _ := managedServiceHost(line)
		if managed == service {
			if record != "" && !written {
				result.WriteString(record)
				written = true
			}
			continue
		}
		if record != "" && hostsHasName(line, name) {
			return "", fmt.Errorf("hostname %q already belongs to another hosts record", name)
		}
		result.WriteString(line)
	}
	if record != "" && !written {
		if contents != "" && !strings.HasSuffix(contents, "\n") {
			result.WriteByte('\n')
		}
		result.WriteString(record)
	}
	return result.String(), nil
}

func hostsHasName(line, name string) bool {
	entry, _, _ := strings.Cut(line, "#")
	fields := strings.Fields(entry)
	if len(fields) < 2 {
		return false
	}
	return slices.ContainsFunc(fields[1:], func(alias string) bool {
		return strings.EqualFold(strings.TrimSuffix(alias, "."), name)
	})
}

func setServiceHost(service string, addr netip.Addr) error {
	if err := editHosts(func(contents string) (string, error) {
		return updateServiceHost(contents, service, addr)
	}); err != nil {
		return fmt.Errorf("update %s%s in /etc/hosts: %w", service, serviceDNSSuffix, err)
	}
	return nil
}

// The service registry lock also serializes edits to Appnet's hosts records.
func (store *serviceStore) pruneServiceHosts(subnet netip.Prefix) error {
	return editHosts(func(contents string) (string, error) {
		return store.attachedServiceHosts(contents, subnet), nil
	})
}

func (store *serviceStore) attachedServiceHosts(contents string, subnet netip.Prefix) string {
	var result strings.Builder
	for line := range strings.Lines(contents) {
		service, addr := managedServiceHost(line)
		entry, registered := store.entries[service]
		current, recorded := store.attachments[service]
		// Bridge removal runs after its services have been deleted. Other registrations still own their records.
		outsideRemoval := subnet.IsValid() && (!subnet.Contains(addr) || registered || recorded)
		if service == "" || outsideRemoval || entry.IPv4 == addr && current.Registration.IPv4 == addr {
			result.WriteString(line)
		}
	}
	return result.String()
}

func editHosts(edit func(string) (string, error)) error {
	root, err := os.OpenRoot("/etc")
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(hostsFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || !rootOwned(info) {
		return errors.New("hosts must be a regular file owned and writable only by root")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	contents := string(data)
	updated, err := edit(contents)
	if err != nil || updated == contents {
		return err
	}
	current, err := root.Lstat(hostsFile)
	if err != nil {
		return err
	}
	currentStat, ok := current.Sys().(*syscall.Stat_t)
	if !ok || !os.SameFile(info, current) || stat.Ctim != currentStat.Ctim {
		return errors.New("hosts changed during the update, retry the operation")
	}
	return atomicfile.ReplaceWithGroup(root, hostsFile, []byte(updated), info.Mode(), int(stat.Gid))
}

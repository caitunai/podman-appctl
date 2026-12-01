package systemd

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/identity"
)

// HostUnitName is the systemd unit for initializing the host network.
const HostUnitName = "appnet.service"

//go:embed appnet.service
var hostUnit []byte

// InstallHostUnit creates the unit file without contacting systemd.
func InstallHostUnit() (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("installing the host unit requires Linux")
	}
	if err := identity.RequireAdministrator("installing the host unit"); err != nil {
		return "", err
	}
	return installHostUnit("/etc/systemd/system")
}

func installHostUnit(directory string) (string, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", fmt.Errorf("open systemd unit directory %q: %w", directory, err)
	}
	defer func() { _ = root.Close() }()
	path := filepath.Join(directory, HostUnitName)
	if err := atomicfile.Write(root, HostUnitName, hostUnit, 0o644, false); err != nil {
		return "", fmt.Errorf("create systemd unit %q: %w", path, err)
	}
	return path, nil
}

package identity

import (
	"errors"
	"fmt"
	"os"
	"strconv"
)

// AdministratorHint describes how a full sudo administrator can request root scope.
const AdministratorHint = "With full sudo access, replace 'sudo appnet' with 'sudo env -u SUDO_UID /usr/local/bin/appnet' and keep the original subcommand and arguments"

// PrivilegedUID returns the invoking UID for an Appnet command running as root.
// Sudo supplies SUDO_UID under the documented NOSETENV policy.
func PrivilegedUID() (uint32, error) {
	sudoUID, present := os.LookupEnv("SUDO_UID")
	return privilegedUID(os.Getuid(), os.Geteuid(), sudoUID, present)
}

func privilegedUID(real, effective int, sudoUID string, present bool) (uint32, error) {
	if effective != 0 {
		return 0, errors.New("Appnet requires root or an authorized sudo rule")
	}
	if real != 0 {
		return uint32(real), nil
	}
	if !present {
		return 0, nil
	}
	uid, err := strconv.ParseUint(sudoUID, 10, 32)
	if err != nil || uid == uint64(^uint32(0)) {
		return 0, errors.New("invalid SUDO_UID for Appnet operation")
	}
	return uint32(uid), nil
}

// RequireAdministrator reserves a host-wide operation for the administrator entry point.
func RequireAdministrator(operation string) error {
	uid, err := PrivilegedUID()
	if err != nil {
		return err
	}
	if uid != 0 {
		return AdministratorRequired(operation)
	}
	return nil
}

// AdministratorRequired reports that an operation is reserved for root.
func AdministratorRequired(operation string) error {
	return fmt.Errorf("%s requires the administrator root entry point. %s", operation, AdministratorHint)
}

package atomicfile

import (
	"crypto/rand"
	"errors"
	"os"
)

// Write publishes a complete file inside root. With replace disabled, an existing destination is preserved.
func Write(root *os.Root, name string, contents []byte, mode os.FileMode, replace bool) error {
	return write(root, name, contents, mode, replace, -1)
}

// ReplaceWithGroup publishes a complete replacement with the specified group ownership.
func ReplaceWithGroup(root *os.Root, name string, contents []byte, mode os.FileMode, gid int) error {
	return write(root, name, contents, mode, true, gid)
}

func write(root *os.Root, name string, contents []byte, mode os.FileMode, replace bool, gid int) error {
	staged := ".appnet-" + rand.Text()
	file, err := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(staged) }()

	if gid != -1 {
		err = file.Chown(-1, gid)
	}
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		_, err = file.Write(contents)
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if replace {
		return root.Rename(staged, name)
	}
	return root.Link(staged, name)
}

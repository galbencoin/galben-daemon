package daemon

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"galben.org/node"
	"golang.org/x/sys/windows"
)

// createPrivateDir creates a missing directory that only the current user, the
// system and the administrators can access. Its files inherit the same access.
// It does not change an existing one.
func createPrivateDir(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	err = windows.CreateDirectory(name, sa)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		// Report a file with this name, like the other platforms.
		return os.MkdirAll(path, 0700)
	}
	if err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// protectDir checks a directory that belongs to the daemon. An existing one
// keeps its access list, which protects nothing by itself: every private file
// has its own.
func protectDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("expected a directory")
	}
	return nil
}

// pipeName returns a new name, so that another program cannot take it first.
func pipeName() string { return `\\.\pipe\galbend-` + node.CompiledNetwork() + "-" + rand.Text() }

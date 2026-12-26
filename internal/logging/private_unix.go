//go:build unix

package logging

import (
	"os"
	"syscall"
)

func privateFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1 && info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0
}

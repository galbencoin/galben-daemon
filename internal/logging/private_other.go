//go:build !unix

package logging

import "os"

// privateFile can only check the type of the file on this platform.
func privateFile(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}

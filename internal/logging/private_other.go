//go:build !unix

package logging

import "os"

func privateFile(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}

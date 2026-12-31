package daemon

import (
	"os"
	"path/filepath"
)

// Rotation keeps every archive in the log directory. Reserve both network
// trees, including aliases of directories inside them, before opening the log.
func nodeLogConflict(dataDir, logFile string) bool {
	if logFile == "" {
		return false
	}
	dir, _ := filepath.Split(logFile)
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		// The logger reports missing or inaccessible parent directories.
		return false
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return true
	}
	for _, network := range []string{"mainnet", "testnet"} {
		if within(filepath.Join(dataDir, network), dir) {
			return true
		}
	}
	return false
}

// insideDir reports whether a log file would be in a directory reserved for
// other files, or below it.
func insideDir(reserved, logFile string) bool {
	if logFile == "" {
		return false
	}
	dir, err := filepath.Abs(filepath.Dir(logFile))
	if err != nil {
		return true
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		// The logger reports missing or inaccessible parent directories.
		return false
	}
	return within(reserved, dir)
}

// within reports whether an existing directory is another one, or is below it. A
// directory that cannot be examined counts as a match.
func within(reserved, dir string) bool {
	info, err := os.Stat(reserved)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	// Compare every parent directory by identity, so links cannot hide a
	// match.
	for current := dir; ; current = filepath.Dir(current) {
		parent, err := os.Stat(current)
		if err != nil || os.SameFile(info, parent) {
			return true
		}
		if filepath.Dir(current) == current {
			return false
		}
	}
}

// Package daemon provides command-line parsing and foreground lifecycle.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"

	"galben.org/node"
)

const (
	ExitSuccess     = 0
	ExitOperational = 1
	ExitUsage       = 2
)

type effectiveConfig struct {
	Network         string
	ProtocolVersion int
	Config          node.Config
}

func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// Run handles informational actions without opening a node. A running node
// remains in the foreground until ctx is cancelled, then closes synchronously.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	defaults, err := node.DefaultConfig()
	if err != nil {
		fmt.Fprintln(stderr, "configuration defaults:", err)
		return ExitOperational
	}
	a, flags, err := parse(args, defaults, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "galbend:", err)
		return ExitUsage
	}
	switch {
	case a.help:
		flags.SetOutput(stdout)
		flags.Usage()
		return ExitSuccess
	case a.version:
		if _, err := fmt.Fprintf(stdout, "galbend %s network=%s protocol=%d\n", buildVersion(), node.CompiledNetwork(), node.ProtocolVersion); err != nil {
			fmt.Fprintln(stderr, "write version:", err)
			return ExitOperational
		}
		return ExitSuccess
	case a.printConfig:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(effectiveConfig{Network: node.CompiledNetwork(), ProtocolVersion: node.ProtocolVersion, Config: a.config}); err != nil {
			fmt.Fprintln(stderr, "write configuration:", err)
			return ExitOperational
		}
		return ExitSuccess
	}
	if ctx.Err() != nil {
		return ExitSuccess
	}
	n, err := node.Open(ctx, a.config, nil)
	if err != nil {
		if ctx.Err() != nil && onlyCancellation(err, ctx.Err()) {
			return ExitSuccess
		}
		fmt.Fprintln(stderr, "open node:", err)
		return ExitOperational
	}
	<-ctx.Done()
	if err := n.Close(); err != nil {
		fmt.Fprintln(stderr, "close node:", err)
		return ExitOperational
	}
	return ExitSuccess
}

// A cancelled startup is clean only if no independent cleanup error was joined.
func onlyCancellation(err, cause error) bool {
	if err == cause {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !onlyCancellation(part, cause) {
				return false
			}
		}
		return true
	}
	if inner := errors.Unwrap(err); inner != nil {
		return onlyCancellation(inner, cause)
	}
	return false
}

// Package daemon provides command-line parsing and foreground lifecycle.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strings"
	"syscall"

	"galben.org/daemon/internal/logging"
	"galben.org/node"
)

const (
	ExitSuccess     = 0
	ExitOperational = 1
	ExitUsage       = 2
)

type effectiveConfig struct {
	Network             string
	ProtocolVersion     int
	Config              node.Config
	LogLevel, LogFormat string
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
		logging.New(stderr, "warn", "text").With("component", "daemon").Error("Configuration defaults failed")
		return ExitOperational
	}
	a, flags, err := parse(args, defaults, stderr)
	if err != nil {
		message := "Invalid arguments or configuration; see --help"
		if logErr := logging.Validate(a.logLevel, a.logFormat); logErr != nil {
			message = logErr.Error()
		}
		logging.New(stderr, "error", a.logFormat).With("component", "daemon").Error(message)
		return ExitUsage
	}
	logger, closeLogs := logging.Stream(stderr, a.logLevel, a.logFormat)
	defer closeLogs()
	log := logger.With("component", "daemon")
	switch {
	case a.help:
		flags.SetOutput(stdout)
		flags.Usage()
		return ExitSuccess
	case a.version:
		if _, err := fmt.Fprintf(stdout, "galbend %s network=%s protocol=%d\n", buildVersion(), node.CompiledNetwork(), node.ProtocolVersion); err != nil {
			log.Error("Write version failed")
			return ExitOperational
		}
		return ExitSuccess
	case a.printConfig:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(effectiveConfig{Network: node.CompiledNetwork(), ProtocolVersion: node.ProtocolVersion, Config: a.config, LogLevel: a.logLevel, LogFormat: a.logFormat}); err != nil {
			log.Error("Write configuration failed")
			return ExitOperational
		}
		return ExitSuccess
	}
	if ctx.Err() != nil {
		return ExitSuccess
	}
	restore := logging.Dependencies(logger, a.logLevel)
	defer restore()
	log.Info("Starting node", "network", node.CompiledNetwork(), "protocol", node.ProtocolVersion)
	n, err := node.OpenWithLogger(ctx, a.config, nil, logger)
	if err != nil {
		if ctx.Err() != nil && onlyCancellation(err, ctx.Err()) {
			return ExitSuccess
		}
		log.Error("Open node failed", "reason", startupReason(err))
		return ExitOperational
	}
	d := n.Diagnostics()
	log.Info("Node started", "network", d.Network, "peer_id", d.PeerID, "addresses", d.ListenAddresses, "height", d.Height, "state", d.State)
	<-ctx.Done()
	log.Info("Closing node")
	if err := n.Close(); err != nil {
		log.Error("Close node failed")
		return ExitOperational
	}
	log.Info("Node closed")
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

// Do not emit arbitrary errors: they may include supplied paths or secrets.
func startupReason(err error) string {
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return "address already in use"
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "permission denied"
	case errors.Is(err, syscall.ENOSPC):
		return "no space left on device"
	}
	if strings.HasPrefix(err.Error(), "lock node directory ") {
		return "node directory lock failed"
	}
	switch err.Error() {
	case "mainnet genesis block hash is not configured", "invalid mainnet genesis block hash length",
		"mainnet startup requires an approved genesis and calibrated difficulty":
		return err.Error()
	}
	return "node initialization failed"
}

package logging

import (
	"log/slog"
	"sync"

	golog "github.com/ipfs/go-log/v2"
	"github.com/libp2p/go-libp2p/gologshim"
	"go.uber.org/zap/zapcore"
)

// Both libp2p logging APIs use the go-log core. Install the bridge before
// opening any hosts. Dependency payloads are intentionally not forwarded:
// they may contain arbitrary remote data, local paths or credentials.
func init() {
	gologshim.SetDefaultHandler(golog.SlogHandler())
}

// dependencyMu prevents two daemon runs in one process from sharing the
// global loggers.
var dependencyMu sync.Mutex

// dependencyCore receives the messages of the dependencies. It keeps their
// level and discards their content.
type dependencyCore struct {
	mu     sync.Mutex
	logger *slog.Logger
	level  zapcore.Level
}

// These methods implement zapcore.Core.
func (c *dependencyCore) Enabled(level zapcore.Level) bool  { return level >= c.level }
func (c *dependencyCore) With([]zapcore.Field) zapcore.Core { return c }
func (c *dependencyCore) Check(entry zapcore.Entry, checked *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(entry.Level) {
		return checked.AddCore(entry, c)
	}
	return checked
}
func (c *dependencyCore) Write(entry zapcore.Entry, _ []zapcore.Field) error {
	level := slog.LevelError
	switch entry.Level {
	case zapcore.DebugLevel:
		level = slog.LevelDebug
	case zapcore.InfoLevel:
		level = slog.LevelInfo
	case zapcore.WarnLevel:
		level = slog.LevelWarn
	}
	message := "[daemon] P2P dependency diagnostic"
	// This message is common and harmless, so it keeps its fixed text.
	if entry.Message == "failed to resolve local interface addresses" {
		message = "[daemon] Failed to resolve local interface addresses"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logger != nil {
		c.logger.Log(nil, level, message)
	}
	return nil
}
func (c *dependencyCore) Sync() error { return nil }

// Dependencies redirects the process-wide P2P loggers for one daemon run.
// Restore their previous configuration only after the node has closed.
func Dependencies(logger *slog.Logger, level string) func() {
	dependencyMu.Lock()
	previous := golog.GetConfig()
	previousDefault := slog.Default()
	if level == "trace" {
		level = "debug"
	}
	l, _ := golog.Parse(level)
	golog.SetupLogging(golog.Config{Level: l})
	core := &dependencyCore{logger: logger.With("component", "p2p-dependency"), level: zapcore.Level(l)}
	golog.SetPrimaryCore(core)
	return func() {
		core.mu.Lock()
		core.logger = nil
		core.mu.Unlock()
		golog.SetupLogging(previous)
		if slog.Default() != previousDefault {
			slog.SetDefault(previousDefault)
		}
		dependencyMu.Unlock()
	}
}

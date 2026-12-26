// Package logging configures the daemon's diagnostic stream.
package logging

import (
	"errors"
	"io"
	"log/slog"
	"sync"
)

const levelTrace = slog.LevelDebug - 4

func Level(value string) (slog.Level, error) {
	switch value {
	case "trace":
		return levelTrace, nil
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelWarn, errors.New("log-level must be error, warn, info, debug or trace")
	}
}

func Validate(level, format string) error {
	if _, err := Level(level); err != nil {
		return err
	}
	if format != "text" && format != "json" {
		return errors.New("log-format must be text or json")
	}
	return nil
}

// New uses UTC timestamps. Callers supply only public, explicitly selected
// attributes; arbitrary configuration, errors and peer payloads are not logged.
func New(w io.Writer, level, format string) *slog.Logger {
	l, _ := Level(level)
	opts := &slog.HandlerOptions{Level: l, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.LevelKey && a.Value.Any() == levelTrace {
			return slog.String(slog.LevelKey, "TRACE")
		}
		if a.Key == slog.TimeKey {
			return slog.Time(a.Key, a.Value.Time().UTC())
		}
		return a
	}}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

// Stream detaches the output at shutdown, even if a dependency still
// holds a reference to a logger from this run.
func Stream(w io.Writer, level, format string) (*slog.Logger, func()) {
	output := &streamWriter{w: w}
	return New(output, level, format), func() {
		output.mu.Lock()
		output.w = nil
		output.mu.Unlock()
	}
}

type streamWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.w == nil {
		return len(p), nil
	}
	return w.w.Write(p)
}

package logging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
)

// Options contains the filter and the rotation settings.
type Options struct {
	LogComponents string
	LogFile       string
	LogMaxSizeMiB int64
	LogMaxFiles   int
}

// Validate checks the limits and the component names.
func (o Options) Validate() error {
	if o.LogMaxSizeMiB < 1 || o.LogMaxSizeMiB > math.MaxInt64>>20 {
		return errors.New("log-max-size-mib must be positive and fit in bytes")
	}
	if o.LogMaxFiles < 1 {
		return errors.New("log-max-files must be positive")
	}
	if o.LogComponents != "" {
		for _, name := range strings.Split(o.LogComponents, ",") {
			switch name {
			case "daemon", "node", "p2p", "discovery", "sync", "storage", "ledger", "validation", "mempool", "gossip", "p2p-dependency", "mining", "wallet", "rpc":
			default:
				return errors.New("invalid log-components list; see --help")
			}
		}
	}
	return nil
}

// InvalidField returns the name of the first option that Validate rejects, or
// an empty text.
func (o Options) InvalidField() string {
	valid := Options{LogMaxSizeMiB: 1, LogMaxFiles: 1}
	for _, x := range []struct {
		name string
		only Options
	}{
		{"LogMaxSizeMiB", Options{LogMaxSizeMiB: o.LogMaxSizeMiB, LogMaxFiles: valid.LogMaxFiles}},
		{"LogMaxFiles", Options{LogMaxSizeMiB: valid.LogMaxSizeMiB, LogMaxFiles: o.LogMaxFiles}},
		{"LogComponents", Options{LogComponents: o.LogComponents, LogMaxSizeMiB: valid.LogMaxSizeMiB, LogMaxFiles: valid.LogMaxFiles}},
	} {
		if x.only.Validate() != nil {
			return x.name
		}
	}
	return ""
}

// componentHandler shows only the selected components. Daemon errors always
// pass.
type componentHandler struct {
	slog.Handler
	selected  map[string]bool
	component string
}

// WithAttrs remembers the component that the logger declares.
func (h componentHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "component" {
			h.component = a.Value.String()
		}
	}
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// WithGroup keeps the filter in the new handler.
func (h componentHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

// Handle writes the record if its component is selected.
func (h componentHandler) Handle(ctx context.Context, r slog.Record) error {
	name := h.component
	if name == "" {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "component" {
				name = a.Value.String()
				return false
			}
			return true
		})
	}
	if h.selected[name] || name == "daemon" && r.Level >= slog.LevelError {
		return h.Handler.Handle(ctx, r)
	}
	return nil
}

// Open creates the logger of the daemon. The returned function closes the
// output and must be called at the end.
func Open(stderr io.Writer, level, format string, o Options) (*slog.Logger, func(), error) {
	if err := o.Validate(); err != nil {
		return nil, nil, err
	}
	var output io.Writer = stderr
	var file *fileOutput
	if o.LogFile != "" {
		log, err := openRotating(o.LogFile, o.LogMaxSizeMiB<<20, o.LogMaxFiles)
		if err != nil {
			return nil, nil, err
		}
		file = &fileOutput{stderr: stderr, log: log, diagnostic: New(stderr, "error", format).With("component", "daemon")}
		output = file
	}
	logger, detach := Stream(output, level, format)
	if o.LogComponents != "" {
		selected := make(map[string]bool)
		for _, name := range strings.Split(o.LogComponents, ",") {
			selected[name] = true
		}
		logger = slog.New(componentHandler{Handler: logger.Handler(), selected: selected})
	}
	return logger, func() {
		detach()
		if file != nil {
			file.close()
		}
	}, nil
}

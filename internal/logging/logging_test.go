// Levels, formats and the filter for messages of the dependencies.

package logging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	golog "github.com/ipfs/go-log/v2"
	"github.com/libp2p/go-libp2p/gologshim"
)

func TestLevelsAndFormats(t *testing.T) {
	for _, level := range []string{"debug", "info", "warn", "error"} {
		for _, format := range []string{"text", "json"} {
			t.Run(level+"/"+format, func(t *testing.T) {
				var output bytes.Buffer
				logger := New(&output, level, format).With("component", "test")
				logger.Debug("debug event")
				logger.Info("info event")
				logger.Warn("warn event")
				logger.Error("error event")
				levels := []string{"debug", "info", "warn", "error"}
				want := false
				for _, name := range levels {
					want = want || name == level
					if strings.Contains(output.String(), name+" event") != want {
						t.Fatal(output.String())
					}
				}
				scanner := bufio.NewScanner(&output)
				for scanner.Scan() {
					if format == "json" {
						var row struct{ Time, Level, Component, Msg string }
						if err := json.Unmarshal(scanner.Bytes(), &row); err != nil || row.Component != "test" {
							t.Fatal(scanner.Text(), err)
						}
						if stamp, err := time.Parse(time.RFC3339Nano, row.Time); err != nil || stamp.Location() != time.UTC {
							t.Fatal(row.Time, err)
						}
					} else if !strings.Contains(scanner.Text(), "component=test") || !strings.Contains(scanner.Text(), "Z level=") {
						t.Fatal(scanner.Text())
					}
				}
				if err := scanner.Err(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestDependencyDiagnostics(t *testing.T) {
	var output bytes.Buffer
	legacy := golog.Logger("test-legacy")
	modern := gologshim.Logger("test-modern")
	for _, level := range []string{"warn", "debug", "error"} {
		output.Reset()
		restore := Dependencies(New(&output, level, "json"), level)
		legacy.Debugw("private key secret1", "seed", "secret2")
		modern.Info("password secret3", "credential", "secret4")
		legacy.Warnw("password secret5", "level", "debug", "credential", "secret6")
		modern.Error("private key secret7", "seed", "secret8")
		restore()
		if strings.Contains(output.String(), "secret") {
			t.Fatal(output.String())
		}
		scanner := bufio.NewScanner(&output)
		var got []string
		for scanner.Scan() {
			var row struct{ Level, Component string }
			if err := json.Unmarshal(scanner.Bytes(), &row); err != nil || row.Component != "p2p-dependency" {
				t.Fatal(scanner.Text(), err)
			}
			got = append(got, row.Level)
		}
		want := map[string]string{"warn": "WARN,ERROR", "debug": "DEBUG,INFO,WARN,ERROR", "error": "ERROR"}[level]
		if strings.Join(got, ",") != want {
			t.Fatal(level, got, want)
		}
	}
}

func TestStreamAfterClose(t *testing.T) {
	var output bytes.Buffer
	logger, closeLogs := Stream(&output, "debug", "json")
	logger.Info("before")
	closeLogs()
	before := output.String()
	logger.Error("after")
	if output.String() != before || !strings.Contains(before, "before") {
		t.Fatal(output.String())
	}
}

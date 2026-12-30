// Validation of the logging flags.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-marker.log")
	opts := []string{"--log-file", path, "--log-components=p2p,discovery,sync", "--log-level=trace", "--log-max-size-mib=1", "--log-max-files=2"}
	for _, action := range []string{"--help", "--version", "--print-config"} {
		var out, stderr bytes.Buffer
		if code := Run(context.Background(), append([]string{action}, opts...), &out, &stderr); code != ExitSuccess || stderr.Len() != 0 {
			t.Fatal(code, stderr.String())
		}
		if action == "--help" {
			for _, name := range []string{"log-components", "log-file", "log-max-size-mib", "log-max-files", "trace"} {
				if !strings.Contains(out.String(), name) {
					t.Fatal(name)
				}
			}
		}
		if action == "--print-config" {
			var c effectiveConfig
			if err := json.Unmarshal(out.Bytes(), &c); err != nil || c.LogFile != path || c.LogLevel != "trace" || c.LogComponents != "p2p,discovery,sync" || c.LogMaxSizeMiB != 1 || c.LogMaxFiles != 2 {
				t.Fatal(err, out.String())
			}
		}
	}
	var out, stderr bytes.Buffer
	var defaults effectiveConfig
	if code := Run(context.Background(), []string{"--print-config"}, &out, &stderr); code != ExitSuccess || json.Unmarshal(out.Bytes(), &defaults) != nil || defaults.LogLevel != "warn" || defaults.LogFile != "" || defaults.LogComponents != "" || defaults.LogMaxSizeMiB != 100 || defaults.LogMaxFiles != 5 {
		t.Fatal(code, out.String(), stderr.String())
	}
	for _, bad := range []string{"--log-max-size-mib=0", "--log-max-size-mib=8796093022208", "--log-max-files=-1", "--log-max-files=0", "--log-components=unknown", "--log-components=p2p,,sync"} {
		stderr.Reset()
		if code := Run(context.Background(), []string{"--log-file", path, bad}, &out, &stderr); code != ExitUsage || stderr.Len() == 0 || strings.Contains(stderr.String(), "private-marker") {
			t.Fatal(code, stderr.String())
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unexpected log file", err)
	}
	stderr.Reset()
	if code := Run(context.Background(), []string{"--log-components=sync", "--log-file", filepath.Join(path, "missing")}, &out, &stderr); code != ExitOperational || !strings.Contains(stderr.String(), "Open log file failed") || strings.Contains(stderr.String(), "private-marker") {
		t.Fatal(code, stderr.String())
	}
}

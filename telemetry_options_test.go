package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The options on the command line win over the file of --telemetry-json, and
// a level neither of them may have ends the run before anything is measured.
func TestTelemetryOptionsOverrideTheFile(t *testing.T) {
	// A result meant for the default server must not leave this machine.
	t.Setenv("HTTPS_PROXY", deadURL(t))

	var uploads atomic.Int32
	telemetry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		w.Write([]byte("id 42"))
	}))
	defer telemetry.Close()
	list := writeServerList(t, listedServer{1, "Up", mockBackend(t).URL, "empty.php"})

	for _, tc := range []struct {
		name    string
		level   string // in the file, which is left out when empty
		args    []string
		uploads int32
		err     string
	}{
		{"file enables", "basic", nil, 1, ""},
		{"file disables", "disabled", nil, 0, ""},
		{"option enables", "disabled", []string{"--telemetry-level", "basic"}, 1, ""},
		{"option disables", "basic", []string{"--telemetry-level", "disabled"}, 0, ""},
		{"unknown in the file", "Basic", nil, 0, "Unsupported telemetry level: Basic"},
		{"unknown and overridden", "Basic", []string{"--telemetry-level", "basic"}, 1, ""},
		{"unknown option", "basic", []string{"--telemetry-level", "all"}, 0, "Unsupported telemetry level: all"},
		{"message alone", "", []string{"--telemetry-extra", "hello"}, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uploads.Store(0)
			args := []string{"--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload"}
			if tc.level != "" {
				file := filepath.Join(t.TempDir(), "telemetry.json")
				if err := os.WriteFile(file, []byte(`{"telemetryLevel":"`+tc.level+`","server":"`+telemetry.URL+`"}`), 0o644); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--telemetry-json", file)
			}

			r := runCLI(t, append(args, tc.args...)...)

			code := 0
			if tc.err != "" {
				code = 1
			}
			if r.code != code || !strings.Contains(r.stderr, tc.err) {
				t.Errorf("exit status %d, want %d, and %q on stderr:\n%s", r.code, code, tc.err, r.stderr)
			}
			if strings.Contains(r.stderr, "Error when sending telemetry data") {
				t.Errorf("a result went to another server:\n%s", r.stderr)
			}
			if got := uploads.Load(); got != tc.uploads {
				t.Errorf("%d results sent, want %d", got, tc.uploads)
			}
		})
	}
}

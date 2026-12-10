package speedtest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/librespeed/speedtest-cli/defs"
)

func telemetryServerFor(t *testing.T, handler http.HandlerFunc) defs.TelemetryServer {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return defs.TelemetryServer{
		Server: srv.URL,
		Path:   "/telemetry.php",
		Share:  "/results/",
	}
}

func TestSendTelemetryReportsHTTPError(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		notWant string
	}{
		{
			name:    "not found",
			status:  http.StatusNotFound,
			body:    "File not found.",
			want:    "telemetry server returned HTTP 404 Not Found: File not found.",
			notWant: "invalid response",
		},
		{
			name:   "server error without a body",
			status: http.StatusInternalServerError,
			want:   "telemetry server returned HTTP 500 Internal Server Error",
		},
		{
			name:   "control characters in the body are removed",
			status: http.StatusBadGateway,
			body:   "bad\x1b[2Jgateway",
			want:   "telemetry server returned HTTP 502 Bad Gateway: bad[2Jgateway",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			telemetry := telemetryServerFor(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			link, err := sendTelemetry(telemetry, &defs.GetIPResult{}, 100, 50, 10, 1, "", defs.TelemetryExtra{ServerName: "test"})
			if err == nil {
				t.Fatalf("sendTelemetry returned link %q, want an error", link)
			}
			if link != "" {
				t.Errorf("link = %q, want no share link on failure", link)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			if tc.notWant != "" && strings.Contains(err.Error(), tc.notWant) {
				t.Errorf("error = %q, want it not to contain %q", err, tc.notWant)
			}
		})
	}
}

func TestSendTelemetryReturnsShareLink(t *testing.T) {
	telemetry := telemetryServerFor(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("id 12345"))
	})

	link, err := sendTelemetry(telemetry, &defs.GetIPResult{}, 100, 50, 10, 1, "", defs.TelemetryExtra{ServerName: "test"})
	if err != nil {
		t.Fatalf("sendTelemetry: %v", err)
	}
	want := telemetry.Server + "/results/?id=12345"
	if link != want {
		t.Errorf("link = %q, want %q", link, want)
	}
}

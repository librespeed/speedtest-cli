package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A download that is redirected to another server is reported with the
// protocol and the TLS it ran over, and not with those of the redirect.
func TestARedirectedDownloadReportsItsProtocol(t *testing.T) {
	start := func(t *testing.T, handler http.HandlerFunc, https, http2 bool) string {
		srv := httptest.NewUnstartedServer(handler)
		srv.EnableHTTP2 = http2
		if https {
			srv.StartTLS()
		} else {
			srv.Start()
		}
		t.Cleanup(srv.Close)
		return srv.URL
	}

	for _, tc := range []struct {
		name                        string
		frontTLS, backTLS, backH2   bool
		probeRedirected, withUpload bool
		firstStatus                 int    // of the first download, which is not redirected
		upload                      string // "413" or "unanswered", with a body that never ends
		protocol                    string
		tls                         bool
	}{
		{name: "to HTTP/2", backTLS: true, backH2: true, protocol: "HTTP/2.0", tls: true},
		{name: "to HTTP/2 with the probe", backTLS: true, backH2: true, probeRedirected: true, protocol: "HTTP/2.0", tls: true},
		{name: "same version, to TLS", backTLS: true, protocol: "HTTP/1.1", tls: true},
		{name: "same version, to plain HTTP", frontTLS: true, protocol: "HTTP/1.1"},
		{name: "after a 503", backTLS: true, backH2: true, firstStatus: 503, protocol: "HTTP/2.0", tls: true},
		{name: "after a 413", backTLS: true, backH2: true, firstStatus: 413, protocol: "HTTP/2.0", tls: true},
		{name: "after an empty answer", backTLS: true, backH2: true, firstStatus: 204, protocol: "HTTP/2.0", tls: true},
		// the upload stays with the server that was asked
		{name: "plain upload", backTLS: true, backH2: true, withUpload: true, protocol: "HTTP/2.0+HTTP/1.1"},
		{name: "plain upload cut with a 413", backTLS: true, backH2: true, withUpload: true, upload: "413", protocol: "HTTP/2.0+HTTP/1.1"},
		{name: "plain upload without an answer", backTLS: true, backH2: true, withUpload: true, upload: "unanswered", protocol: "HTTP/2.0+HTTP/1.1"},
		{name: "plain download", frontTLS: true, withUpload: true, protocol: "HTTP/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			back := start(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/garbage.php" {
					io.WriteString(w, "data")
				}
			}, tc.backTLS, tc.backH2)
			var failed atomic.Bool
			front := start(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case tc.firstStatus != 0 && r.URL.Path == "/garbage.php" && failed.CompareAndSwap(false, true):
					w.WriteHeader(tc.firstStatus)
				case r.URL.Path == "/garbage.php", tc.probeRedirected && r.URL.Path == "/empty.php":
					http.Redirect(w, r, back+r.URL.RequestURI(), http.StatusFound)
				case r.URL.Path == "/getIP.php":
					io.WriteString(w, `{"processedString":"127.0.0.1 - localhost","rawIspInfo":""}`)
				case tc.upload == "413" && r.Method == http.MethodPost:
					io.CopyN(io.Discard, r.Body, 1<<20)
					w.WriteHeader(http.StatusRequestEntityTooLarge)
				default:
					io.Copy(io.Discard, r.Body)
				}
			}, tc.frontTLS, false)

			var args []string
			if !tc.withUpload {
				args = append(args, "--no-upload")
			}
			if tc.upload != "" {
				args = append(args, "--no-pre-allocate")
			}
			protocol, tls := jsonReport(t, front, args...)
			if protocol != tc.protocol {
				t.Errorf("protocol = %q, want %q", protocol, tc.protocol)
			}
			if tls != tc.tls {
				t.Errorf("TLS reported: %t, want %t", tls, tc.tls)
			}
		})
	}
}

// jsonReport runs the CLI against url and returns the protocol of its report
// and whether it names TLS.
func jsonReport(t *testing.T, url string, args ...string) (protocol string, tls bool) {
	t.Helper()
	list := writeServerList(t, listedServer{1, "Server", url, "empty.php"})
	r := runCLI(t, append([]string{"--local-json", list, "--server", "1", "--skip-cert-verify",
		"--duration", "1", "--no-icmp", "--json"}, args...)...)
	if r.code != 0 {
		t.Fatalf("exit status %d, stderr:\n%s", r.code, r.stderr)
	}
	var reports []struct {
		Protocol string           `json:"protocol"`
		TLS      *json.RawMessage `json:"tls"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &reports); err != nil || len(reports) != 1 {
		t.Fatalf("stdout is not one JSON report: %v\n%s", err, r.stdout)
	}
	return reports[0].Protocol, reports[0].TLS != nil
}

// TLS that ends at an HTTPS proxy is not TLS to the server.
func TestTLSToAProxyIsNotReported(t *testing.T) {
	proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/garbage.php":
			io.WriteString(w, "data")
		case "/getIP.php":
			io.WriteString(w, `{"processedString":"127.0.0.1 - localhost","rawIspInfo":""}`)
		default:
			io.Copy(io.Discard, r.Body)
		}
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	for name, args := range map[string][]string{
		"measured":          nil,
		"upload unanswered": {"--no-download", "--no-pre-allocate"},
		"only probed":       {"--no-download", "--no-upload"},
	} {
		t.Run(name, func(t *testing.T) {
			if protocol, tls := jsonReport(t, "http://speed.test", args...); protocol != "HTTP/1.1" || tls {
				t.Errorf("protocol %q, TLS reported: %t", protocol, tls)
			}
		})
	}
}

// Uploads cut off by the end of the test do not add a version to that of a
// server that answers with HTTP/1.0.
func TestHTTP10IsReportedAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := ""
		switch r.URL.Path {
		case "/garbage.php":
			body = "data"
		case "/getIP.php":
			body = `{"processedString":"127.0.0.1 - localhost","rawIspInfo":""}`
		default:
			io.Copy(io.Discard, r.Body)
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "HTTP/1.0 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}))
	t.Cleanup(srv.Close)
	if protocol, _ := jsonReport(t, srv.URL, "--no-pre-allocate"); protocol != "HTTP/1.0" {
		t.Errorf("protocol %q, want HTTP/1.0", protocol)
	}
}

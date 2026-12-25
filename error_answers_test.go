package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// answeringBackend answers the IP lookup and the telemetry upload as told.
func answeringBackend(t *testing.T, ipStatus int, ip string, telemetryStatus int, telemetry string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/empty.php":
		case "/getIP.php":
			// not only pages: the Node backend sends plain text as this too
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(ipStatus)
			w.Write([]byte(ip))
		case "/results/telemetry.php":
			w.WriteHeader(telemetryStatus)
			w.Write([]byte(telemetry))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// clientOf returns the client that a run with --json reported.
func clientOf(t *testing.T, r cliResult) (ip, org string) {
	t.Helper()

	var reports []struct {
		Client struct {
			IP  string `json:"ip"`
			Org string `json:"org"`
		} `json:"client"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &reports); r.code != 0 || err != nil || len(reports) != 1 {
		t.Fatalf("exit status %d and %v, want 0 and a report of one server:\n%s%s", r.code, err, r.stdout, r.stderr)
	}
	return reports[0].Client.IP, reports[0].Client.Org
}

// An error page of the IP lookup is not taken for the client's address,
// whatever its status, and the run goes on without one.
func TestErrorPageIsNotTheClientAddress(t *testing.T) {
	const noAddress = "the IP info request did not return an address"

	for _, tc := range []struct {
		name   string
		status int
		answer string
		reason string
	}{
		{"error status", http.StatusServiceUnavailable, `{"processedString":"192.0.2.1","rawIspInfo":{"ip":"192.0.2.1","org":"Error page"}}`, "the IP info request returned HTTP 503 Service Unavailable"},
		{"HTML page", http.StatusOK, "<html><head><title>Service unavailable</title></head></html>", noAddress},
		{"error text", http.StatusOK, "Service unavailable", noAddress},
		{"PHP warning", http.StatusOK, "<br />\n<b>Warning</b>: Undefined index<br />\n192.0.2.1", noAddress},
		{"error in JSON", http.StatusOK, `{"error":"Service unavailable"}`, noAddress},
		{"JSON without an address", http.StatusOK, `{"processedString":"","rawIspInfo":""}`, noAddress},
		{"nothing", http.StatusOK, "", noAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := answeringBackend(t, tc.status, tc.answer, http.StatusOK, "")
			list := writeServerList(t, listedServer{1, "Up", backend.URL, "empty.php"})
			args := []string{"--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload"}

			if ip, org := clientOf(t, runCLI(t, append(args, "--json")...)); ip != "" || org != "" {
				t.Errorf("client = %q of %q, want it empty", ip, org)
			}

			for _, mode := range [][]string{nil, {"--json", "--debug"}} {
				r := runCLI(t, append(args, mode...)...)
				if want := "No IP info: " + tc.reason + "\n"; r.code != 0 || strings.Count(r.stderr, want) != 1 {
					t.Errorf("%v: exit status %d, want 0, and %q once on stderr:\n%s", mode, r.code, want, r.stderr)
				}
				if strings.Contains(r.stderr, "testing from") {
					t.Errorf("%v: an address is announced without one:\n%s", mode, r.stderr)
				}
			}
		})
	}
}

// What a backend says about the client is shown as it is, also when it sends
// the address as plain text or hides a part of it.
func TestClientIsShownAsTheBackendNamesIt(t *testing.T) {
	for _, tc := range []struct{ answer, said, ip, org string }{
		{"192.0.2.1", "192.0.2.1", "192.0.2.1", ""},
		{"\n2001:db8::1 - Example ISP, CZ (20 km)\n", "2001:db8::1 - Example ISP, CZ (20 km)", "2001:db8::1", ""},
		{"192.0.2.1, 198.51.100.7 - Example ISP", "192.0.2.1, 198.51.100.7 - Example ISP", "192.0.2.1", ""},
		{"\ufeff" + `{"processedString":"192.0.2.1 - Example ISP","rawIspInfo":""}`, "192.0.2.1 - Example ISP", "192.0.2.1", ""},
		{`{"processedString":"192.0.2.x - Example ISP","rawIspInfo":{"org":"Example ISP"}}`, "192.0.2.x - Example ISP", "", "Example ISP"},
	} {
		backend := answeringBackend(t, http.StatusOK, tc.answer, http.StatusOK, "")
		list := writeServerList(t, listedServer{1, "Up", backend.URL, "empty.php"})
		args := []string{"--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload"}

		r := runCLI(t, args...)
		if want := "You're testing from: " + tc.said + "\n"; r.code != 0 || !strings.Contains(r.stderr, want) || strings.Contains(r.stderr, "No IP info") {
			t.Errorf("exit status %d, want 0, and only %q on stderr:\n%s", r.code, want, r.stderr)
		}
		if ip, org := clientOf(t, runCLI(t, append(args, "--json")...)); ip != tc.ip || org != tc.org {
			t.Errorf("%q: client = %q of %q, want %q of %q", tc.answer, ip, org, tc.ip, tc.org)
		}
	}
}

// Only an answer that names a stored result gives a share link.
func TestShareLinkNeedsAStoredResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		answer string
		id     string
		err    string
	}{
		{"stored", http.StatusOK, "id 42", "42", ""},
		{"line break", http.StatusOK, "id 42\n", "42", ""},
		{"byte order mark", http.StatusOK, "\ufeffid 42", "42", ""},
		{"not stored", http.StatusOK, "id ", "", "server returned invalid response: id"},
		{"error text", http.StatusOK, "error unavailable", "", "server returned invalid response: error unavailable"},
		{"longer error text", http.StatusOK, "id not found", "", "server returned invalid response: id not found"},
		{"warning after the ID", http.StatusOK, "id 42\n<br/>Warning", "", "server returned invalid response: id 42<br/>Warning"},
		{"error status", http.StatusInternalServerError, "id 42", "", "telemetry server returned HTTP 500 Internal Server Error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := answeringBackend(t, http.StatusOK, "{}", tc.status, tc.answer)
			list := writeServerList(t, listedServer{1, "Up", backend.URL, "empty.php"})

			r := runCLI(t, "--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload", "--json", "--telemetry-server", backend.URL)

			if r.code != 0 {
				t.Errorf("exit status %d, want 0", r.code)
			}
			var reports []struct {
				Share string `json:"share"`
			}
			if err := json.Unmarshal([]byte(r.stdout), &reports); err != nil || len(reports) != 1 {
				t.Fatalf("stdout is not a report of one server: %v\n%s", err, r.stdout)
			}
			want := ""
			if tc.id != "" {
				want = backend.URL + "/results/?id=" + tc.id
			}
			if reports[0].Share != want {
				t.Errorf("share = %q, want %q", reports[0].Share, want)
			}
			if tc.err != "" && !strings.Contains(r.stderr, "Error when sending telemetry data: "+tc.err) {
				t.Errorf("stderr does not say %q:\n%s", tc.err, r.stderr)
			}
		})
	}
}

package defs

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A server that redirects only some of the pings has not fallen back to
// another protocol, whatever the other server speaks, so all of them count but
// the first.
func TestPingsRedirectedNowAndThenAreCounted(t *testing.T) {
	for name, http2 := range map[string]bool{"to HTTP/1.1": false, "to HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			elsewhere := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			elsewhere.EnableHTTP2 = http2
			elsewhere.StartTLS()
			t.Cleanup(elsewhere.Close)
			old := http.DefaultClient
			http.DefaultClient = elsewhere.Client()
			t.Cleanup(func() { http.DefaultClient = old })

			var pings atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := pings.Add(1)
				if n == 1 {
					// what a handshake costs, for one
					time.Sleep(300 * time.Millisecond)
				}
				if n%2 == 0 {
					http.Redirect(w, r, elsewhere.URL, http.StatusFound)
				}
			}))
			t.Cleanup(srv.Close)

			s := Server{Server: srv.URL}
			ping, _, err := s.PingAndJitter(12)
			if err != nil {
				t.Fatal(err)
			}
			if ping > 150 {
				t.Errorf("ping %.0f ms: only the first one was counted", ping)
			}
		})
	}
}

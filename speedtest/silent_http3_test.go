package speedtest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"github.com/librespeed/speedtest-cli/defs"
	"github.com/librespeed/speedtest-cli/output"
)

// silentNote is what auto mode says about a server whose UDP stopped getting
// through.
const silentNote = "failed: timeout: no recent network activity, falling back to TCP\n"

// cuttableServer serves handler over TCP, advertising HTTP/3, and over QUIC
// behind a relay on the same port. Once cut is set the relay drops every
// datagram either way and tells nobody, like a path that swallows UDP.
func cuttableServer(t *testing.T, handler http.HandlerFunc) (srv *httptest.Server, cut *atomic.Bool) {
	cut = new(atomic.Bool)
	advertising := func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := net.SplitHostPort(r.Host)
		w.Header().Set("Alt-Svc", `h3=":`+port+`"`)
		handler(w, r)
	}
	srv = httptest.NewUnstartedServer(http.HandlerFunc(advertising))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	front, err := net.ListenPacket("udp", srv.Listener.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { front.Close() })
	behind, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &http3.Server{Handler: http.HandlerFunc(advertising), TLSConfig: http3.ConfigureTLSConfig(srv.TLS.Clone())}
	go s.Serve(behind)
	t.Cleanup(func() { s.Close(); behind.Close() })
	go relay(t, front, behind.LocalAddr().String(), cut)
	return srv, cut
}

func relay(t *testing.T, front net.PacketConn, server string, cut *atomic.Bool) {
	upstreams := map[string]net.Conn{}
	buf := make([]byte, 1<<16)
	for {
		n, client, err := front.ReadFrom(buf)
		if err != nil {
			for _, up := range upstreams {
				up.Close()
			}
			return
		}
		up := upstreams[client.String()]
		if up == nil {
			if up, err = net.Dial("udp", server); err != nil {
				t.Error(err)
				return
			}
			upstreams[client.String()] = up
			go func() {
				buf := make([]byte, 1<<16)
				for {
					n, err := up.Read(buf)
					if errors.Is(err, net.ErrClosed) {
						return
					}
					if err == nil && !cut.Load() {
						front.WriteTo(buf[:n], client)
					}
				}
			}()
		}
		if !cut.Load() {
			up.Write(buf[:n])
		}
	}
}

// stderrOf returns what f wrote to stderr, where the messages go.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	oldStderr, oldDefault := os.Stderr, output.Default
	os.Stderr = file
	output.Default = output.New(false, false)
	defer func() { os.Stderr, output.Default = oldStderr, oldDefault }()
	f()
	b, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// setState puts host into state, whatever it was in.
func (t *protoTransport) setState(host, state string) {
	t.move(host, t.stateOf(host), state)
}

func workerRequest(t *testing.T, worker int, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(defs.WithWorker(context.Background(), worker), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// endless answers with data until the client is gone.
func endless(w http.ResponseWriter, r *http.Request) {
	chunk := make([]byte, 16<<10)
	for r.Context().Err() == nil {
		if _, err := w.Write(chunk); err != nil {
			return
		}
		http.NewResponseController(w).Flush()
		time.Sleep(time.Millisecond)
	}
}

// A download whose UDP stops getting through ends after a few seconds, and
// the next request goes over TCP at once. Without that the rest of the test
// measures nothing and passes for a slow link.
func TestAutoFallsBackWhenADownloadGoesSilent(t *testing.T) {
	srv, cut := cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/endless" {
			endless(w, r)
			return
		}
		io.WriteString(w, r.Proto)
	})
	c := newTestClient(t, "auto", srv)
	note := stderrOf(t, func() {
		// the probe moves the server to HTTP/3
		protoOf(t, c, http.MethodGet, srv.URL)
		resp, err := c.Do(workerRequest(t, 0, http.MethodGet, srv.URL+"/endless", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.Proto != "HTTP/3.0" {
			t.Fatalf("the download ran over %s, want HTTP/3.0", resp.Proto)
		}
		if _, err := io.CopyN(io.Discard, resp.Body, 64<<10); err != nil {
			t.Fatal(err)
		}
		cut.Store(true)
		start := time.Now()
		_, err = io.Copy(io.Discard, resp.Body)
		var idle *quic.IdleTimeoutError
		if !errors.As(err, &idle) {
			t.Fatalf("the download ended with %v after %s, want an idle timeout", err, time.Since(start))
		}
		// before the next request can ask, as the connection itself may not
		// be marked as closed yet
		u, _ := url.Parse(srv.URL)
		pt := c.Transport.(*protoTransport)
		pt.mu.Lock()
		if state := pt.hosts[u.Host]; state != "tcp" {
			t.Errorf("the server is on %q once the download has failed, want tcp", state)
		}
		pt.mu.Unlock()

		start = time.Now()
		next, err := c.Do(workerRequest(t, 0, http.MethodGet, srv.URL, nil))
		if err != nil {
			t.Fatal(err)
		}
		next.Body.Close()
		if next.Proto != "HTTP/2.0" {
			t.Errorf("the next request ran over %s, want HTTP/2.0", next.Proto)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("the next request took %s, as if QUIC was tried again", took)
		}
	})
	if n := strings.Count(note, silentNote); n != 1 {
		t.Errorf("told %d times, want once: %q", n, note)
	}
}

// Workers whose uploads go silent together move the server to TCP once.
func TestAutoTellsOfASilentServerOnce(t *testing.T) {
	const workers = 3
	var waiting sync.WaitGroup
	waiting.Add(workers)
	srv, cut := cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.ProtoMajor == 3 {
			waiting.Done()
			<-r.Context().Done()
			return
		}
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, r.Proto)
	})
	c := newTestClient(t, "auto", srv)
	note := stderrOf(t, func() {
		protoOf(t, c, http.MethodGet, srv.URL)
		var done sync.WaitGroup
		for worker := range workers {
			req := workerRequest(t, worker, http.MethodPost, srv.URL, strings.NewReader("x"))
			done.Go(func() {
				resp, err := c.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				var idle *quic.IdleTimeoutError
				if !errors.As(err, &idle) {
					t.Errorf("worker %d got %v, want an idle timeout", worker, err)
				}
			})
		}
		arrived := make(chan struct{})
		go func() { waiting.Wait(); close(arrived) }()
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Error("not every upload arrived over HTTP/3")
		}
		cut.Store(true)
		done.Wait()
		if got := protoOf(t, c, http.MethodPost, srv.URL); got != "HTTP/2.0" {
			t.Errorf("the next upload used %s, want HTTP/2.0", got)
		}
	})
	if n := strings.Count(note, silentNote); n != 1 {
		t.Errorf("told %d times, want once: %q", n, note)
	}
}

// A request that finds its connection already silent was not sent, so it
// goes over TCP whole, whatever its method.
func TestAutoSendsAPostOverTCPAfterSilence(t *testing.T) {
	srv, cut := cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.Proto+" "+string(b))
	})
	c := newTestClient(t, "auto", srv)
	note := stderrOf(t, func() {
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.Proto != "HTTP/3.0" {
			t.Fatalf("the probe ran over %s, want HTTP/3.0", resp.Proto)
		}
		cut.Store(true)
		time.Sleep(5 * time.Second)

		resp, err = c.Post(srv.URL, "text/plain", strings.NewReader("payload"))
		if err != nil {
			t.Fatalf("the POST went nowhere: %v", err)
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); string(b) != "HTTP/2.0 payload" {
			t.Errorf("the server saw %q, want the whole POST over HTTP/2.0", b)
		}
	})
	if n := strings.Count(note, silentNote); n != 1 {
		t.Errorf("told %d times, want once: %q", n, note)
	}
}

// A server that takes longer over an answer than auto mode lets a connection
// stay silent is not silent: its QUIC stack still answers.
func TestAutoWaitsForASlowAnswer(t *testing.T) {
	srv, _ := cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 3 {
			time.Sleep(5 * time.Second)
		}
		io.WriteString(w, r.Proto)
	})
	c := newTestClient(t, "auto", srv)
	note := stderrOf(t, func() {
		if got := protoOf(t, c, http.MethodGet, srv.URL); got != "HTTP/3.0" {
			t.Errorf("a slow answer came over %s, want HTTP/3.0", got)
		}
	})
	if note != "" {
		t.Errorf("a slow answer was reported: %q", note)
	}
}

// A forced HTTP/3 never falls back, so silence does not end it early.
func TestForcedHTTP3KeepsItsIdleTimeout(t *testing.T) {
	for version, limited := range map[string]bool{"auto": true, "3": false} {
		pt, err := newProtoTransport(version, http.DefaultTransport.(*http.Transport).Clone(), "ip", &net.Dialer{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		conf := pt.newH3().QUICConfig
		if got := conf.MaxIdleTimeout != 0 && conf.KeepAlivePeriod != 0; got != limited {
			t.Errorf("%s: idle timeout %s, keep-alive %s", version, conf.MaxIdleTimeout, conf.KeepAlivePeriod)
		}
	}
}

// The ping during which QUIC goes silent waits for seconds before it goes
// over TCP. That is no latency, so it is not counted as one. Where the ping
// is redirected, the last answer does not show the change.
func TestPingThatWaitedForASilentServerIsLeftOut(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(elsewhere.Close)
	for name, tc := range map[string]struct{ answered, redirected bool }{
		"before the answer":              {},
		"after the head of the answer":   {answered: true},
		"before the redirect":            {redirected: true},
		"after the head of the redirect": {answered: true, redirected: true},
	} {
		t.Run(name, func(t *testing.T) {
			var pings atomic.Int32
			var cut *atomic.Bool
			var srv *httptest.Server
			srv, cut = cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.redirected {
					w.Header().Set("Location", elsewhere.URL)
					w.WriteHeader(http.StatusFound)
				}
				if r.ProtoMajor != 3 || pings.Add(1) != 5 {
					return
				}
				if tc.answered {
					http.NewResponseController(w).Flush()
					time.Sleep(200 * time.Millisecond)
				}
				cut.Store(true)
			})
			c := newTestClient(t, "auto", srv)
			old := http.DefaultClient
			http.DefaultClient = c
			defer func() { http.DefaultClient = old }()

			s := defs.Server{Server: srv.URL, NoICMP: true}
			note := stderrOf(t, func() {
				ping, jitter, err := s.PingAndJitter(12)
				if err != nil {
					t.Fatal(err)
				}
				if ping > 200 || jitter > 200 {
					t.Errorf("ping %.0f ms, jitter %.0f ms: the wait for QUIC was counted", ping, jitter)
				}
			})
			if n := strings.Count(note, silentNote); n != 1 {
				t.Errorf("told %d times, want once: %q", n, note)
			}
		})
	}
}

// The QUIC connections to a server are closed when it is done with: with
// keep-alives they would not time out on their own. Those of transfers that
// the end of the test cancelled are among them, and one that http3 dropped
// from its pool when a request on it failed.
func TestQUICConnectionsAreClosedBetweenServers(t *testing.T) {
	var open atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/reset" {
			// ends the stream and leaves the connection open
			panic(http.ErrAbortHandler)
		} else if r.Method == http.MethodPost {
			io.Copy(io.Discard, r.Body)
		} else if r.URL.Path == "/endless" {
			endless(w, r)
		}
	})
	srv := httptest.NewUnstartedServer(handler)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	udp, err := net.ListenPacket("udp", srv.Listener.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	s := &http3.Server{Handler: handler, TLSConfig: http3.ConfigureTLSConfig(srv.TLS.Clone()),
		ConnContext: func(ctx context.Context, conn *quic.Conn) context.Context {
			open.Add(1)
			context.AfterFunc(conn.Context(), func() { open.Add(-1) })
			return ctx
		}}
	go s.Serve(udp)
	t.Cleanup(func() { s.Close(); udp.Close() })

	c := newTestClient(t, "auto", srv)
	pt := c.Transport.(*protoTransport)
	u, _ := url.Parse(srv.URL)
	pt.hosts[u.Host] = "h3"
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	ctx, cancel := context.WithCancel(context.Background())
	resp, err = c.Do(workerRequest(t, 0, http.MethodGet, srv.URL+"/endless", nil).WithContext(defs.WithWorker(ctx, 0)))
	if err != nil {
		t.Fatal(err)
	}
	var done sync.WaitGroup
	done.Go(func() {
		up := workerRequest(t, 1, http.MethodPost, srv.URL, zeros{}).WithContext(defs.WithWorker(ctx, 1))
		if resp, err := c.Do(up); err == nil {
			resp.Body.Close()
		}
	})
	time.Sleep(300 * time.Millisecond)
	if resp, err := c.Do(workerRequest(t, 2, http.MethodPost, srv.URL+"/reset", strings.NewReader("x"))); err == nil {
		resp.Body.Close()
		t.Fatal("the reset request succeeded")
	}
	if n := open.Load(); n != 4 {
		t.Fatalf("%d connections open, want 4", n)
	}
	cancel()
	done.Wait()
	resp.Body.Close()

	pt.closeQUIC()
	deadline := time.Now().Add(2 * time.Second)
	for open.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := open.Load(); n != 0 {
		t.Errorf("%d connections left open", n)
	}
	// and the server can be reached again
	resp, err = c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// zeros is a request body without an end.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// Requests that are answered together with the news of HTTP/3 all move to
// it, and not only the one whose answer is read first.
func TestAutoUpgradesRequestsAnsweredTogether(t *testing.T) {
	const workers = 3
	var arrived sync.WaitGroup
	arrived.Add(workers)
	srv, _ := cuttableServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 3 {
			arrived.Done()
			arrived.Wait()
		}
		io.WriteString(w, r.Proto)
	})
	c := newTestClient(t, "auto", srv)
	var done sync.WaitGroup
	for worker := range workers {
		req := workerRequest(t, worker, http.MethodGet, srv.URL, nil)
		done.Go(func() {
			resp, err := c.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.Proto != "HTTP/3.0" {
				t.Errorf("worker %d stayed on %s", worker, resp.Proto)
			}
		})
	}
	done.Wait()
}

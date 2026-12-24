package defs

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// What the trace says of a request without an answer is what the answer
// would have said.
func TestConnectionTraceAgreesWithTheAnswer(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	insecure := &tls.Config{InsecureSkipVerify: true}

	for _, tc := range []struct {
		protocol     string
		https, http2 bool
	}{
		{"HTTP/1.1", false, false},
		{"HTTP/1.1", true, false},
		{"HTTP/2.0", false, true},
		{"HTTP/2.0", true, true},
		{"HTTP/3.0", true, false},
	} {
		name := tc.protocol
		if tc.https {
			name += " with TLS"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(handler)
			srv.EnableHTTP2 = tc.http2
			protocols := new(http.Protocols)
			protocols.SetHTTP1(!tc.http2)
			protocols.SetHTTP2(tc.http2)
			protocols.SetUnencryptedHTTP2(tc.http2)
			srv.Config.Protocols = protocols
			if tc.https {
				srv.StartTLS()
			} else {
				srv.Start()
			}
			t.Cleanup(srv.Close)
			transport := &http.Transport{TLSClientConfig: insecure, Protocols: protocols}
			t.Cleanup(transport.CloseIdleConnections)
			var rt http.RoundTripper = transport
			if tc.protocol == "HTTP/3.0" {
				udp, err := net.ListenPacket("udp", srv.Listener.Addr().String())
				if err != nil {
					t.Skip(err)
				}
				s := &http3.Server{Handler: handler, TLSConfig: http3.ConfigureTLSConfig(srv.TLS.Clone())}
				go s.Serve(udp)
				h3 := &http3.Transport{TLSClientConfig: insecure, Dial: func(ctx context.Context, addr string, tlsConf *tls.Config, conf *quic.Config) (*quic.Conn, error) {
					conn, err := quic.DialAddrEarly(ctx, addr, tlsConf, conf)
					if err == nil {
						t.Cleanup(NoteQUIC(conn.LocalAddr(), conn.ConnectionState().TLS))
					}
					return conn, err
				}}
				t.Cleanup(func() { h3.Close(); s.Close(); udp.Close() })
				rt = h3
			}

			// the second request finds the connection open
			for range 2 {
				var trace connectionTrace
				ctx := httptrace.WithClientTrace(context.Background(), trace.hooks(tc.https))
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("x"))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := (&http.Client{Transport: rt}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()

				got, want := trace.connection(), connectionOf(resp)
				if want.protocol != tc.protocol || (want.tls != nil) != tc.https {
					t.Fatalf("the answer came over %+v", want)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("trace: %s with %+v, answer: %s with %+v", got.protocol, got.tls, want.protocol, want.tls)
				}
			}
		})
	}
}

func TestRanOver(t *testing.T) {
	first, last := &TLSInfo{"TLS 1.2", "a"}, &TLSInfo{"TLS 1.3", "b"}
	type request struct {
		connection
		since int
	}
	for name, tc := range map[string]struct {
		counted  []request // in the order they ended
		protocol string
		tls      *TLSInfo
	}{
		"nothing":                               {},
		"the last TLS":                          {[]request{{connection{"HTTP/2.0", first}, 1}, {connection{"HTTP/2.0", last}, 2}}, "HTTP/2.0", last},
		"the last TLS, ended first":             {[]request{{connection{"HTTP/2.0", last}, 2}, {connection{"HTTP/2.0", first}, 1}}, "HTTP/2.0", last},
		"two protocols":                         {[]request{{connection{"HTTP/3.0", first}, 1}, {connection{"HTTP/2.0", last}, 2}}, "HTTP/3.0+HTTP/2.0", last},
		"two protocols, the second ended first": {[]request{{connection{"HTTP/2.0", last}, 2}, {connection{"HTTP/3.0", first}, 1}}, "HTTP/3.0+HTTP/2.0", last},
		"two protocols, both used again":        {[]request{{connection{"HTTP/3.0", first}, 3}, {connection{"HTTP/2.0", last}, 4}, {connection{"HTTP/2.0", first}, 2}, {connection{"HTTP/3.0", first}, 1}}, "HTTP/3.0+HTTP/2.0", last},
		"plain at the end":                      {[]request{{connection{"HTTP/2.0", first}, 1}, {connection{"HTTP/1.1", nil}, 2}}, "HTTP/2.0+HTTP/1.1", nil},
		"plain at first":                        {[]request{{connection{"HTTP/1.1", nil}, 1}, {connection{"HTTP/1.1", last}, 2}}, "HTTP/1.1", nil},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			// one phase for each request
			var s Server
			for _, r := range tc.counted {
				var phase ranOver
				phase.add(r.connection, start.Add(time.Duration(r.since)*time.Second))
				s.counted.merge(phase)
			}
			protocol, info, ok := s.RanOver()
			if protocol != tc.protocol || info != tc.tls || ok != (len(tc.counted) > 0) {
				t.Errorf("got %q, %+v, %t", protocol, info, ok)
			}
		})
	}
}

// byWorker sends the requests of each worker over a transport of its own.
type byWorker []http.RoundTripper

func (transports byWorker) RoundTrip(req *http.Request) (*http.Response, error) {
	worker, _ := Worker(req.Context())
	return transports[worker].RoundTrip(req)
}

// The worker that has data first is cut off by the end of the test, long
// after the requests of the other one have ended. Its protocol is still the
// first one, as with a worker that stays on HTTP/3 when another falls back.
func TestProtocolsAreNamedInOrderOfFirstUse(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 1 {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, "data")
			return
		}
		if r.Method == http.MethodGet {
			io.WriteString(w, "data")
			http.NewResponseController(w).Flush()
		}
		<-r.Context().Done()
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	http1 := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(http1.CloseIdleConnections)
	old := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: byWorker{srv.Client().Transport, http1}}
	t.Cleanup(func() { http.DefaultClient = old })

	for name, measure := range map[string]func(*Server) error{
		"download": func(s *Server) error {
			_, _, err := s.Download(true, false, false, 2, 1, time.Second)
			return err
		},
		"upload": func(s *Server) error {
			_, _, err := s.Upload(false, true, false, false, 2, 1, time.Second)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := Server{Server: srv.URL, DownloadURL: "/", UploadURL: "/"}
			if err := measure(&s); err != nil {
				t.Fatal(err)
			}
			if protocol, _, _ := s.RanOver(); protocol != "HTTP/2.0+HTTP/1.1" {
				t.Errorf("protocol %q, want HTTP/2.0+HTTP/1.1", protocol)
			}
		})
	}
}

// Uploads that are cut off are reported with the HTTP/1 version the answered
// one came with, whether they ended before it or after it.
func TestUnansweredUploadsHaveTheVersionOfTheAnsweredOne(t *testing.T) {
	for _, tc := range []struct{ probe, upload string }{
		{"HTTP/1.0", "HTTP/1.1"},
		{"HTTP/1.1", "HTTP/1.0"},
	} {
		t.Run(tc.probe+" then "+tc.upload, func(t *testing.T) {
			// the first upload after one that was cut off is answered
			var cutBefore, answered, cutAfter atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if cutBefore.Load() && answered.CompareAndSwap(false, true) {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						return
					}
					defer conn.Close()
					fmt.Fprintf(conn, "%s 200 OK\r\nContent-Length: 0\r\n\r\n", tc.upload)
					return
				}
				ended := &cutBefore
				if answered.Load() {
					ended = &cutAfter
				}
				<-r.Context().Done()
				ended.Store(true)
			}))
			old := http.DefaultClient
			http.DefaultClient = &http.Client{Transport: srv.Client().Transport, Timeout: 300 * time.Millisecond}
			t.Cleanup(func() { http.DefaultClient = old })

			s := Server{Server: srv.URL, UploadURL: "/", Protocol: tc.probe}
			_, _, err := s.Upload(false, true, false, false, 2, 1, time.Second)
			srv.Close() // waits for the handlers
			if err != nil {
				t.Fatal(err)
			}
			if !cutAfter.Load() {
				t.Fatal("no upload was cut off after the answered one")
			}
			if protocol, _, _ := s.RanOver(); protocol != tc.upload {
				t.Errorf("protocol %q, want %q", protocol, tc.upload)
			}
		})
	}
}

// With no answer at all, not even to the question where the upload URL is, the
// version the probe was answered with stands.
func TestUploadsWithoutAnyAnswerHaveTheVersionOfTheProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	oldTimeout, oldClient := uploadProbeTimeout, http.DefaultClient
	uploadProbeTimeout, http.DefaultClient = 100*time.Millisecond, srv.Client()
	t.Cleanup(func() { uploadProbeTimeout, http.DefaultClient = oldTimeout, oldClient })

	for _, redirected := range []bool{false, true} {
		s := Server{Server: srv.URL, UploadURL: "/", Protocol: "HTTP/1.0", probeRedirected: redirected}
		if _, _, err := s.Upload(true, true, false, false, 1, 0, 300*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if protocol, _, _ := s.RanOver(); protocol != "HTTP/1.0" {
			t.Errorf("probe redirected: %t, protocol %q, want HTTP/1.0", redirected, protocol)
		}
	}
}

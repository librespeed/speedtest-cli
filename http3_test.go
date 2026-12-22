package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

// A server's QUIC connections are closed before the next one is tested, and
// those to the last one at the end of the run.
func TestQUICConnectionsDoNotOutliveTheirServer(t *testing.T) {
	var opened, open, openedLast, openLast atomic.Int32
	leftOpen := make(chan int32, 1)

	backend := func(download http.HandlerFunc, opened, open *atomic.Int32) string {
		connContext := func(ctx context.Context, conn *quic.Conn) context.Context {
			opened.Add(1)
			open.Add(1)
			context.AfterFunc(conn.Context(), func() { open.Add(-1) })
			return ctx
		}
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/empty.php":
			case "/getIP.php":
				io.WriteString(w, `{"processedString":"127.0.0.1 - localhost","rawIspInfo":""}`)
			case "/garbage.php":
				download(w, r)
			}
		})
		// only for its certificate, and to keep the port
		tcp := httptest.NewTLSServer(handler)
		t.Cleanup(tcp.Close)
		udp, err := net.ListenPacket("udp", tcp.Listener.Addr().String())
		if err != nil {
			t.Skip(err)
		}
		quicServer := &http3.Server{Handler: handler, TLSConfig: http3.ConfigureTLSConfig(tcp.TLS.Clone()), ConnContext: connContext}
		go quicServer.Serve(udp)
		t.Cleanup(func() { quicServer.Close(); udp.Close() })
		return tcp.URL
	}

	first := backend(func(w http.ResponseWriter, r *http.Request) {
		// still running when the end of the test cancels it
		chunk := make([]byte, 16<<10)
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}, &opened, &open)
	second := backend(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data")
		// the end of the run closes connections too, so look before that
		select {
		case leftOpen <- open.Load():
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}, &openedLast, &openLast)

	list := writeServerList(t,
		listedServer{1, "First", first, "empty.php"},
		listedServer{2, "Second", second, "empty.php"},
	)
	r := runCLI(t, "--local-json", list, "--server", "1", "--server", "2", "--http-version", "3",
		"--skip-cert-verify", "--duration", "1", "--no-icmp", "--no-upload")
	if r.code != 0 {
		t.Fatalf("exit status %d, stderr:\n%s", r.code, r.stderr)
	}
	// one for the probes and one for each of the three workers
	if n := opened.Load(); n != 4 {
		t.Errorf("the first server got %d connections, want 4", n)
	}
	// the run is over, so the second download has been there by now or never
	select {
	case n := <-leftOpen:
		if n != 0 {
			t.Errorf("%d connections to the first server were open during the second test", n)
		}
	default:
		t.Error("the second server got no download request")
	}
	// without a close the server would keep them until its own idle timeout
	deadline := time.Now().Add(2 * time.Second)
	for openLast.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := openLast.Load(); openedLast.Load() == 0 || n != 0 {
		t.Errorf("%d of %d connections to the last server were left open", n, openedLast.Load())
	}
}

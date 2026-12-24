package defs

import (
	"crypto/tls"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"time"
)

// connection is what one request ran over. tls is nil without TLS.
type connection struct {
	protocol string
	tls      *TLSInfo
}

func tlsInfo(state tls.ConnectionState) *TLSInfo {
	return &TLSInfo{
		Version: tls.VersionName(state.Version),
		Cipher:  tls.CipherSuiteName(state.CipherSuite),
	}
}

// connectionOf returns what an answer came over. An http URL can have TLS on
// the way to an HTTPS proxy, which sends the data on without it.
func connectionOf(resp *http.Response) connection {
	if resp.TLS == nil || resp.Request.URL.Scheme != "https" {
		return connection{protocol: resp.Proto}
	}
	return connection{resp.Proto, tlsInfo(*resp.TLS)}
}

// quicTLS holds what the open QUIC connections negotiated, by local address.
// http3 tells the trace of a request no more than the addresses.
var quicTLS sync.Map

// NoteQUIC keeps what a new QUIC connection negotiated for the report. local
// is its address, which no other open one has. The caller has to call forget
// before the socket is closed.
func NoteQUIC(local net.Addr, state tls.ConnectionState) (forget func()) {
	key := local.String()
	quicTLS.Store(key, tlsInfo(state))
	return func() { quicTLS.Delete(key) }
}

// connectionTrace learns what a request runs over without its answer, which
// an upload that is cut off never gets.
type connectionTrace struct {
	mu   sync.Mutex
	conn connection
}

// hooks returns the trace of a request to an https URL, or to an http one.
func (t *connectionTrace) hooks(https bool) *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			t.mu.Lock()
			defer t.mu.Unlock()
			if _, isUDP := info.Conn.RemoteAddr().(*net.UDPAddr); isUDP {
				noted, _ := quicTLS.Load(info.Conn.LocalAddr().String())
				negotiated, _ := noted.(*TLSInfo)
				t.conn = connection{"HTTP/3.0", negotiated}
				return
			}
			// or HTTP/1.0, which only an answer tells
			t.conn = connection{protocol: "HTTP/1.1"}
			if conn, ok := info.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok && https {
				t.conn.tls = tlsInfo(conn.ConnectionState())
			}
		},
		WroteHeaderField: func(key string, _ []string) {
			// HTTP/2 without TLS shows only in its pseudo-headers
			if strings.HasPrefix(key, ":") {
				t.mu.Lock()
				defer t.mu.Unlock()
				if t.conn.protocol == "HTTP/1.1" {
					t.conn.protocol = "HTTP/2.0"
				}
			}
		},
	}
}

func (t *connectionTrace) connection() connection {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.conn
}

// ranOver sums up the connections of the requests whose data counts. Requests
// end in any order, so what decides is when the first data of each went. It is
// not safe for concurrent use.
type ranOver struct {
	protocols map[string]time.Time // when each came into use
	plain     bool                 // whether any was without TLS
	tls       *TLSInfo             // of the last one
	tlsSince  time.Time            // when that one came into use
}

// add takes in what a request ran over whose first data went at since.
func (r *ranOver) add(c connection, since time.Time) {
	r.merge(ranOver{
		protocols: map[string]time.Time{c.protocol: since},
		plain:     c.tls == nil,
		tls:       c.tls,
		tlsSince:  since,
	})
}

func (r *ranOver) merge(other ranOver) {
	if r.protocols == nil {
		r.protocols = map[string]time.Time{}
	}
	for protocol, since := range other.protocols {
		if first, used := r.protocols[protocol]; !used || since.Before(first) {
			r.protocols[protocol] = since
		}
	}
	r.plain = r.plain || other.plain
	if !other.tlsSince.Before(r.tlsSince) {
		r.tls, r.tlsSince = other.tls, other.tlsSince
	}
}

// firstWrite passes data on to w and notes when the first of it came.
type firstWrite struct {
	w  io.Writer
	at time.Time
}

func (f *firstWrite) Write(p []byte) (int, error) {
	if f.at.IsZero() {
		f.at = time.Now()
	}
	return f.w.Write(p)
}

// RanOver returns what the data that Download and Upload counted since the
// last CheckUp ran over: the protocols in the order they came into use, joined
// with "+", and the TLS of the last one, which is nil if any of the data went
// without it. ok is false if nothing was measured.
func (s *Server) RanOver() (protocol string, info *TLSInfo, ok bool) {
	r := s.counted
	if len(r.protocols) == 0 {
		return "", nil, false
	}
	if !r.plain {
		info = r.tls
	}
	protocols := slices.SortedFunc(maps.Keys(r.protocols), func(a, b string) int {
		return r.protocols[a].Compare(r.protocols[b])
	})
	return strings.Join(protocols, "+"), info, true
}

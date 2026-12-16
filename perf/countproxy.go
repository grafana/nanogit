package performance

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// WireStats is the traffic a CountingProxy saw on its client-facing side.
type WireStats struct {
	Requests     int64 `json:"requests"`
	Unauthorized int64 `json:"unauthorized"` // 401 responses, e.g. git's unauthenticated first attempt
	Connections  int64 `json:"connections"`
	BytesUp      int64 `json:"bytes_up"`   // client to server, headers included
	BytesDown    int64 `json:"bytes_down"` // server to client, headers included
}

// Sub returns the traffic seen since an earlier snapshot.
func (s WireStats) Sub(earlier WireStats) WireStats {
	return WireStats{
		Requests:     s.Requests - earlier.Requests,
		Unauthorized: s.Unauthorized - earlier.Unauthorized,
		Connections:  s.Connections - earlier.Connections,
		BytesUp:      s.BytesUp - earlier.BytesUp,
		BytesDown:    s.BytesDown - earlier.BytesDown,
	}
}

// CountingProxy is an HTTP reverse proxy that counts requests, connections and
// bytes, so every client under test is measured the same way. Each client
// connection gets its own upstream connection, so a client that reconnects
// pays the upstream handshake again.
type CountingProxy struct {
	listener net.Listener
	server   *http.Server

	requests, unauthorized, connections, bytesUp, bytesDown atomic.Int64

	up, down *throttle
}

// NewCountingProxy starts a proxy to upstream on a free local port.
// bytesPerSecond limits each direction separately; 0 means unlimited.
func NewCountingProxy(upstream *url.URL, bytesPerSecond int64) (*CountingProxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	p := &CountingProxy{listener: listener}
	if bytesPerSecond > 0 {
		p.up = &throttle{bytesPerSecond: bytesPerSecond}
		p.down = &throttle{bytesPerSecond: bytesPerSecond}
	}

	p.server = &http.Server{
		Handler: &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				p.requests.Add(1)
				r.SetURL(upstream)
			},
			Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				return r.Context().Value(transportKey{}).(*http.Transport).RoundTrip(r)
			}),
			ModifyResponse: func(resp *http.Response) error {
				if resp.StatusCode == http.StatusUnauthorized {
					p.unauthorized.Add(1)
				}
				return nil
			},
			FlushInterval: -1,
		},
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, transportKey{}, c.(*countedConn).transport)
		},
	}

	go func() { _ = p.server.Serve(countedListener{Listener: listener, proxy: p}) }()
	return p, nil
}

// Addr returns the host:port clients should connect to.
func (p *CountingProxy) Addr() string {
	return p.listener.Addr().String()
}

// Snapshot returns the totals so far.
func (p *CountingProxy) Snapshot() WireStats {
	return WireStats{
		Requests:     p.requests.Load(),
		Unauthorized: p.unauthorized.Load(),
		Connections:  p.connections.Load(),
		BytesUp:      p.bytesUp.Load(),
		BytesDown:    p.bytesDown.Load(),
	}
}

// Close stops the proxy and drops its connections.
func (p *CountingProxy) Close() error {
	if err := p.server.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("close proxy: %w", err)
	}
	return nil
}

type transportKey struct{}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type countedListener struct {
	net.Listener
	proxy *CountingProxy
}

func (l countedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.proxy.connections.Add(1)
	return &countedConn{
		Conn:  c,
		proxy: l.proxy,
		// Compression stays off so bodies pass through exactly as the client and server sent them.
		transport: &http.Transport{MaxConnsPerHost: 1, DisableCompression: true},
	}, nil
}

type countedConn struct {
	net.Conn
	proxy     *CountingProxy
	transport *http.Transport
}

func (c *countedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.proxy.bytesUp.Add(int64(n))
	c.proxy.up.wait(n)
	return n, err
}

func (c *countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.proxy.bytesDown.Add(int64(n))
	c.proxy.down.wait(n)
	return n, err
}

func (c *countedConn) Close() error {
	c.transport.CloseIdleConnections()
	return c.Conn.Close()
}

// throttle paces one direction of traffic across all connections, like a shared link.
type throttle struct {
	bytesPerSecond int64

	mu   sync.Mutex
	next time.Time
}

func (t *throttle) wait(n int) {
	if t == nil || n <= 0 {
		return
	}
	t.mu.Lock()
	if now := time.Now(); t.next.Before(now) {
		t.next = now
	}
	t.next = t.next.Add(time.Duration(n) * time.Second / time.Duration(t.bytesPerSecond))
	until := t.next
	t.mu.Unlock()
	time.Sleep(time.Until(until))
}

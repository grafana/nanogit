package performance

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newProxiedUpstream(t *testing.T, bytesPerSecond int64) *CountingProxy {
	t.Helper()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/private" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(strings.Repeat("d", 1000) + string(body)))
	}))
	t.Cleanup(upstream.Close)

	upstreamURL, err := url.Parse(upstream.URL)
	require.NoError(t, err)
	proxy, err := NewCountingProxy(upstreamURL, bytesPerSecond)
	require.NoError(t, err)
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy
}

func do(t *testing.T, client *http.Client, method, target, body string) string {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(got)
}

func TestCountingProxy(t *testing.T) {
	tests := []struct {
		name            string
		keepAlive       bool
		wantConnections int64
	}{
		{name: "requests on one connection share it", keepAlive: true, wantConnections: 1},
		{name: "a client that reconnects is counted per connection", keepAlive: false, wantConnections: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proxy := newProxiedUpstream(t, 0)
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: !tt.keepAlive}}
			base := "http://" + proxy.Addr()

			before := proxy.Snapshot()
			upload := strings.Repeat("u", 5000)
			assert.Equal(t, strings.Repeat("d", 1000)+upload, do(t, client, http.MethodPost, base+"/repo", upload))
			do(t, client, http.MethodGet, base+"/repo", "")
			do(t, client, http.MethodGet, base+"/private", "")
			got := proxy.Snapshot().Sub(before)

			assert.Equal(t, int64(3), got.Requests)
			assert.Equal(t, int64(1), got.Unauthorized)
			assert.Equal(t, tt.wantConnections, got.Connections)
			// Bodies plus headers: at least the payload, and not wildly more.
			assert.GreaterOrEqual(t, got.BytesUp, int64(5000))
			assert.Less(t, got.BytesUp, int64(6500))
			assert.GreaterOrEqual(t, got.BytesDown, int64(7000))
			assert.Less(t, got.BytesDown, int64(8500))
		})
	}
}

func TestCountingProxyThrottle(t *testing.T) {
	const bytesPerSecond = 100_000
	proxy := newProxiedUpstream(t, bytesPerSecond)

	start := time.Now()
	do(t, http.DefaultClient, http.MethodPost, "http://"+proxy.Addr()+"/repo", strings.Repeat("u", 20_000))
	elapsed := time.Since(start)

	// 20 kB up and 21 kB down at 100 kB/s is about 0.2 s each way.
	assert.GreaterOrEqual(t, elapsed, 350*time.Millisecond)
}

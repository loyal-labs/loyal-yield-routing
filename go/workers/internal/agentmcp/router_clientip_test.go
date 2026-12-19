package agentmcp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPTrustsProxyHeadersOnlyFromLoopback(t *testing.T) {
	tests := []struct {
		name       string
		remoteAddr string
		cfIP       string
		xff        string
		want       string
	}{
		{
			name:       "ignores spoofed CF-Connecting-IP from public IPv4 peer",
			remoteAddr: "198.51.100.42:54321",
			cfIP:       "203.0.113.9",
			want:       "198.51.100.42",
		},
		{
			name:       "ignores spoofed X-Forwarded-For from public IPv4 peer",
			remoteAddr: "198.51.100.42:54321",
			xff:        "203.0.113.9, 10.0.0.1",
			want:       "198.51.100.42",
		},
		{
			name:       "ignores spoofed CF-Connecting-IP from non-loopback private peer",
			remoteAddr: "10.0.0.15:44321",
			cfIP:       "203.0.113.9",
			want:       "10.0.0.15",
		},
		{
			name:       "ignores spoofed headers from non-loopback IPv6 peer",
			remoteAddr: "[2001:db8::5]:44321",
			cfIP:       "203.0.113.9",
			xff:        "203.0.113.10",
			want:       "2001:db8::5",
		},
		{
			name:       "trusts CF-Connecting-IP from IPv4 loopback",
			remoteAddr: "127.0.0.1:54321",
			cfIP:       "203.0.113.9",
			xff:        "198.51.100.1",
			want:       "203.0.113.9",
		},
		{
			name:       "trusts X-Forwarded-For first hop from IPv4 loopback",
			remoteAddr: "127.0.0.1:54321",
			xff:        "203.0.113.9, 127.0.0.1",
			want:       "203.0.113.9",
		},
		{
			name:       "trusts CF-Connecting-IP from IPv6 loopback",
			remoteAddr: "[::1]:54321",
			cfIP:       "2001:db8::99",
			want:       "2001:db8::99",
		},
		{
			name:       "trusts X-Forwarded-For from IPv6 loopback",
			remoteAddr: "[::1]:54321",
			xff:        "203.0.113.77, ::1",
			want:       "203.0.113.77",
		},
		{
			name:       "falls back to loopback peer when no proxy headers",
			remoteAddr: "127.0.0.1:54321",
			want:       "127.0.0.1",
		},
		{
			name:       "ignores spoofed leftmost X-Forwarded-For hop and takes rightmost non-loopback",
			remoteAddr: "127.0.0.1:54321",
			xff:        "198.51.100.1, 203.0.113.9, 127.0.0.1",
			want:       "203.0.113.9",
		},
		{
			name:       "ignores spoofed leftmost X-Forwarded-For hop without trailing loopback",
			remoteAddr: "127.0.0.1:54321",
			xff:        "198.51.100.1, 203.0.113.9",
			want:       "203.0.113.9",
		},
		{
			name:       "handles leading comma in X-Forwarded-For without empty bucket",
			remoteAddr: "127.0.0.1:54321",
			xff:        ", 203.0.113.9",
			want:       "203.0.113.9",
		},
		{
			name:       "ignores malformed CF-Connecting-IP and falls back to rightmost valid non-loopback XFF",
			remoteAddr: "127.0.0.1:54321",
			cfIP:       "not-an-ip",
			xff:        "198.51.100.1, 203.0.113.9",
			want:       "203.0.113.9",
		},
		{
			name:       "falls back to peer host when proxy headers are malformed or all loopback",
			remoteAddr: "127.0.0.1:54321",
			cfIP:       "not-an-ip",
			xff:        "bogus, 127.0.0.1, ::1",
			want:       "127.0.0.1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/pair/start", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.cfIP != "" {
				req.Header.Set("CF-Connecting-IP", tc.cfIP)
			}
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(req); got != tc.want {
				t.Fatalf("clientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}

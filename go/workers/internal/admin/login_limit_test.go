package admin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestLoginLimit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	handler := New(Config{
		Dist: fstest.MapFS{"index.html": {Data: []byte("<html></html>")}},
		Auth: Auth{User: "admin", Password: "right", Now: func() time.Time { return now }},
		Deps: &Deps{},
	})
	login := func(peer, client, password string) int {
		body := url.Values{"login": {"admin"}, "password": {password}}.Encode()
		r := httptest.NewRequest(http.MethodPost, "https://admin.example/auth/login", strings.NewReader(body))
		r.RemoteAddr = peer
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://admin.example")
		r.Header.Set("CF-Connecting-IP", client)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if signedIn := len(w.Result().Cookies()) > 0; signedIn != (password == "right" && w.Code == http.StatusSeeOther) {
			t.Fatalf("status %d, session cookie %v", w.Code, signedIn)
		}
		return w.Code
	}
	want := func(name string, got, status int) {
		t.Helper()
		if got != status {
			t.Fatalf("%s: got %d, want %d", name, got, status)
		}
	}
	const tunnel, direct = "127.0.0.1:5000", "198.51.100.7:5000"

	for range loginBurst {
		want("wrong password", login(tunnel, "203.0.113.1", "wrong"), http.StatusSeeOther)
	}
	want("sixth attempt, even with the right password", login(tunnel, "203.0.113.1", "right"), http.StatusTooManyRequests)
	want("another visitor through the same tunnel", login(tunnel, "203.0.113.2", "right"), http.StatusSeeOther)

	now = now.Add(loginRefill)
	want("one attempt back after the wait", login(tunnel, "203.0.113.1", "right"), http.StatusSeeOther)
	for range loginBurst {
		want("count cleared by the correct login", login(tunnel, "203.0.113.1", "wrong"), http.StatusSeeOther)
	}

	for i := range loginBurst {
		want("IPv6 guess", login(tunnel, "2001:db8:1:1::"+string(rune('1'+i)), "wrong"), http.StatusSeeOther)
	}
	want("same IPv6 /64", login(tunnel, "2001:db8:1:1::ff", "wrong"), http.StatusTooManyRequests)

	for range loginBurst {
		want("direct peer", login(direct, "203.0.113.50", "wrong"), http.StatusSeeOther)
	}
	want("direct peer with a new fake header", login(direct, "203.0.113.51", "wrong"), http.StatusTooManyRequests)
}

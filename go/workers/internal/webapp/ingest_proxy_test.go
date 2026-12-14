package webapp

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestIngestProxyRoutesPostHogAPIAndAssetsAndSanitizesCredentials(t *testing.T) {
	type captured struct {
		host            string
		path            string
		rawQuery        string
		authorization   string
		cookie          string
		contentEncoding string
		body            []byte
	}

	var apiCalls []captured
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read api body: %v", err)
		}
		apiCalls = append(apiCalls, captured{
			host:            r.Host,
			path:            r.URL.Path,
			rawQuery:        r.URL.RawQuery,
			authorization:   r.Header.Get("Authorization"),
			cookie:          r.Header.Get("Cookie"),
			contentEncoding: r.Header.Get("Content-Encoding"),
			body:            body,
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":1}`))
	}))
	defer apiServer.Close()

	var assetCalls []captured
	assetServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assetCalls = append(assetCalls, captured{
			host:          r.Host,
			path:          r.URL.Path,
			rawQuery:      r.URL.RawQuery,
			authorization: r.Header.Get("Authorization"),
			cookie:        r.Header.Get("Cookie"),
		})
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Type", "application/javascript")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("console.log('ok');"))
	}))
	defer assetServer.Close()

	apiURL, err := url.Parse(apiServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	assetURL, err := url.Parse(assetServer.URL)
	if err != nil {
		t.Fatal(err)
	}

	handler := newIngestProxy(apiURL, assetURL)

	// 1. Gzipped POST to /ingest/s/ preserves trailing slash, query, Content-Encoding,
	//    strips cookies and non-PostHog Authorization headers.
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write([]byte(`{"event":"$snapshot"}`))
	_ = gz.Close()

	req := httptest.NewRequest(http.MethodPost, "https://app.askloyal.com/ingest/s/?v=2&ip=1", bytes.NewReader(gzBuf.Bytes()))
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "loyal_session=secret")
	req.Header.Set("Authorization", "Bearer eyJhbGciOiJIUzI1NiJ9.secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /ingest/s/ status = %d, want 200", rec.Code)
	}
	if len(apiCalls) != 1 {
		t.Fatalf("apiCalls = %d, want 1", len(apiCalls))
	}
	got := apiCalls[0]
	if got.path != "/s/" || got.rawQuery != "v=2&ip=1" {
		t.Fatalf("api path/query = %q?%q, want /s/?v=2&ip=1", got.path, got.rawQuery)
	}
	if got.host != apiURL.Host {
		t.Fatalf("api Host = %q, want %q", got.host, apiURL.Host)
	}
	if got.contentEncoding != "gzip" || !bytes.Equal(got.body, gzBuf.Bytes()) {
		t.Fatalf("gzip body not preserved: encoding=%q len=%d", got.contentEncoding, len(got.body))
	}
	if got.cookie != "" || got.authorization != "" {
		t.Fatalf("sensitive headers leaked: cookie=%q auth=%q", got.cookie, got.authorization)
	}

	// 2. PostHog Bearer phc_ key IS forwarded on capture/flags requests.
	req = httptest.NewRequest(http.MethodPost, "https://app.askloyal.com/ingest/flags/?v=2", bytes.NewBufferString(`{}`))
	req.Header.Set("Authorization", "Bearer phc_test_key")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(apiCalls) != 2 || apiCalls[1].authorization != "Bearer phc_test_key" {
		t.Fatalf("PostHog Bearer phc_ header not forwarded: code=%d calls=%+v", rec.Code, apiCalls)
	}

	// 3. /ingest/static/* and /ingest/array/* route to assetOrigin and keep Cache-Control.
	for _, assetPath := range []string{"/ingest/static/recorder.js", "/ingest/array/phc_test/config.js"} {
		req = httptest.NewRequest(http.MethodGet, "https://app.askloyal.com"+assetPath, nil)
		req.Header.Set("Cookie", "loyal_session=secret")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", assetPath, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "public, max-age=3600" {
			t.Fatalf("GET %s Cache-Control = %q", assetPath, rec.Header().Get("Cache-Control"))
		}
	}
	if len(assetCalls) != 2 {
		t.Fatalf("assetCalls = %d, want 2", len(assetCalls))
	}
	if assetCalls[0].path != "/static/recorder.js" || assetCalls[0].host != assetURL.Host || assetCalls[0].cookie != "" {
		t.Fatalf("unexpected static asset call: %+v", assetCalls[0])
	}
	if assetCalls[1].path != "/array/phc_test/config.js" || assetCalls[1].host != assetURL.Host {
		t.Fatalf("unexpected array asset call: %+v", assetCalls[1])
	}
}

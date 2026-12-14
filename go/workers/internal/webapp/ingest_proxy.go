package webapp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

const (
	ingestPrefix        = "/ingest/"
	ingestMaxBody       = 4_500_000
	ingestHeaderTimeout = 30 * time.Second
)

var (
	posthogAPIOrigin   = &url.URL{Scheme: "https", Host: "us.i.posthog.com"}
	posthogAssetOrigin = &url.URL{Scheme: "https", Host: "us-assets.i.posthog.com"}
)

var ingestRequestHeaders = []string{
	"Accept",
	"Accept-Language",
	"Content-Encoding",
	"Content-Type",
	"Forwarded",
	"Origin",
	"Referer",
	"User-Agent",
	"X-Forwarded-For",
	"X-Real-IP",
	"X-Vercel-Forwarded-For",
}

var ingestResponseHeaders = []string{
	"Cache-Control",
	"Content-Encoding",
	"Content-Length",
	"Content-Type",
	"Date",
	"Etag",
	"Vary",
}

func isPostHogAssetPath(upstreamPath string) bool {
	return strings.HasPrefix(upstreamPath, "/static/") || strings.HasPrefix(upstreamPath, "/array/")
}

func isPostHogAuthorization(value string) bool {
	return strings.HasPrefix(value, "Bearer phc_") ||
		strings.HasPrefix(value, "Bearer phs_") ||
		strings.HasPrefix(value, "Bearer phx_")
}

// newIngestProxy mirrors web/apps/web/src/app/ingest/[...path]/route.ts for
// PostHog: /static/* and /array/* route to the asset host while ingestion,
// flags, and session replay route to the API host. Trailing slashes are
// preserved because PostHog capture endpoints (/e/, /s/, /flags/) use them.
func newIngestProxy(apiOrigin, assetOrigin *url.URL) http.Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = ingestHeaderTimeout
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			out := pr.Out
			upstreamPath := "/" + strings.TrimPrefix(pr.In.URL.Path, ingestPrefix)
			target := apiOrigin
			if isPostHogAssetPath(upstreamPath) && assetOrigin != nil {
				target = assetOrigin
			}
			out.URL.Scheme = target.Scheme
			out.URL.Host = target.Host
			out.URL.Path = upstreamPath
			out.URL.RawPath = ""
			out.Host = target.Host
			out.Header = make(http.Header, len(ingestRequestHeaders)+1)
			for _, name := range ingestRequestHeaders {
				if value := strings.Join(pr.In.Header.Values(name), ", "); value != "" {
					out.Header.Set(name, value)
				}
			}
			// Never forward CF-Connecting-IP upstream: us-assets.i.posthog.com is
			// fronted by Cloudflare and rejects forwarded CF-Connecting-IP headers
			// with HTTP 403 (Error 1000). Preserve client IP via standard headers.
			if cfIP := strings.TrimSpace(pr.In.Header.Get("CF-Connecting-IP")); cfIP != "" {
				if out.Header.Get("X-Forwarded-For") == "" {
					out.Header.Set("X-Forwarded-For", cfIP)
				}
				if out.Header.Get("X-Real-IP") == "" {
					out.Header.Set("X-Real-IP", cfIP)
				}
			}
			if auth := strings.TrimSpace(pr.In.Header.Get("Authorization")); isPostHogAuthorization(auth) {
				out.Header.Set("Authorization", auth)
			}
			if out.Header.Get("Accept") == "" {
				out.Header.Set("Accept", "*/*")
			}
			if out.Header.Get("Accept-Language") == "" {
				out.Header.Set("Accept-Language", "*")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			kept := make(http.Header, len(ingestResponseHeaders))
			for _, name := range ingestResponseHeaders {
				if value := resp.Header.Values(name); len(value) > 0 {
					kept[name] = value
				}
			}
			resp.Header = kept
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, context.Canceled) {
				slog.Error("loyal-web ingest proxy", "error", err, "method", r.Method, "path", r.URL.Path)
			}
			http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions:
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodOptions {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, ingestMaxBody))
			if err != nil {
				http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		proxy.ServeHTTP(w, r)
	})
}

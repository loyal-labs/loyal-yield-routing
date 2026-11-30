package earnstats

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func voltrServer(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestLoadValuationSumsEveryVault(t *testing.T) {
	r := &Refresher{HTTP: http.DefaultClient, ValuationURLs: []string{
		voltrServer(t, http.StatusOK, `{"success":true,"data":{"sharePrice":377198.49,"totalValue":30992417005}}`),
		voltrServer(t, http.StatusOK, `{"success":true,"data":{"sharePrice":1.0097,"totalValue":115604175091}}`),
	}}
	got, err := r.loadValuation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(30992417005 + 115604175091); got != want {
		t.Fatalf("valuation = %d, want %d", got, want)
	}
}

func TestLoadValuationFailsWhenAnyVaultFails(t *testing.T) {
	ok := voltrServer(t, http.StatusOK, `{"success":true,"data":{"totalValue":30992417005}}`)
	for name, bad := range map[string]string{
		"http error":    voltrServer(t, http.StatusNotFound, `{"success":false}`),
		"not success":   voltrServer(t, http.StatusOK, `{"success":false,"data":{"totalValue":1}}`),
		"missing value": voltrServer(t, http.StatusOK, `{"success":true,"data":{}}`),
		"fractional":    voltrServer(t, http.StatusOK, `{"success":true,"data":{"totalValue":1.5}}`),
	} {
		t.Run(name, func(t *testing.T) {
			r := &Refresher{HTTP: http.DefaultClient, ValuationURLs: []string{ok, bad}}
			if _, err := r.loadValuation(context.Background()); err == nil {
				t.Fatal("expected an error, so the AUM never drops a vault silently")
			}
		})
	}
}

package router

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Only the project stream may claim to stream; anywhere else the streaming signals are dropped,
// so the timeout and the per-IP limit (which exempt streaming requests) still apply.
func TestStreamOnlyOnStreamRoutes(t *testing.T) {
	var accept, upgrade string
	h := streamOnlyOnStreamRoutes(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		accept, upgrade = r.Header.Get("Accept"), r.Header.Get("Upgrade")
	}))
	cases := []struct {
		path, accept, upgrade, wantAccept, wantUpgrade string
	}{
		{"/api/v1/acme/tenders/t1/bid/preview.pdf", "text/event-stream", "websocket", "application/json", ""},
		{"/api/v1/qa/access/abc", "application/x-ndjson", "", "application/json", ""},
		{"/api/v1/acme/projects/p1/stream", "text/event-stream", "", "text/event-stream", ""},
		{"/api/v1/acme/projects", "application/json", "", "application/json", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, c.path, nil)
		r.Header.Set("Accept", c.accept)
		if c.upgrade != "" {
			r.Header.Set("Upgrade", c.upgrade)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if accept != c.wantAccept || upgrade != c.wantUpgrade {
			t.Errorf("%s: accept %q upgrade %q, want %q %q", c.path, accept, upgrade, c.wantAccept, c.wantUpgrade)
		}
	}
}

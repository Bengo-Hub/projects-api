package vera

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The task call matches marketflow-ai's agent/run contract: a plain completion (no_tools, one
// iteration), never billable there, with the service key and tenant headers.
func TestRunTaskContract(t *testing.T) {
	tenant := uuid.New()
	var got map[string]any
	var headers http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/agent/run" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		headers = r.Header.Clone()
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","answer":" draft ","total_tokens":321,"review_notes":["a figure"],"tainted":true}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "svc-key", 5*time.Second, zap.NewNop())
	res, err := c.RunTask(context.Background(), TaskInput{RunID: "run-1", TenantID: tenant, Instructions: "do it",
		Data: map[string]any{"project": map[string]any{"name": "Site"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "draft" || res.TotalTokens != 321 || !res.Tainted || len(res.ReviewNotes) != 1 {
		t.Errorf("result = %+v", res)
	}
	if headers.Get("X-API-Key") != "svc-key" || headers.Get("X-Tenant-ID") != tenant.String() {
		t.Errorf("headers = %v", headers)
	}
	if got["no_tools"] != true || got["billable"] != false || got["max_iterations"] != float64(1) ||
		got["run_id"] != "run-1" || got["tenant_id"] != tenant.String() || got["system_prompt"] != "do it" {
		t.Errorf("body = %v", got)
	}
	for _, gone := range []string{"model", "allowed_tools"} {
		if _, ok := got[gone]; ok {
			t.Errorf("body names %q; marketflow-ai picks the model and no tool is offered", gone)
		}
	}
}

// A failed run, an empty answer or a server error is ErrUnavailable, and a failed call is never
// retried (one model call per request).
func TestRunTaskFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"failed run":   {http.StatusOK, `{"status":"failed","error":"model down"}`},
		"empty answer": {http.StatusOK, `{"status":"completed","answer":"  "}`},
		"server error": {http.StatusBadGateway, `{"error":"x"}`},
		"refused":      {http.StatusUnauthorized, `{"error":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "k", 2*time.Second, zap.NewNop())
			if _, err := c.RunTask(context.Background(), TaskInput{RunID: "r", TenantID: uuid.New()}); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("err = %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("calls = %d, want 1", calls.Load())
			}
		})
	}
}

// Without a URL or key no call is made.
func TestRunTaskNotConfigured(t *testing.T) {
	for _, c := range []*Client{NewClient("", "k", 0, zap.NewNop()), NewClient("http://x", "", 0, zap.NewNop())} {
		if c.Enabled() {
			t.Error("enabled without configuration")
		}
		if _, err := c.RunTask(context.Background(), TaskInput{}); !errors.Is(err, ErrUnavailable) {
			t.Errorf("err = %v", err)
		}
	}
}

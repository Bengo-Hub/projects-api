package aicredits

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Check and Consume speak subscriptions-api's S2S credit contract for the ai_credits service.
func TestCreditsContract(t *testing.T) {
	tenant := uuid.New()
	var consumeBody map[string]any
	var consumeKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "svc" {
			t.Errorf("missing service key on %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/s2s/credits/ai_credits/check":
			if r.URL.Query().Get("tenant_id") != tenant.String() || r.URL.Query().Get("units") != "1" {
				t.Errorf("check query = %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"allowed":false,"reason":"insufficient_credits","bundle_balance":0}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/s2s/credits/ai_credits/consume":
			consumeKey = r.Header.Get("Idempotency-Key")
			_ = json.NewDecoder(r.Body).Decode(&consumeBody)
			_, _ = w.Write([]byte(`{"allowed":true,"replayed":true}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "svc", zap.NewNop())
	d, err := c.Check(context.Background(), tenant, 1)
	if err != nil || d.Allowed || d.Reason != "insufficient_credits" {
		t.Fatalf("check = %+v, %v", d, err)
	}
	d, err = c.Consume(context.Background(), tenant, 1, "projects:ai:k", "Projects AI")
	if err != nil || !d.Allowed || !d.Replayed {
		t.Fatalf("consume = %+v, %v", d, err)
	}
	if consumeKey != "projects:ai:k" || consumeBody["key"] != "projects:ai:k" || consumeBody["units"] != float64(1) ||
		consumeBody["tenant_id"] != tenant.String() {
		t.Errorf("consume key %q body %v", consumeKey, consumeBody)
	}
}

// An unconfigured client or a non-2xx answer is an error, never an allowance.
func TestCreditsErrors(t *testing.T) {
	if _, err := NewClient("", "k", zap.NewNop()).Check(context.Background(), uuid.New(), 1); err == nil {
		t.Error("unconfigured check allowed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", zap.NewNop())
	if _, err := c.Check(context.Background(), uuid.New(), 1); err == nil {
		t.Error("401 check allowed")
	}
	if _, err := c.Consume(context.Background(), uuid.New(), 1, "key", ""); err == nil {
		t.Error("401 consume allowed")
	}
	if _, err := c.Consume(context.Background(), uuid.New(), 1, "", ""); err == nil {
		t.Error("consume without a key allowed")
	}
}

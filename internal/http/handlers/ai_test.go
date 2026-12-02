package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/services/aiassist"
)

// Each AI error maps to a status and a code the UI acts on; a refusal for credits is 402
// ai_credits_exhausted with the wallet's reason.
func TestAIErrorMapping(t *testing.T) {
	h := NewAIHandler(zap.NewNop(), nil, nil)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{&aiassist.CreditError{Reason: "insufficient_credits"}, http.StatusPaymentRequired, "ai_credits_exhausted"},
		{fmt.Errorf("%w: x", aiassist.ErrCreditsUnknown), http.StatusServiceUnavailable, "ai_credits_unknown"},
		{fmt.Errorf("%w: x", aiassist.ErrUnavailable), http.StatusServiceUnavailable, "ai_unavailable"},
		{aiassist.ValidationError{Msg: "brief is required"}, http.StatusUnprocessableEntity, "validation_error"},
		{aiassist.ErrNotFound, http.StatusNotFound, "not_found"},
		{errors.New("db down"), http.StatusInternalServerError, ""},
	} {
		w := httptest.NewRecorder()
		h.answer(w, nil, tc.err)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != tc.status || (tc.code != "" && body["code"] != tc.code) {
			t.Errorf("%v: %d %v", tc.err, w.Code, body)
		}
		if tc.code == "ai_credits_exhausted" && body["reason"] != "insufficient_credits" {
			t.Errorf("reason missing: %v", body)
		}
		if w.Code == http.StatusInternalServerError && body["error"] != genericServerError {
			t.Errorf("5xx leaked detail: %v", body)
		}
	}
}

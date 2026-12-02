package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/http/authz"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/services/aiassist"
)

// AIHandler serves the AI assistant (sprint 10). Every answer is a draft: these routes write no
// task, risk, estimate or report. Each paid route spends the tenant's prepaid AI credits in
// subscriptions-api (none for the platform owner); send Idempotency-Key to make a retry free.
type AIHandler struct {
	log   *zap.Logger
	svc   *aiassist.Service
	usage *aiassist.EntUsage
}

// NewAIHandler creates the handler. svc and usage may be nil in route tests.
func NewAIHandler(log *zap.Logger, svc *aiassist.Service, usage *aiassist.EntUsage) *AIHandler {
	return &AIHandler{log: log.Named("ai.handler"), svc: svc, usage: usage}
}

// RegisterRoutes mounts the AI routes behind the module gate. Every route needs projects.ai.add
// (projects.ai.view for the usage page) plus the permission of the thing the draft becomes:
// tasks.add for a breakdown, risks.add for risk suggestions, tasks.view for estimates and
// projects.view for a status summary.
func (h *AIHandler) RegisterRoutes(r chi.Router, gate func(http.Handler) http.Handler) {
	req := authz.Require
	use := req(rbac.PermAIAdd)
	r.Group(func(g chi.Router) {
		g.Use(gate)
		g.With(use, req(rbac.PermTasksAdd)).Post("/projects/{projectID}/ai/task-breakdown", h.TaskBreakdown)
		g.With(use, req(rbac.PermProjectsView)).Post("/projects/{projectID}/ai/status-summary", h.StatusSummary)
		g.With(use, req(rbac.PermRisksAdd)).Post("/projects/{projectID}/ai/risk-suggestions", h.RiskSuggestions)
		g.With(use, req(rbac.PermTasksView)).Post("/projects/{projectID}/ai/estimates", h.Estimates)
		g.With(use).Post("/ai/search", h.Search)
		g.With(req(rbac.PermAIView)).Get("/ai/usage", h.Usage)
	})
}

// viewer is who asks and what the model may read for them: their visible projects, the budget
// only with projects.financials.view on a plan with budget_tracking, tenders only with
// projects.tenders.view.
func viewer(r *http.Request) aiassist.Viewer {
	a := accessOf(r)
	return aiassist.Viewer{
		TenantID: a.TenantID, UserID: a.AuthUserID, VisibleTo: a.VisibleTo(),
		Financials: a.Has(rbac.PermFinancialsView) && FeatureOn(r, "budget_tracking"),
		Tenders:    a.Has(rbac.PermTendersView),
	}
}

func requestKey(r *http.Request) string { return aiassist.RequestKey(r.Header.Get("Idempotency-Key")) }

// decodeAI reads a JSON body of at most 32 KB.
func decodeAI(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(v); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// TaskBreakdown drafts tasks from a brief (POST /projects/{projectID}/ai/task-breakdown).
func (h *AIHandler) TaskBreakdown(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in aiassist.TaskBreakdownRequest
	if !decodeAI(w, r, &in) {
		return
	}
	out, err := h.svc.TaskBreakdown(r.Context(), viewer(r), projectID, in, requestKey(r))
	h.answer(w, out, err)
}

// StatusSummary drafts a status narrative (POST /projects/{projectID}/ai/status-summary). The
// status report editor can call it to prefill a draft; the body is optional.
func (h *AIHandler) StatusSummary(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in aiassist.StatusSummaryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		respondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	out, err := h.svc.StatusSummary(r.Context(), viewer(r), projectID, in, requestKey(r))
	h.answer(w, out, err)
}

// RiskSuggestions drafts risks (POST /projects/{projectID}/ai/risk-suggestions).
func (h *AIHandler) RiskSuggestions(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	out, err := h.svc.RiskSuggestions(r.Context(), viewer(r), projectID, requestKey(r))
	h.answer(w, out, err)
}

// Estimates drafts effort for tasks (POST /projects/{projectID}/ai/estimates).
func (h *AIHandler) Estimates(w http.ResponseWriter, r *http.Request) {
	_, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in aiassist.EstimatesRequest
	if !decodeAI(w, r, &in) {
		return
	}
	out, err := h.svc.Estimates(r.Context(), viewer(r), projectID, in, requestKey(r))
	h.answer(w, out, err)
}

// Search ranks the caller's projects and tenders for a question (POST /ai/search).
func (h *AIHandler) Search(w http.ResponseWriter, r *http.Request) {
	if _, ok := parseTenant(w, r); !ok {
		return
	}
	var in aiassist.SearchRequest
	if !decodeAI(w, r, &in) {
		return
	}
	out, err := h.svc.Search(r.Context(), viewer(r), in, requestKey(r))
	h.answer(w, out, err)
}

// Usage is the tenant's AI usage (GET /ai/usage?days=30&limit=50&offset=0): per-feature totals and
// one page of rows, newest first. No prompt or answer text is kept.
func (h *AIHandler) Usage(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := parseTenant(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	days, limit, offset := 30, 50, 0
	for _, p := range []struct {
		name     string
		dst      *int
		min, max int
	}{{"days", &days, 1, 366}, {"limit", &limit, 1, 100}, {"offset", &offset, 0, 1 << 30}} {
		if v := q.Get(p.name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < p.min || n > p.max {
				respondJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid " + p.name, "code": "invalid_request"})
				return
			}
			*p.dst = n
		}
	}
	since := time.Now().UTC().AddDate(0, 0, -days)
	rep, err := h.usage.Report(r.Context(), tenantID, aiassist.UsageFilter{Since: since, Limit: limit, Offset: offset})
	if err != nil {
		serverError(w, h.log, "ai usage report failed", err)
		return
	}
	respondJSON(w, http.StatusOK, rep)
}

// answer writes a draft or maps the error to a coded response the UI acts on.
func (h *AIHandler) answer(w http.ResponseWriter, out any, err error) {
	if err == nil {
		respondJSON(w, http.StatusOK, out)
		return
	}
	var credit *aiassist.CreditError
	var verr aiassist.ValidationError
	switch {
	case errors.As(err, &credit):
		respondJSON(w, http.StatusPaymentRequired, map[string]any{
			"error": "Not enough AI credits. Top up AI credits to use the AI assistant.", "code": "ai_credits_exhausted", "reason": credit.Reason,
		})
	case errors.Is(err, aiassist.ErrCreditsUnknown):
		respondJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "AI credits could not be checked right now", "code": "ai_credits_unknown"})
	case errors.Is(err, aiassist.ErrInFlight):
		respondJSON(w, http.StatusConflict, map[string]any{"error": "This request is still running; try again in a moment", "code": "ai_request_in_progress"})
	case errors.Is(err, aiassist.ErrKeyUsed):
		respondJSON(w, http.StatusConflict, map[string]any{"error": "This request was already answered; start a new one", "code": "ai_request_key_used"})
	case errors.Is(err, aiassist.ErrUnavailable):
		respondJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "AI is unavailable right now; nothing was charged", "code": "ai_unavailable"})
	case errors.As(err, &verr):
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": verr.Error(), "code": "validation_error"})
	case errors.Is(err, aiassist.ErrNotFound):
		respondJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	default:
		serverError(w, h.log, "ai request failed", err)
	}
}

package handlers

import (
	"errors"
	"net/http"

	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/http/authz"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/services/governance"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// GovernanceHandler serves a project's governance (sprint 7, US-7.1): governance roles, the RACI
// matrix and the decision log, all under /projects/{projectID} (membership scoping).
type GovernanceHandler struct {
	log     *zap.Logger
	svc     *governance.Service
	tenants TenantDetails // brands PDFs (nil: the tenant slug and default colours)
}

func NewGovernanceHandler(log *zap.Logger, svc *governance.Service) *GovernanceHandler {
	return &GovernanceHandler{log: log.Named("governance.handler"), svc: svc}
}

// WithTenants brands the decision PDF with the tenant's name and colour.
func (h *GovernanceHandler) WithTenants(t TenantDetails) *GovernanceHandler {
	h.tenants = t
	return h
}

// RegisterRoutes mounts the routes behind the project_management feature (reads included). Reads
// need projects.governance.view, edits projects.governance.manage; a decision's verdict needs view
// and being one of its named approvers (checked in the service).
func (h *GovernanceHandler) RegisterRoutes(r chi.Router, module func(http.Handler) http.Handler) {
	view, manage := authz.Require(rbac.PermGovernanceView), authz.Require(rbac.PermGovernanceManage)
	r.Group(func(g chi.Router) {
		g.Use(module)
		g.With(view).Get("/projects/{projectID}/governance/roles", h.ListRoles)
		g.With(manage).Post("/projects/{projectID}/governance/roles", h.CreateRole)
		g.With(manage).Put("/projects/{projectID}/governance/roles/{roleID}", h.UpdateRole)
		g.With(manage).Delete("/projects/{projectID}/governance/roles/{roleID}", h.DeleteRole)

		g.With(view).Get("/projects/{projectID}/raci", h.ListRACI)
		g.With(manage).Post("/projects/{projectID}/raci", h.CreateRACI)
		g.With(manage).Put("/projects/{projectID}/raci/{entryID}", h.UpdateRACI)
		g.With(manage).Delete("/projects/{projectID}/raci/{entryID}", h.DeleteRACI)

		g.With(view).Get("/projects/{projectID}/decisions", h.ListDecisions)
		g.With(manage).Post("/projects/{projectID}/decisions", h.LogDecision)
		g.With(view).Get("/projects/{projectID}/decisions/{decisionID}", h.GetDecision)
		g.With(view).Get("/projects/{projectID}/decisions/{decisionID}/pdf", h.DecisionPDF)
		g.With(manage).Put("/projects/{projectID}/decisions/{decisionID}", h.UpdateDecision)
		g.With(manage).Delete("/projects/{projectID}/decisions/{decisionID}", h.DeleteDecision)
		g.With(view).Post("/projects/{projectID}/decisions/{decisionID}/decide", h.Decide)
		g.With(manage).Post("/projects/{projectID}/decisions/{decisionID}/supersede", h.Supersede)
	})
}

func (h *GovernanceHandler) fail(w http.ResponseWriter, err error, msg string) {
	var verr governance.ValidationError
	var serr *governance.StateError
	switch {
	case errors.Is(err, governance.ErrNotFound):
		respondJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	case errors.Is(err, governance.ErrNotApprover):
		respondJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "not_approver"})
	case errors.As(err, &verr):
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": verr.Error(), "code": "validation_error"})
	case errors.As(err, &serr):
		respondJSON(w, http.StatusConflict, map[string]any{"error": serr.Msg, "code": serr.Code})
	default:
		serverError(w, h.log, msg, err)
	}
}

// scoped is projectScope plus one more id path parameter.
func scoped(w http.ResponseWriter, r *http.Request, param string) (uuid.UUID, uuid.UUID, uuid.UUID, bool) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	id, ok := uuidParam(w, r, param)
	if !ok {
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	return tenantID, projectID, id, true
}

// ---- roles ----

func (h *GovernanceHandler) ListRoles(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	out, err := h.svc.ListRoles(r.Context(), tenantID, projectID)
	if err != nil {
		h.fail(w, err, "list governance roles failed")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *GovernanceHandler) CreateRole(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in governance.RoleInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.CreateRole(r.Context(), tenantID, projectID, in)
	if err != nil {
		h.fail(w, err, "create governance role failed")
		return
	}
	respondJSON(w, http.StatusCreated, out)
}

func (h *GovernanceHandler) UpdateRole(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "roleID")
	if !ok {
		return
	}
	var in governance.RoleInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.UpdateRole(r.Context(), tenantID, projectID, id, in)
	if err != nil {
		h.fail(w, err, "update governance role failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *GovernanceHandler) DeleteRole(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "roleID")
	if !ok {
		return
	}
	if err := h.svc.DeleteRole(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "delete governance role failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- RACI ----

func (h *GovernanceHandler) ListRACI(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	out, err := h.svc.ListRACI(r.Context(), tenantID, projectID)
	if err != nil {
		h.fail(w, err, "list raci failed")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *GovernanceHandler) CreateRACI(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in governance.RACIInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.CreateRACI(r.Context(), tenantID, projectID, in)
	if err != nil {
		h.fail(w, err, "create raci failed")
		return
	}
	respondJSON(w, http.StatusCreated, out)
}

func (h *GovernanceHandler) UpdateRACI(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "entryID")
	if !ok {
		return
	}
	var in governance.RACIInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.UpdateRACI(r.Context(), tenantID, projectID, id, in)
	if err != nil {
		h.fail(w, err, "update raci failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *GovernanceHandler) DeleteRACI(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "entryID")
	if !ok {
		return
	}
	if err := h.svc.DeleteRACI(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "delete raci failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- decisions ----

func (h *GovernanceHandler) ListDecisions(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	items, total, err := h.svc.ListDecisions(r.Context(), tenantID, projectID,
		governance.DecisionFilter{Status: r.URL.Query().Get("status"), Limit: p.Limit, Offset: p.Offset})
	if err != nil {
		h.fail(w, err, "list decisions failed")
		return
	}
	respondJSON(w, http.StatusOK, pagination.NewResponse(items, total, p))
}

func (h *GovernanceHandler) LogDecision(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in governance.DecisionInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.LogDecision(r.Context(), tenantID, projectID, in)
	if err != nil {
		h.fail(w, err, "log decision failed")
		return
	}
	respondJSON(w, http.StatusCreated, out)
}

func (h *GovernanceHandler) GetDecision(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	out, err := h.svc.GetDecision(r.Context(), tenantID, projectID, id)
	if err != nil {
		h.fail(w, err, "load decision failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

// DecisionPDF renders a logged decision with its approvers' answers and signatures.
func (h *GovernanceHandler) DecisionPDF(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	doc, err := h.svc.DecisionDocument(r.Context(), tenantID, projectID, id)
	if err != nil {
		h.fail(w, err, "load decision failed")
		return
	}
	name, color := pdfBranding(r, h.tenants, h.log)
	pdf, hash, err := signoff.Render(governance.BuildDecisionPDF(doc, name, color), "decision")
	if err != nil {
		serverError(w, h.log, "render decision failed", err)
		return
	}
	writePDF(w, pdf, hash, "decision-"+id.String()+".pdf")
}

func (h *GovernanceHandler) UpdateDecision(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	var in governance.DecisionInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.UpdateDecision(r.Context(), tenantID, projectID, id, in)
	if err != nil {
		h.fail(w, err, "update decision failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *GovernanceHandler) DeleteDecision(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	if err := h.svc.DeleteDecision(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "delete decision failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *GovernanceHandler) Decide(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	var in governance.VerdictInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.Decide(r.Context(), tenantID, projectID, id, in)
	if err != nil {
		h.fail(w, err, "decide failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *GovernanceHandler) Supersede(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := scoped(w, r, "decisionID")
	if !ok {
		return
	}
	var in struct {
		SupersededBy *uuid.UUID `json:"superseded_by"`
	}
	if r.ContentLength > 0 && !decode(w, r, &in) {
		return
	}
	out, err := h.svc.Supersede(r.Context(), tenantID, projectID, id, in.SupersededBy)
	if err != nil {
		h.fail(w, err, "supersede decision failed")
		return
	}
	respondJSON(w, http.StatusOK, out)
}

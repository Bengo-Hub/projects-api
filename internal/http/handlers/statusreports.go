package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	sharedcache "github.com/Bengo-Hub/cache"
	"github.com/Bengo-Hub/pagination"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/http/authz"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/services/digest"
	"github.com/bengobox/projects-service/internal/services/statusreports"
)

// ClientChecker answers whether a user is an active client of a project (*portal.Service).
type ClientChecker interface {
	IsClient(ctx context.Context, tenantID, projectID, userID uuid.UUID) (bool, error)
}

// TenantDetails reads a tenant's name and brand for a PDF (*TenantResolver).
type TenantDetails interface {
	GetTenantDetails(ctx context.Context, slug string) (sharedcache.TenantDetails, error)
}

// DigestSettings reads and saves the weekly digest switch (*digest.Service).
type DigestSettings interface {
	Settings(ctx context.Context, tenantID uuid.UUID) (digest.Settings, error)
	SaveSettings(ctx context.Context, tenantID uuid.UUID, in digest.Settings) (digest.Settings, error)
}

// StatusReportHandler serves status reports (sprint 7): the team's routes under
// /projects/{projectID}/status-reports, the client's under /portal/projects/{projectID}/status-reports
// (sprint 14, US-14.5), and the weekly digest switch under /settings/digest.
type StatusReportHandler struct {
	log     *zap.Logger
	svc     *statusreports.Service
	clients ClientChecker
	tenants TenantDetails
	digest  DigestSettings
}

// NewStatusReportHandler creates the handler. clients, tenants and digest may be nil: the portal
// routes then answer 404, PDFs carry no tenant name, and the digest routes answer 503.
func NewStatusReportHandler(log *zap.Logger, svc *statusreports.Service, clients ClientChecker, tenants TenantDetails, d DigestSettings) *StatusReportHandler {
	return &StatusReportHandler{log: log.Named("statusreports.handler"), svc: svc, clients: clients, tenants: tenants, digest: d}
}

// RegisterRoutes mounts the routes. Every team and settings route needs the project_management
// feature (module, reads included); the portal routes need client_portal, like the rest of the
// portal. Sharing needs projects.reports.manage and projects.portal.manage. The digest switch is a
// tenant-wide setting: reading it needs projects.reports.view, changing it projects.reports.manage
// and the admin tier.
func (h *StatusReportHandler) RegisterRoutes(r chi.Router, module, portalFeature func(http.Handler) http.Handler) {
	req := authz.Require
	view, manage := req(rbac.PermReportsView), req(rbac.PermReportsManage)
	r.Group(func(g chi.Router) {
		g.Use(module)
		g.With(view).Get("/projects/{projectID}/status-reports", h.List)
		g.With(manage).Post("/projects/{projectID}/status-reports", h.Create)
		g.With(view).Get("/projects/{projectID}/status-reports/{reportID}", h.Get)
		g.With(manage).Put("/projects/{projectID}/status-reports/{reportID}", h.Update)
		g.With(manage).Delete("/projects/{projectID}/status-reports/{reportID}", h.Delete)
		g.With(manage).Post("/projects/{projectID}/status-reports/{reportID}/refresh", h.Refresh)
		g.With(manage).Post("/projects/{projectID}/status-reports/{reportID}/publish", h.Publish)
		g.With(manage, req(rbac.PermPortalManage)).Post("/projects/{projectID}/status-reports/{reportID}/share", h.Share)
		g.With(manage, req(rbac.PermPortalManage)).Post("/projects/{projectID}/status-reports/{reportID}/unshare", h.Unshare)
		g.With(view).Get("/projects/{projectID}/status-reports/{reportID}/pdf", h.PDF)

		g.With(view).Get("/settings/digest", h.GetDigest)
		g.With(manage, authz.RequireAdminTier).Put("/settings/digest", h.SetDigest)
	})
	r.Group(func(g chi.Router) {
		g.Use(portalFeature)
		pv := req(rbac.PermPortalView)
		g.With(pv).Get("/portal/projects/{projectID}/status-reports", h.PortalList)
		g.With(pv).Get("/portal/projects/{projectID}/status-reports/{reportID}", h.PortalGet)
		g.With(pv).Get("/portal/projects/{projectID}/status-reports/{reportID}/pdf", h.PortalPDF)
	})
}

// reportAccess is what the caller may see: financials need projects.financials.view and the
// budget_tracking feature.
func reportAccess(r *http.Request) statusreports.Access {
	return statusreports.Access{Financials: accessOf(r).Has(rbac.PermFinancialsView) && FeatureOn(r, "budget_tracking")}
}

func (h *StatusReportHandler) fail(w http.ResponseWriter, err error, msg string) {
	var verr statusreports.ValidationError
	var serr *statusreports.StateError
	switch {
	case errors.Is(err, statusreports.ErrNotFound):
		respondJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	case errors.As(err, &verr):
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": verr.Error(), "code": "validation_error"})
	case errors.As(err, &serr):
		respondJSON(w, http.StatusConflict, map[string]any{"error": serr.Msg, "code": serr.Code})
	default:
		serverError(w, h.log, msg, err)
	}
}

// reportScope is projectScope plus the report id.
func reportScope(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, uuid.UUID, bool) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	id, ok := uuidParam(w, r, "reportID")
	if !ok {
		return uuid.Nil, uuid.Nil, uuid.Nil, false
	}
	return tenantID, projectID, id, true
}

func (h *StatusReportHandler) List(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	items, total, err := h.svc.List(r.Context(), tenantID, projectID,
		statusreports.ListFilter{Status: r.URL.Query().Get("status"), Limit: p.Limit, Offset: p.Offset}, reportAccess(r))
	if err != nil {
		h.fail(w, err, "list status reports failed")
		return
	}
	respondJSON(w, http.StatusOK, pagination.NewResponse(items, total, p))
}

func (h *StatusReportHandler) Create(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := projectScope(w, r)
	if !ok {
		return
	}
	var in statusreports.CreateInput
	if !decode(w, r, &in) {
		return
	}
	out, err := h.svc.Create(r.Context(), tenantID, projectID, in, reportAccess(r))
	if err != nil {
		h.fail(w, err, "create status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, out.ID, http.StatusCreated)
}

// respondView answers with the report as the caller may see it.
func (h *StatusReportHandler) respondView(w http.ResponseWriter, r *http.Request, tenantID, projectID, id uuid.UUID, status int) {
	v, err := h.svc.Get(r.Context(), tenantID, projectID, id, reportAccess(r))
	if err != nil {
		h.fail(w, err, "load status report failed")
		return
	}
	respondJSON(w, status, v)
}

func (h *StatusReportHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

func (h *StatusReportHandler) Update(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	var in statusreports.UpdateInput
	if !decode(w, r, &in) {
		return
	}
	if _, err := h.svc.Update(r.Context(), tenantID, projectID, id, in); err != nil {
		h.fail(w, err, "update status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

func (h *StatusReportHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	if err := h.svc.Delete(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "delete status report failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *StatusReportHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	if _, err := h.svc.Refresh(r.Context(), tenantID, projectID, id, reportAccess(r)); err != nil {
		h.fail(w, err, "refresh status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

func (h *StatusReportHandler) Publish(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	if _, err := h.svc.Publish(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "publish status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

func (h *StatusReportHandler) Share(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	var in statusreports.ShareInput
	if r.ContentLength > 0 && !decode(w, r, &in) {
		return
	}
	if in.IncludeFinancials && !reportAccess(r).Financials {
		respondJSON(w, http.StatusForbidden, map[string]any{
			"error": "only someone who may see project financials can share them", "code": "permission_denied",
			"required_permission": rbac.PermFinancialsView,
		})
		return
	}
	if _, err := h.svc.Share(noticeCtx(r), tenantID, projectID, id, in); err != nil {
		h.fail(w, err, "share status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

func (h *StatusReportHandler) Unshare(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	if _, err := h.svc.Unshare(r.Context(), tenantID, projectID, id); err != nil {
		h.fail(w, err, "unshare status report failed")
		return
	}
	h.respondView(w, r, tenantID, projectID, id, http.StatusOK)
}

// branding resolves the tenant's name and colour for a PDF, best effort.
func (h *StatusReportHandler) branding(r *http.Request) statusreports.Branding {
	name, color := pdfBranding(r, h.tenants, h.log)
	return statusreports.Branding{TenantName: name, PrimaryColor: color}
}

// pdfBranding is the tenant's name and primary colour for a PDF (best effort): the slug when
// tenants is nil or the lookup fails.
func pdfBranding(r *http.Request, tenants TenantDetails, log *zap.Logger) (name, color string) {
	slug := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if _, err := uuid.Parse(slug); err == nil {
		slug = ""
		if a := accessOf(r); a != nil && a.Claims != nil {
			slug = a.Claims.TenantSlug
		}
	}
	name = slug
	if tenants == nil || slug == "" {
		return name, ""
	}
	td, err := tenants.GetTenantDetails(r.Context(), slug)
	if err != nil {
		log.Debug("tenant details for a PDF not read", zap.Error(err))
		return name, ""
	}
	if td.Name != "" {
		name = td.Name
	}
	return name, sharedcache.GetTenantBranding(td).PrimaryColor
}

func (h *StatusReportHandler) PDF(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, id, ok := reportScope(w, r)
	if !ok {
		return
	}
	acc := reportAccess(r)
	v, err := h.svc.Get(r.Context(), tenantID, projectID, id, acc)
	if err != nil {
		h.fail(w, err, "load status report failed")
		return
	}
	pdf, hash, err := statusreports.RenderPDF(statusreports.TeamDoc(v.ProjectStatusReport, v.ProjectName, acc),
		v.Status == statusreports.StatusDraft, h.branding(r))
	if err != nil {
		serverError(w, h.log, "render status report failed", err)
		return
	}
	writePDF(w, pdf, hash, "status-report-"+id.String()+".pdf")
}

// ---- portal ----

// clientScope checks that the caller is an active client of the project; anything else answers 404.
func (h *StatusReportHandler) clientScope(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	tenantID, ok := parseTenant(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	projectID, ok := uuidParam(w, r, "projectID")
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	if h.clients == nil {
		respondError(w, http.StatusNotFound, "project not found")
		return uuid.Nil, uuid.Nil, false
	}
	is, err := h.clients.IsClient(r.Context(), tenantID, projectID, actorID(r))
	if err != nil {
		serverError(w, h.log, "portal client check failed", err)
		return uuid.Nil, uuid.Nil, false
	}
	if !is {
		respondError(w, http.StatusNotFound, "project not found")
		return uuid.Nil, uuid.Nil, false
	}
	return tenantID, projectID, true
}

func (h *StatusReportHandler) PortalList(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := h.clientScope(w, r)
	if !ok {
		return
	}
	p := pagination.Parse(r)
	items, total, err := h.svc.PortalList(r.Context(), tenantID, projectID, p.Limit, p.Offset)
	if err != nil {
		h.fail(w, err, "portal status reports failed")
		return
	}
	respondJSON(w, http.StatusOK, pagination.NewResponse(items, total, p))
}

func (h *StatusReportHandler) PortalGet(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := h.clientScope(w, r)
	if !ok {
		return
	}
	id, ok := uuidParam(w, r, "reportID")
	if !ok {
		return
	}
	v, err := h.svc.PortalGet(r.Context(), tenantID, projectID, id)
	if err != nil {
		h.fail(w, err, "portal status report failed")
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (h *StatusReportHandler) PortalPDF(w http.ResponseWriter, r *http.Request) {
	tenantID, projectID, ok := h.clientScope(w, r)
	if !ok {
		return
	}
	id, ok := uuidParam(w, r, "reportID")
	if !ok {
		return
	}
	v, err := h.svc.PortalGet(r.Context(), tenantID, projectID, id)
	if err != nil {
		h.fail(w, err, "portal status report failed")
		return
	}
	pdf, hash, err := statusreports.RenderPDF(v, false, h.branding(r))
	if err != nil {
		serverError(w, h.log, "render status report failed", err)
		return
	}
	writePDF(w, pdf, hash, "status-report-"+id.String()+".pdf")
}

// ---- digest settings ----

func (h *StatusReportHandler) GetDigest(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := parseTenant(w, r)
	if !ok {
		return
	}
	if h.digest == nil {
		respondError(w, http.StatusServiceUnavailable, "digest settings are unavailable")
		return
	}
	out, err := h.digest.Settings(r.Context(), tenantID)
	if err != nil {
		serverError(w, h.log, "digest settings failed", err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (h *StatusReportHandler) SetDigest(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := parseTenant(w, r)
	if !ok {
		return
	}
	var in struct {
		WeeklyEnabled *bool `json:"weekly_enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.WeeklyEnabled == nil {
		respondJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "weekly_enabled is required", "code": "validation_error"})
		return
	}
	if h.digest == nil {
		respondError(w, http.StatusServiceUnavailable, "digest settings are unavailable")
		return
	}
	out, err := h.digest.SaveSettings(r.Context(), tenantID, digest.Settings{WeeklyEnabled: *in.WeeklyEnabled})
	if err != nil {
		serverError(w, h.log, "save digest settings failed", err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

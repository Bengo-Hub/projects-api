// Package statusreports holds project status reports (sprint 7): a report per project and period
// with RAG ratings, a narrative, highlights, and the risks, milestones, KPIs and financial snapshot
// the auto-fill takes from the project. The project manager edits a draft, publishes it, and may
// share a published report with the project's clients in the portal (sprint 14, US-14.5).
//
// Every write records its activity entry and its project.* outbox event in the same transaction.
// Sharing writes one project.status_report.shared notice per signed-in client in that transaction
// and, after the commit, one per client still at the invite stage (their address read from
// marketflow, best effort), like the milestone review notice.
package statusreports

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	entreport "github.com/bengobox/projects-service/internal/ent/projectstatusreport"
	"github.com/bengobox/projects-service/internal/platform/events"
	"github.com/bengobox/projects-service/internal/platform/marketflow"
	"github.com/bengobox/projects-service/internal/reportmodel"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/financials"
	"github.com/bengobox/projects-service/internal/services/people"
	"github.com/bengobox/projects-service/internal/services/txn"
)

// Report states.
const (
	StatusDraft     = "draft"
	StatusPublished = "published"
)

// Event types (subject project.<type>). published and unshared carry no recipient; shared is
// person-addressed (notify payload), one per client.
const (
	EventPublished = "status_report.published"
	EventShared    = "status_report.shared"
	EventUnshared  = "status_report.unshared"
	EventDeleted   = "status_report.deleted"
)

// Limits.
const (
	MaxHighlights     = 20
	MaxHighlightRunes = 300
	MaxRiskLines      = 20
	MaxMilestoneLines = 30
	MaxNarrativeRunes = 20000
	MaxTitleRunes     = 200
	// MaxPeriodDays bounds one report's period (a quarter and a bit).
	MaxPeriodDays = 100
	// MaxReports bounds one project's history.
	MaxReports = 2000
)

var (
	// ErrNotFound is a project or report the tenant does not have.
	ErrNotFound = errors.New("not found")
)

// ValidationError is a 422 with a message the user can act on.
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// StateError is a 409: the report is not in a state that allows the action (code names it).
type StateError struct {
	Code string
	Msg  string
}

func (e *StateError) Error() string { return e.Msg }

func stateErr(code, msg string) error { return &StateError{Code: code, Msg: msg} }

// Finance is the slice of the financials service the auto-fill reads; *financials.Service has it.
type Finance interface {
	ProjectProgress(ctx context.Context, tenantID, projectID uuid.UUID) (financials.Progress, error)
	Project(ctx context.Context, tenantID, projectID uuid.UUID) (*financials.ProjectFinancials, error)
}

// Contacts reads one CRM contact; *marketflow.Client implements it.
type Contacts interface {
	GetContact(ctx context.Context, tenantID, contactID uuid.UUID) (marketflow.Contact, error)
}

// Service is the status reports service.
type Service struct {
	client *ent.Client
	fin    Finance
	crm    Contacts
	log    *zap.Logger
	now    func() time.Time
}

// NewService builds the service. fin may be nil (no KPIs from earned value, no financial snapshot).
func NewService(client *ent.Client, fin Finance, log *zap.Logger) *Service {
	return &Service{client: client, fin: fin, log: log.Named("statusreports.svc"), now: time.Now}
}

// WithContacts sets the CRM reader the share notice uses for clients still at the invite stage.
func (s *Service) WithContacts(c Contacts) *Service {
	s.crm = c
	return s
}

// project loads a tenant's project.
func project(ctx context.Context, c *ent.ProjectClient, tenantID, projectID uuid.UUID) (*ent.Project, error) {
	p, err := c.Query().Where(entproject.ID(projectID), entproject.TenantID(tenantID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load project: %w", err)
	}
	return p, nil
}

// load reads a report of the project, optionally locking its row for the transaction first (ent
// is generated without the sql/lock feature, so the lock is a plain SELECT ... FOR UPDATE).
func load(ctx context.Context, tx *ent.Tx, tenantID, projectID, id uuid.UUID, lock bool) (*ent.ProjectStatusReport, error) {
	if lock {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM project_status_reports WHERE id = $1 AND tenant_id = $2 AND project_id = $3 FOR UPDATE`,
			id, tenantID, projectID)
		if err != nil {
			return nil, fmt.Errorf("lock report: %w", err)
		}
		found := rows.Next()
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("lock report: %w", err)
		}
		if !found {
			return nil, ErrNotFound
		}
	}
	r, err := tx.ProjectStatusReport.Query().Where(entreport.ID(id), entreport.TenantID(tenantID), entreport.ProjectID(projectID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load report: %w", err)
	}
	return r, nil
}

func record(ctx context.Context, tx *ent.Tx, r *ent.ProjectStatusReport, action string, changes map[string]any) error {
	return activity.Record(ctx, tx, activity.Entry{
		TenantID: r.TenantID, ProjectID: activity.Ref(r.ProjectID), EntityType: "status_report", EntityID: r.ID,
		Action: action, Changes: changes,
	})
}

func payload(r *ent.ProjectStatusReport) map[string]any {
	return map[string]any{
		"project_id": r.ProjectID.String(), "report_id": r.ID.String(), "title": r.Title, "status": r.Status,
		"period_start": r.PeriodStart.Format(time.DateOnly), "period_end": r.PeriodEnd.Format(time.DateOnly),
		"rag_overall": r.RagOverall, "client_visible": r.ClientVisible,
	}
}

// ---- inputs ----

// Date is a YYYY-MM-DD date in JSON.
type Date struct{ time.Time }

func (d *Date) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return ValidationError("dates must be YYYY-MM-DD")
	}
	d.Time = t
	return nil
}

// CreateInput opens a draft for a period. Without dates the period is the last full week, Monday
// to Sunday.
type CreateInput struct {
	PeriodStart *Date  `json:"period_start"`
	PeriodEnd   *Date  `json:"period_end"`
	Title       string `json:"title"`
}

// UpdateInput edits a draft; nil fields stay.
type UpdateInput struct {
	Title       *string                      `json:"title"`
	RAGOverall  *string                      `json:"rag_overall"`
	RAGSchedule *string                      `json:"rag_schedule"`
	RAGCost     *string                      `json:"rag_cost"`
	RAGScope    *string                      `json:"rag_scope"`
	Narrative   *string                      `json:"narrative"`
	Highlights  *[]string                    `json:"highlights"`
	Risks       *[]reportmodel.RiskLine      `json:"risks"`
	Milestones  *[]reportmodel.MilestoneLine `json:"milestones"`
}

// ShareInput shares a published report with the project's clients.
type ShareInput struct {
	IncludeFinancials bool `json:"include_financials"`
}

// Access is what the caller may see and do, decided by the handler from permissions and the plan.
type Access struct {
	// Financials: the caller holds projects.financials.view and the plan has budget_tracking. Only
	// then does a fill take the money snapshot and a read show it.
	Financials bool
}

// LastWeek returns Monday to Sunday of the week before now's.
func LastWeek(now time.Time) (time.Time, time.Time) {
	d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	wd := int(d.Weekday())
	if wd == 0 {
		wd = 7
	}
	monday := d.AddDate(0, 0, -(wd - 1))
	return monday.AddDate(0, 0, -7), monday.AddDate(0, 0, -1)
}

func day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// period validates and returns the report period.
func (s *Service) period(in CreateInput) (time.Time, time.Time, error) {
	start, end := LastWeek(s.now())
	if in.PeriodStart != nil && !in.PeriodStart.IsZero() {
		start = day(in.PeriodStart.Time)
	}
	if in.PeriodEnd != nil && !in.PeriodEnd.IsZero() {
		end = day(in.PeriodEnd.Time)
	}
	if end.Before(start) {
		return start, end, ValidationError("period_end must be on or after period_start")
	}
	if end.Sub(start) > MaxPeriodDays*24*time.Hour {
		return start, end, ValidationError(fmt.Sprintf("a report covers at most %d days", MaxPeriodDays))
	}
	return start, end, nil
}

// DefaultTitle names a report after its period.
func DefaultTitle(start, end time.Time) string {
	return "Status report " + start.Format("2 Jan 2006") + " to " + end.Format("2 Jan 2006")
}

func clean(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max]))
	}
	return s
}

// ---- writes ----

// Create opens a draft for the period, filled from the project. A second report for the same
// project and period answers 409 report_exists.
func (s *Service) Create(ctx context.Context, tenantID, projectID uuid.UUID, in CreateInput, acc Access) (*ent.ProjectStatusReport, error) {
	start, end, err := s.period(in)
	if err != nil {
		return nil, err
	}
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	// The fill reads treasury and may take a moment, so it runs before the transaction.
	fill, err := s.fill(ctx, p, start, end, acc)
	if err != nil {
		return nil, err
	}
	title := clean(in.Title, MaxTitleRunes)
	if title == "" {
		title = DefaultTitle(start, end)
	}
	actor := activity.ActorFrom(ctx)
	var out *ent.ProjectStatusReport
	err = txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		n, err := tx.ProjectStatusReport.Query().Where(entreport.TenantID(tenantID), entreport.ProjectID(projectID)).Count(ctx)
		if err != nil {
			return fmt.Errorf("count reports: %w", err)
		}
		if n >= MaxReports {
			return ValidationError(fmt.Sprintf("a project keeps at most %d status reports", MaxReports))
		}
		exists, err := tx.ProjectStatusReport.Query().Where(entreport.TenantID(tenantID), entreport.ProjectID(projectID),
			entreport.PeriodStart(start), entreport.PeriodEnd(end)).Exist(ctx)
		if err != nil {
			return fmt.Errorf("check period: %w", err)
		}
		if exists {
			return stateErr("report_exists", "this project already has a report for that period")
		}
		c := tx.ProjectStatusReport.Create().SetTenantID(tenantID).SetProjectID(projectID).SetTitle(title).
			SetPeriodStart(start).SetPeriodEnd(end).SetStatus(StatusDraft).
			SetRagOverall(fill.Suggested.Overall).SetRagSchedule(fill.Suggested.Schedule).
			SetRagCost(fill.Suggested.Cost).SetRagScope(fill.Suggested.Scope).
			SetHighlights(fill.Highlights).SetRisks(fill.Risks).SetMilestones(fill.Milestones).
			SetKpis(fill.KPIs).SetSuggested(fill.Suggested).SetFilledAt(s.now().UTC()).SetCreatedBy(actor)
		if fill.Financials != nil {
			c.SetFinancials(fill.Financials)
		}
		if out, err = c.Save(ctx); err != nil {
			if ent.IsConstraintError(err) {
				return stateErr("report_exists", "this project already has a report for that period")
			}
			return fmt.Errorf("create report: %w", err)
		}
		return record(ctx, tx, out, activity.ActionCreated, map[string]any{
			"title": out.Title, "period_start": start.Format(time.DateOnly), "period_end": end.Format(time.DateOnly),
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Refresh fills a draft again from the project: risks, milestones, KPIs, the suggested ratings
// and, for a caller with financial access, the money snapshot. The ratings, narrative and
// highlights the project manager wrote stay as they are.
func (s *Service) Refresh(ctx context.Context, tenantID, projectID, id uuid.UUID, acc Access) (*ent.ProjectStatusReport, error) {
	cur, err := s.client.ProjectStatusReport.Query().
		Where(entreport.ID(id), entreport.TenantID(tenantID), entreport.ProjectID(projectID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load report: %w", err)
	}
	if cur.Status != StatusDraft {
		return nil, stateErr("report_published", "a published report cannot be filled again")
	}
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	fill, err := s.fill(ctx, p, cur.PeriodStart, cur.PeriodEnd, acc)
	if err != nil {
		return nil, err
	}
	var out *ent.ProjectStatusReport
	err = txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if r.Status != StatusDraft {
			return stateErr("report_published", "a published report cannot be filled again")
		}
		u := r.Update().SetRisks(fill.Risks).SetMilestones(fill.Milestones).SetKpis(fill.KPIs).
			SetSuggested(fill.Suggested).SetFilledAt(s.now().UTC()).SetUpdatedBy(activity.ActorFrom(ctx))
		if fill.Financials != nil {
			u.SetFinancials(fill.Financials)
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("refresh report: %w", err)
		}
		return record(ctx, tx, out, activity.ActionUpdated, map[string]any{"refreshed": true})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func ragField(name string, v *string) (string, error) {
	r := strings.ToLower(strings.TrimSpace(*v))
	if !reportmodel.ValidRAG(r) {
		return "", ValidationError(name + " must be green, amber, red or empty")
	}
	return r, nil
}

// Update edits a draft.
func (s *Service) Update(ctx context.Context, tenantID, projectID, id uuid.UUID, in UpdateInput) (*ent.ProjectStatusReport, error) {
	var out *ent.ProjectStatusReport
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if r.Status != StatusDraft {
			return stateErr("report_published", "a published report cannot be edited")
		}
		u := r.Update().SetUpdatedBy(activity.ActorFrom(ctx))
		changes := map[string]any{}
		if in.Title != nil {
			t := clean(*in.Title, MaxTitleRunes)
			if t == "" {
				return ValidationError("title cannot be empty")
			}
			u.SetTitle(t)
			changes["title"] = t
		}
		for _, f := range []struct {
			name string
			v    *string
			set  func(string)
		}{
			{"rag_overall", in.RAGOverall, func(v string) { u.SetRagOverall(v) }},
			{"rag_schedule", in.RAGSchedule, func(v string) { u.SetRagSchedule(v) }},
			{"rag_cost", in.RAGCost, func(v string) { u.SetRagCost(v) }},
			{"rag_scope", in.RAGScope, func(v string) { u.SetRagScope(v) }},
		} {
			if f.v == nil {
				continue
			}
			v, err := ragField(f.name, f.v)
			if err != nil {
				return err
			}
			f.set(v)
			changes[f.name] = v
		}
		if in.Narrative != nil {
			n := richtext.Sanitize(*in.Narrative)
			if len([]rune(n)) > MaxNarrativeRunes {
				return ValidationError(fmt.Sprintf("the narrative is at most %d characters", MaxNarrativeRunes))
			}
			u.SetNarrative(n)
			changes["narrative"] = "changed"
		}
		if in.Highlights != nil {
			h, err := cleanHighlights(*in.Highlights)
			if err != nil {
				return err
			}
			u.SetHighlights(h)
			changes["highlights"] = len(h)
		}
		if in.Risks != nil {
			rl, err := cleanRisks(*in.Risks)
			if err != nil {
				return err
			}
			u.SetRisks(rl)
			changes["risks"] = len(rl)
		}
		if in.Milestones != nil {
			ml, err := cleanMilestones(*in.Milestones)
			if err != nil {
				return err
			}
			u.SetMilestones(ml)
			changes["milestones"] = len(ml)
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("update report: %w", err)
		}
		return record(ctx, tx, out, activity.ActionUpdated, changes)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func cleanHighlights(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	for _, h := range in {
		h = strings.Join(strings.Fields(h), " ")
		if h == "" {
			continue
		}
		if len([]rune(h)) > MaxHighlightRunes {
			return nil, ValidationError(fmt.Sprintf("a highlight is at most %d characters", MaxHighlightRunes))
		}
		out = append(out, h)
	}
	if len(out) > MaxHighlights {
		return nil, ValidationError(fmt.Sprintf("a report has at most %d highlights", MaxHighlights))
	}
	return out, nil
}

func cleanRisks(in []reportmodel.RiskLine) ([]reportmodel.RiskLine, error) {
	if len(in) > MaxRiskLines {
		return nil, ValidationError(fmt.Sprintf("a report lists at most %d risks", MaxRiskLines))
	}
	out := make([]reportmodel.RiskLine, 0, len(in))
	for _, r := range in {
		r.Title = clean(r.Title, MaxTitleRunes)
		if r.Title == "" {
			return nil, ValidationError("every risk needs a title")
		}
		if r.Likelihood < 0 || r.Likelihood > 5 || r.Impact < 0 || r.Impact > 5 {
			return nil, ValidationError("likelihood and impact are between 1 and 5")
		}
		r.Score = r.Likelihood * r.Impact
		r.OwnerName = clean(r.OwnerName, MaxTitleRunes)
		r.Mitigation = clean(r.Mitigation, MaxHighlightRunes*3)
		r.Status = clean(r.Status, 40)
		out = append(out, r)
	}
	return out, nil
}

func cleanMilestones(in []reportmodel.MilestoneLine) ([]reportmodel.MilestoneLine, error) {
	if len(in) > MaxMilestoneLines {
		return nil, ValidationError(fmt.Sprintf("a report lists at most %d milestones", MaxMilestoneLines))
	}
	out := make([]reportmodel.MilestoneLine, 0, len(in))
	for _, m := range in {
		m.Name = clean(m.Name, MaxTitleRunes)
		if m.Name == "" {
			return nil, ValidationError("every milestone needs a name")
		}
		m.Status = clean(m.Status, 40)
		out = append(out, m)
	}
	return out, nil
}

// Publish freezes a draft. It needs an overall rating.
func (s *Service) Publish(ctx context.Context, tenantID, projectID, id uuid.UUID) (*ent.ProjectStatusReport, error) {
	var out *ent.ProjectStatusReport
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if r.Status != StatusDraft {
			return stateErr("report_published", "this report is already published")
		}
		if r.RagOverall == "" {
			return ValidationError("set the overall rating before publishing")
		}
		actor := activity.ActorFrom(ctx)
		u := r.Update().SetStatus(StatusPublished).SetPublishedAt(s.now().UTC())
		if actor != uuid.Nil {
			u.SetPublishedBy(actor)
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("publish report: %w", err)
		}
		if err := record(ctx, tx, out, activity.ActionUpdated, map[string]any{"status": map[string]any{"from": StatusDraft, "to": StatusPublished}}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventPublished, projectID, tenantID, payload(out))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes a draft; a published report stays in the project's history.
func (s *Service) Delete(ctx context.Context, tenantID, projectID, id uuid.UUID) error {
	return txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if r.Status != StatusDraft {
			return stateErr("report_published", "a published report cannot be deleted")
		}
		if err := tx.ProjectStatusReport.DeleteOne(r).Exec(ctx); err != nil {
			return fmt.Errorf("delete report: %w", err)
		}
		if err := record(ctx, tx, r, activity.ActionDeleted, map[string]any{"title": r.Title}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventDeleted, projectID, tenantID, payload(r))
	})
}

// ---- reads ----

// View is a report as the team reads it, with the people's names. Financials is nil for a reader
// without financial access; FinancialsHidden then says a snapshot exists.
type View struct {
	*ent.ProjectStatusReport
	ProjectName      string `json:"project_name"`
	CreatedByName    string `json:"created_by_name"`
	PublishedByName  string `json:"published_by_name"`
	SharedByName     string `json:"shared_by_name"`
	FinancialsHidden bool   `json:"financials_hidden"`
}

// views turns rows into views for a reader, in one name lookup.
func (s *Service) views(ctx context.Context, tenantID uuid.UUID, projectName string, rows []*ent.ProjectStatusReport, acc Access) ([]View, error) {
	ids := []uuid.UUID{}
	for _, r := range rows {
		ids = append(ids, r.CreatedBy)
		if r.PublishedBy != nil {
			ids = append(ids, *r.PublishedBy)
		}
		if r.SharedBy != nil {
			ids = append(ids, *r.SharedBy)
		}
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]View, len(rows))
	for i, r := range rows {
		cp := *r
		v := View{ProjectStatusReport: &cp, ProjectName: projectName, CreatedByName: names[r.CreatedBy].Label()}
		if r.PublishedBy != nil {
			v.PublishedByName = names[*r.PublishedBy].Label()
		}
		if r.SharedBy != nil {
			v.SharedByName = names[*r.SharedBy].Label()
		}
		if !acc.Financials && cp.Financials != nil {
			cp.Financials = nil
			v.FinancialsHidden = true
		}
		out[i] = v
	}
	return out, nil
}

// Get returns one report.
func (s *Service) Get(ctx context.Context, tenantID, projectID, id uuid.UUID, acc Access) (View, error) {
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return View{}, err
	}
	r, err := s.client.ProjectStatusReport.Query().
		Where(entreport.ID(id), entreport.TenantID(tenantID), entreport.ProjectID(projectID)).Only(ctx)
	if ent.IsNotFound(err) {
		return View{}, ErrNotFound
	}
	if err != nil {
		return View{}, fmt.Errorf("load report: %w", err)
	}
	out, err := s.views(ctx, tenantID, p.Name, []*ent.ProjectStatusReport{r}, acc)
	if err != nil {
		return View{}, err
	}
	return out[0], nil
}

// ListFilter narrows a project's history.
type ListFilter struct {
	Status string
	Limit  int
	Offset int
}

// List returns one page of a project's reports, newest period first.
func (s *Service) List(ctx context.Context, tenantID, projectID uuid.UUID, f ListFilter, acc Access) ([]View, int, error) {
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return nil, 0, err
	}
	q := s.client.ProjectStatusReport.Query().Where(entreport.TenantID(tenantID), entreport.ProjectID(projectID))
	if f.Status != "" {
		if !slices.Contains([]string{StatusDraft, StatusPublished}, f.Status) {
			return nil, 0, ValidationError("status must be draft or published")
		}
		q = q.Where(entreport.Status(f.Status))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count reports: %w", err)
	}
	if f.Limit <= 0 {
		f.Limit = 20
	}
	rows, err := q.Order(ent.Desc(entreport.FieldPeriodEnd), ent.Desc(entreport.FieldCreatedAt)).
		Offset(f.Offset).Limit(f.Limit).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list reports: %w", err)
	}
	out, err := s.views(ctx, tenantID, p.Name, rows, acc)
	return out, total, err
}

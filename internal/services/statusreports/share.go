package statusreports

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	entreport "github.com/bengobox/projects-service/internal/ent/projectstatusreport"
	"github.com/bengobox/projects-service/internal/platform/events"
	"github.com/bengobox/projects-service/internal/reportmodel"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/notify"
	"github.com/bengobox/projects-service/internal/services/txn"
)

// contactTimeout bounds the CRM read for one invited client's share notice.
const contactTimeout = 5 * time.Second

// ReportPath is the client portal link of a shared report:
// /{org}/portal/projects/{id}?tab=reports&report={id}.
func ReportPath(ctx context.Context, projectID, reportID uuid.UUID) string {
	return notify.PortalPath(ctx, projectID, uuid.Nil) + "?tab=reports&report=" + reportID.String()
}

// shareNotice is the project.status_report.shared notice of r by the acting teammate.
func shareNotice(ctx context.Context, projects *ent.ProjectClient, users *ent.ProjectsUserClient, r *ent.ProjectStatusReport) (notify.Notice, error) {
	p, err := projects.Query().Where(entproject.ID(r.ProjectID), entproject.TenantID(r.TenantID)).Select(entproject.FieldName).Only(ctx)
	if err != nil {
		return notify.Notice{}, fmt.Errorf("load project: %w", err)
	}
	actor, err := notify.ActorOf(ctx, users, r.TenantID, activity.ActorFrom(ctx))
	if err != nil {
		return notify.Notice{}, err
	}
	return notify.Notice{
		TenantID: r.TenantID, ProjectID: r.ProjectID, ProjectName: p.Name, Actor: actor,
		ActionPath: ReportPath(ctx, r.ProjectID, r.ID),
		Extra: map[string]any{
			"report_id": r.ID.String(), "report_title": r.Title, "rag_overall": r.RagOverall,
			"period_start": r.PeriodStart.Format(time.DateOnly), "period_end": r.PeriodEnd.Format(time.DateOnly),
		},
	}, nil
}

// Share makes a published report visible to the project's clients in the portal. Financials go
// with it only when includeFinancials is set. The first share (not already visible) tells each
// signed-in client in the transaction and each invited client after it; changing only the
// financials choice of a shared report sends nothing.
func (s *Service) Share(ctx context.Context, tenantID, projectID, id uuid.UUID, in ShareInput) (*ent.ProjectStatusReport, error) {
	var out *ent.ProjectStatusReport
	first := false
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if r.Status != StatusPublished {
			return stateErr("report_not_published", "publish the report before sharing it")
		}
		first = !r.ClientVisible
		u := r.Update().SetClientVisible(true).SetIncludeFinancials(in.IncludeFinancials)
		if first {
			u.SetSharedAt(s.now().UTC())
			if actor := activity.ActorFrom(ctx); actor != uuid.Nil {
				u.SetSharedBy(actor)
			}
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("share report: %w", err)
		}
		if err := record(ctx, tx, out, activity.ActionUpdated, map[string]any{
			"client_visible": true, "include_financials": in.IncludeFinancials,
		}); err != nil {
			return err
		}
		if !first {
			return nil
		}
		clients, err := notify.ProjectClients(ctx, tx, tenantID, projectID)
		if err != nil || len(clients) == 0 {
			return err
		}
		n, err := shareNotice(ctx, tx.Project, tx.ProjectsUser, out)
		if err != nil {
			return err
		}
		return notify.Write(ctx, tx, EventShared, n, clients)
	})
	if err != nil {
		return nil, err
	}
	if first {
		s.notifyInvitedClients(ctx, out)
	}
	return out, nil
}

// Unshare takes a report out of the portal.
func (s *Service) Unshare(ctx context.Context, tenantID, projectID, id uuid.UUID) (*ent.ProjectStatusReport, error) {
	var out *ent.ProjectStatusReport
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		r, err := load(ctx, tx, tenantID, projectID, id, true)
		if err != nil {
			return err
		}
		if !r.ClientVisible {
			out = r
			return nil
		}
		if out, err = r.Update().SetClientVisible(false).Save(ctx); err != nil {
			return fmt.Errorf("unshare report: %w", err)
		}
		if err := record(ctx, tx, out, activity.ActionUpdated, map[string]any{"client_visible": false}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventUnshared, projectID, tenantID, payload(out))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// notifyInvitedClients writes project.status_report.shared to each client still at the invite
// stage, at the email and phone marketflow holds for their contact now. Best effort after the
// commit, the same rules as the milestone review notice (milestones.notifyInvitedClients): each
// read has its own timeout, an unreadable, erased or unreachable contact is skipped with a warning.
func (s *Service) notifyInvitedClients(ctx context.Context, r *ent.ProjectStatusReport) {
	if s.crm == nil || r == nil {
		return
	}
	log := s.log.With(zap.String("report_id", r.ID.String()))
	invited, err := notify.InvitedClients(ctx, s.client.ProjectMember, r.TenantID, r.ProjectID)
	if err != nil {
		log.Warn("share notice: invited clients not read", zap.Error(err))
		return
	}
	if len(invited) == 0 {
		return
	}
	n, err := shareNotice(ctx, s.client.Project, s.client.ProjectsUser, r)
	if err != nil {
		log.Warn("share notice: not built for invited clients", zap.Error(err))
		return
	}
	for _, c := range invited {
		cctx, cancel := context.WithTimeout(ctx, contactTimeout)
		contact, err := s.crm.GetContact(cctx, r.TenantID, c.ContactID)
		cancel()
		if err != nil {
			log.Warn("share notice: CRM contact not read, invited client skipped", zap.String("member_id", c.MemberID.String()), zap.Error(err))
			continue
		}
		email, phone := strings.TrimSpace(contact.Email), strings.TrimSpace(contact.Phone)
		if contact.Erased() || (email == "" && phone == "") {
			log.Warn("share notice: CRM contact has no email or phone, invited client skipped", zap.String("member_id", c.MemberID.String()))
			continue
		}
		name := contact.Name()
		if strings.TrimSpace(name) == "" {
			name = c.Name
		}
		if err := notify.WriteExternal(ctx, s.client, EventShared, n, notify.External{
			MemberID: c.MemberID, Email: email, Phone: phone, Name: name,
		}); err != nil {
			log.Warn("share notice: not written for invited client", zap.String("member_id", c.MemberID.String()), zap.Error(err))
		}
	}
}

// ---- portal reads ----

// ClientView is a shared report as a client reads it: no internal fields (who wrote it, the
// suggested ratings and their reasons), and the money snapshot only when the project manager
// included it.
type ClientView struct {
	ID          uuid.UUID                   `json:"id"`
	ProjectID   uuid.UUID                   `json:"project_id"`
	ProjectName string                      `json:"project_name"`
	Title       string                      `json:"title"`
	PeriodStart string                      `json:"period_start"`
	PeriodEnd   string                      `json:"period_end"`
	RAGOverall  string                      `json:"rag_overall"`
	RAGSchedule string                      `json:"rag_schedule"`
	RAGCost     string                      `json:"rag_cost"`
	RAGScope    string                      `json:"rag_scope"`
	Narrative   string                      `json:"narrative"`
	Highlights  []string                    `json:"highlights"`
	Risks       []reportmodel.RiskLine      `json:"risks"`
	Milestones  []reportmodel.MilestoneLine `json:"milestones"`
	KPIs        reportmodel.KPIs            `json:"kpis"`
	Financials  *reportmodel.Financials     `json:"financials,omitempty"`
	PublishedAt *time.Time                  `json:"published_at,omitempty"`
	SharedAt    *time.Time                  `json:"shared_at,omitempty"`
}

// ClientViewOf maps a report to what a client sees.
func ClientViewOf(r *ent.ProjectStatusReport, projectName string) ClientView {
	v := ClientView{
		ID: r.ID, ProjectID: r.ProjectID, ProjectName: projectName, Title: r.Title,
		PeriodStart: r.PeriodStart.Format(time.DateOnly), PeriodEnd: r.PeriodEnd.Format(time.DateOnly),
		RAGOverall: r.RagOverall, RAGSchedule: r.RagSchedule, RAGCost: r.RagCost, RAGScope: r.RagScope,
		Narrative: r.Narrative, Highlights: r.Highlights, Milestones: r.Milestones, KPIs: r.Kpis,
		PublishedAt: r.PublishedAt, SharedAt: r.SharedAt,
		Risks: make([]reportmodel.RiskLine, len(r.Risks)),
	}
	if v.Highlights == nil {
		v.Highlights = []string{}
	}
	if v.Milestones == nil {
		v.Milestones = []reportmodel.MilestoneLine{}
	}
	for i, rl := range r.Risks {
		rl.RiskID = nil // a client never gets a link into the register
		v.Risks[i] = rl
	}
	if r.IncludeFinancials && r.Financials != nil {
		v.Financials = r.Financials
	}
	if !r.IncludeFinancials {
		// A cost rating says how the money stands; it goes with the financials or not at all.
		v.RAGCost = ""
	}
	return v
}

// sharedQuery is the reports a client of the project may read: published and shared.
func (s *Service) sharedQuery(tenantID, projectID uuid.UUID) *ent.ProjectStatusReportQuery {
	return s.client.ProjectStatusReport.Query().Where(entreport.TenantID(tenantID), entreport.ProjectID(projectID),
		entreport.Status(StatusPublished), entreport.ClientVisible(true))
}

// PortalList lists a project's shared reports, newest period first. The caller has checked that
// the reader is an active client of the project.
func (s *Service) PortalList(ctx context.Context, tenantID, projectID uuid.UUID, limit, offset int) ([]ClientView, int, error) {
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return nil, 0, err
	}
	q := s.sharedQuery(tenantID, projectID)
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count shared reports: %w", err)
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := q.Order(ent.Desc(entreport.FieldPeriodEnd)).Offset(offset).Limit(limit).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list shared reports: %w", err)
	}
	out := make([]ClientView, len(rows))
	for i, r := range rows {
		out[i] = ClientViewOf(r, p.Name)
	}
	return out, total, nil
}

// PortalGet returns one shared report; anything not shared answers ErrNotFound.
func (s *Service) PortalGet(ctx context.Context, tenantID, projectID, id uuid.UUID) (ClientView, error) {
	p, err := project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return ClientView{}, err
	}
	r, err := s.sharedQuery(tenantID, projectID).Where(entreport.ID(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return ClientView{}, ErrNotFound
	}
	if err != nil {
		return ClientView{}, fmt.Errorf("load shared report: %w", err)
	}
	return ClientViewOf(r, p.Name), nil
}

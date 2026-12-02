// Package digest builds the weekly projects digest (sprint 7): once a week every staff member with
// something to act on gets one project.digest.weekly event, which notifications-api turns into an
// email and a WhatsApp message. The digest names, across the person's open projects, their
// overdue tasks, their tasks due this week, the milestones due this week of projects they lead,
// the risks whose score rose in the past week (risks they own or of projects they lead) and what
// waits for their approval (change requests and logged decisions).
//
// One job runs it across pods (app.runDigest, through the shared run-once helper). The digest is
// idempotent per person and ISO week: a project_digest_sends row, unique on (tenant, user, week),
// is written in the same transaction as the event, so a rerun never sends twice. A tenant switches
// the digest off in its settings (tenant_settings, key "digest").
package digest

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entmilestone "github.com/bengobox/projects-service/internal/ent/milestone"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	entcr "github.com/bengobox/projects-service/internal/ent/projectchangerequest"
	entdecision "github.com/bengobox/projects-service/internal/ent/projectdecision"
	entmember "github.com/bengobox/projects-service/internal/ent/projectmember"
	entrisk "github.com/bengobox/projects-service/internal/ent/projectrisk"
	entprojectsuser "github.com/bengobox/projects-service/internal/ent/projectsuser"
	enttask "github.com/bengobox/projects-service/internal/ent/task"
	entassignee "github.com/bengobox/projects-service/internal/ent/taskassignee"
	entsetting "github.com/bengobox/projects-service/internal/ent/tenantsetting"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/platform/events"
	"github.com/bengobox/projects-service/internal/services/txn"
)

// EventWeekly is the digest event (subject project.digest.weekly), one per person and week.
const EventWeekly = "digest.weekly"

// Limits.
const (
	// MaxItems is how many lines of each list one digest carries (the counts are complete).
	MaxItems = 5
	// maxTenantRows bounds each per-tenant read; a tenant past it gets a digest of what was read.
	maxTenantRows = 20000
	// RiskWindow is how far back a score rise counts as rising this week.
	RiskWindow = 7 * 24 * time.Hour
)

// settingsKey is the tenant_settings document key of the digest settings.
const settingsKey = "digest"

// closedProjectStatuses are the project states the digest leaves out.
var closedProjectStatuses = []string{"completed", "closed", "cancelled", "archived"}

// milestoneDone are the milestone states that need nothing more.
var milestoneDone = []string{"completed", "approved"}

// leadRoles are the member roles that lead a project beside its owner.
var leadRoles = []string{"owner", "manager"}

// Settings are a tenant's digest settings.
type Settings struct {
	// WeeklyEnabled sends the weekly digest; on unless the tenant switched it off.
	WeeklyEnabled bool `json:"weekly_enabled"`
}

// GetSettings reads a tenant's digest settings (the default when it has none).
func GetSettings(ctx context.Context, client *ent.Client, tenantID uuid.UUID) (Settings, error) {
	out := Settings{WeeklyEnabled: true}
	row, err := client.TenantSetting.Query().Where(entsetting.TenantID(tenantID)).Only(ctx)
	if ent.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, fmt.Errorf("load digest settings: %w", err)
	}
	doc, _ := row.Settings[settingsKey].(map[string]any)
	if v, ok := doc["weekly_enabled"].(bool); ok {
		out.WeeklyEnabled = v
	}
	return out, nil
}

// SetSettings saves a tenant's digest settings, keeping its other settings.
func SetSettings(ctx context.Context, client *ent.Client, tenantID uuid.UUID, in Settings) (Settings, error) {
	doc := map[string]any{"weekly_enabled": in.WeeklyEnabled}
	err := txn.Run(ctx, client, func(tx *ent.Tx) error {
		row, err := tx.TenantSetting.Query().Where(entsetting.TenantID(tenantID)).Only(ctx)
		if ent.IsNotFound(err) {
			err = tx.TenantSetting.Create().SetTenantID(tenantID).SetSettings(map[string]any{settingsKey: doc}).Exec(ctx)
			if ent.IsConstraintError(err) {
				return fmt.Errorf("digest settings were saved at the same moment; try again")
			}
			return err
		}
		if err != nil {
			return fmt.Errorf("load tenant settings: %w", err)
		}
		settings := make(map[string]any, len(row.Settings)+1)
		for k, v := range row.Settings {
			settings[k] = v
		}
		settings[settingsKey] = doc
		return row.Update().SetSettings(settings).Exec(ctx)
	})
	if err != nil {
		return Settings{}, err
	}
	return in, nil
}

// Week is an ISO week: its label (2026-W47) and its Monday and following Monday (UTC dates).
type Week struct {
	Label string
	Start time.Time
	End   time.Time // exclusive
}

// WeekOf returns the ISO week containing t.
func WeekOf(t time.Time) Week {
	t = t.UTC()
	y, w := t.ISOWeek()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	wd := int(d.Weekday())
	if wd == 0 {
		wd = 7
	}
	start := d.AddDate(0, 0, -(wd - 1))
	return Week{Label: fmt.Sprintf("%d-W%02d", y, w), Start: start, End: start.AddDate(0, 0, 7)}
}

// Item is one line of a digest list.
type Item struct {
	Title   string `json:"title"`
	Project string `json:"project"`
	Due     string `json:"due,omitempty"`
}

// Summary is one person's digest.
type Summary struct {
	Overdue          []Item `json:"overdue"`
	DueThisWeek      []Item `json:"due_this_week"`
	Milestones       []Item `json:"milestones"`
	RisingRisks      []Item `json:"rising_risks"`
	PendingApprovals []Item `json:"pending_approvals"`
	OverdueCount     int    `json:"overdue_count"`
	DueCount         int    `json:"due_count"`
	MilestoneCount   int    `json:"milestone_count"`
	RiskCount        int    `json:"risk_count"`
	ApprovalCount    int    `json:"approval_count"`
}

// Empty reports a digest with nothing in it.
func (s Summary) Empty() bool {
	return s.OverdueCount+s.DueCount+s.MilestoneCount+s.RiskCount+s.ApprovalCount == 0
}

func (s *Summary) add(list *[]Item, count *int, it Item) {
	*count++
	if len(*list) < MaxItems {
		*list = append(*list, it)
	}
}

// Service runs the digest.
type Service struct {
	client *ent.Client
	log    *zap.Logger
}

// NewService builds the digest service.
func NewService(client *ent.Client, log *zap.Logger) *Service {
	return &Service{client: client, log: log.Named("digest.svc")}
}

// Settings reads a tenant's digest settings.
func (s *Service) Settings(ctx context.Context, tenantID uuid.UUID) (Settings, error) {
	return GetSettings(ctx, s.client, tenantID)
}

// SaveSettings saves a tenant's digest settings.
func (s *Service) SaveSettings(ctx context.Context, tenantID uuid.UUID, in Settings) (Settings, error) {
	return SetSettings(ctx, s.client, tenantID, in)
}

// Run sends this week's digest (the ISO week of now) to everyone with something to report, in every
// tenant that has open projects and has not switched the digest off. It returns how many digests
// it wrote; people who already had this week's digest are skipped.
func (s *Service) Run(ctx context.Context, now time.Time) (int, error) {
	var rows []struct {
		TenantID uuid.UUID `json:"tenant_id"`
	}
	if err := s.client.Project.Query().Where(entproject.StatusNotIn(closedProjectStatuses...)).
		Unique(true).Select(entproject.FieldTenantID).Scan(ctx, &rows); err != nil {
		return 0, fmt.Errorf("digest tenants: %w", err)
	}
	sent := 0
	for _, row := range rows {
		t := row.TenantID
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		st, err := GetSettings(ctx, s.client, t)
		if err != nil {
			s.log.Warn("digest settings not read, tenant skipped", zap.String("tenant", t.String()), zap.Error(err))
			continue
		}
		if !st.WeeklyEnabled {
			continue
		}
		n, err := s.RunTenant(ctx, t, now)
		sent += n
		if err != nil {
			s.log.Warn("digest failed for tenant", zap.String("tenant", t.String()), zap.Error(err))
		}
	}
	return sent, nil
}

// tenantData is everything one tenant's digests are built from, read in a few bounded queries.
type tenantData struct {
	projects map[uuid.UUID]*ent.Project
	staff    map[uuid.UUID]bool               // owners and active non-client members
	leads    map[uuid.UUID]map[uuid.UUID]bool // project -> its leads
	inactive map[uuid.UUID]bool
}

func (s *Service) load(ctx context.Context, tenantID uuid.UUID) (*tenantData, error) {
	d := &tenantData{projects: map[uuid.UUID]*ent.Project{}, staff: map[uuid.UUID]bool{}, leads: map[uuid.UUID]map[uuid.UUID]bool{}, inactive: map[uuid.UUID]bool{}}
	ps, err := s.client.Project.Query().Where(entproject.TenantID(tenantID), entproject.StatusNotIn(closedProjectStatuses...)).
		Select(entproject.FieldID, entproject.FieldName, entproject.FieldOwnerID).Limit(maxTenantRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("digest projects: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(ps))
	for _, p := range ps {
		d.projects[p.ID] = p
		d.staff[p.OwnerID] = true
		d.leads[p.ID] = map[uuid.UUID]bool{p.OwnerID: true}
		ids = append(ids, p.ID)
	}
	if len(ids) == 0 {
		return d, nil
	}
	members, err := s.client.ProjectMember.Query().
		Where(entmember.TenantID(tenantID), entmember.ProjectIDIn(ids...), entmember.LeftAtIsNil(), entmember.RoleCodeNEQ(rbac.RoleClient),
			entmember.UserIDNEQ(uuid.Nil)).
		Select(entmember.FieldProjectID, entmember.FieldUserID, entmember.FieldRoleCode).Limit(maxTenantRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("digest members: %w", err)
	}
	for _, m := range members {
		d.staff[m.UserID] = true
		if slices.Contains(leadRoles, m.RoleCode) {
			d.leads[m.ProjectID][m.UserID] = true
		}
	}
	inactive, err := s.client.ProjectsUser.Query().Where(entprojectsuser.TenantID(tenantID), entprojectsuser.Status("inactive")).
		Select(entprojectsuser.FieldAuthServiceUserID).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("digest inactive users: %w", err)
	}
	for _, u := range inactive {
		d.inactive[u.AuthServiceUserID] = true
	}
	return d, nil
}

func (d *tenantData) projectIDs() []uuid.UUID {
	out := make([]uuid.UUID, 0, len(d.projects))
	for id := range d.projects {
		out = append(out, id)
	}
	return out
}

func date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

// Build computes every person's digest of one tenant for week w, as of now.
func (s *Service) Build(ctx context.Context, tenantID uuid.UUID, w Week, now time.Time) (map[uuid.UUID]*Summary, error) {
	d, err := s.load(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]*Summary{}
	get := func(u uuid.UUID) *Summary {
		if out[u] == nil {
			out[u] = &Summary{}
		}
		return out[u]
	}
	ids := d.projectIDs()
	if len(ids) == 0 {
		return out, nil
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// The person's tasks: overdue, and due from today to the end of the week.
	assigned, err := s.client.TaskAssignee.Query().
		Where(entassignee.TenantID(tenantID), entassignee.HasTaskWith(enttask.ProjectIDIn(ids...), enttask.StatusNEQ("done"),
			enttask.DueDateNotNil(), enttask.DueDateLT(w.End))).
		WithTask().Limit(maxTenantRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("digest tasks: %w", err)
	}
	sort.SliceStable(assigned, func(i, j int) bool {
		return assigned[i].Edges.Task != nil && assigned[j].Edges.Task != nil && assigned[i].Edges.Task.DueDate.Before(assigned[j].Edges.Task.DueDate)
	})
	for _, a := range assigned {
		t := a.Edges.Task
		if t == nil || !d.staff[a.UserID] {
			continue
		}
		it := Item{Title: t.Title, Project: d.projects[t.ProjectID].Name, Due: date(t.DueDate)}
		sm := get(a.UserID)
		if t.DueDate.Before(today) {
			sm.add(&sm.Overdue, &sm.OverdueCount, it)
		} else {
			sm.add(&sm.DueThisWeek, &sm.DueCount, it)
		}
	}

	// Milestones due this week (or still overdue), to the project's leads.
	ms, err := s.client.Milestone.Query().
		Where(entmilestone.TenantID(tenantID), entmilestone.ProjectIDIn(ids...), entmilestone.StatusNotIn(milestoneDone...),
			entmilestone.TargetDateNotNil(), entmilestone.TargetDateLT(w.End)).
		Order(ent.Asc(entmilestone.FieldTargetDate)).Limit(maxTenantRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("digest milestones: %w", err)
	}
	for _, m := range ms {
		for u := range d.leads[m.ProjectID] {
			sm := get(u)
			sm.add(&sm.Milestones, &sm.MilestoneCount, Item{Title: m.Name, Project: d.projects[m.ProjectID].Name, Due: date(m.TargetDate)})
		}
	}

	// Rising risks: an open risk whose score went up in the past week, or a new high risk, to its
	// owner and the project's leads.
	rising, err := s.risingRisks(ctx, tenantID, now.Add(-RiskWindow))
	if err != nil {
		return nil, err
	}
	if len(rising) > 0 {
		risks, err := s.client.ProjectRisk.Query().Where(entrisk.TenantID(tenantID), entrisk.IDIn(rising...), entrisk.ProjectIDIn(ids...),
			entrisk.StatusIn("open", "monitoring")).Order(ent.Desc(entrisk.FieldScore)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("digest risks: %w", err)
		}
		for _, r := range risks {
			to := map[uuid.UUID]bool{}
			for u := range d.leads[r.ProjectID] {
				to[u] = true
			}
			if r.OwnerID != nil && d.staff[*r.OwnerID] {
				to[*r.OwnerID] = true
			}
			for u := range to {
				sm := get(u)
				sm.add(&sm.RisingRisks, &sm.RiskCount, Item{Title: fmt.Sprintf("%s (score %d)", r.Title, r.Score), Project: d.projects[r.ProjectID].Name})
			}
		}
	}

	if err := s.approvals(ctx, tenantID, d, ids, get); err != nil {
		return nil, err
	}

	for u := range out {
		if d.inactive[u] || !d.staff[u] {
			delete(out, u)
		}
	}
	return out, nil
}

// risingRisks returns the ids of risks whose score rose since since (from the activity log the
// risk register writes on every change), and of high risks raised since then.
func (s *Service) risingRisks(ctx context.Context, tenantID uuid.UUID, since time.Time) ([]uuid.UUID, error) {
	rows, err := s.client.QueryContext(ctx, `
		SELECT DISTINCT (payload->>'entity_id')::uuid FROM activities
		WHERE tenant_id = $1 AND occurred_at >= $2 AND (
			(activity_type = 'risk.updated' AND (payload->'changes'->'score'->>'to')::int > (payload->'changes'->'score'->>'from')::int)
			OR (activity_type = 'risk.created' AND (payload->'changes'->>'score')::int >= $3)
		)
		LIMIT 1000`, tenantID, since, 15)
	if err != nil {
		return nil, fmt.Errorf("digest rising risks: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("digest rising risks: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// approvals adds what waits for each person's decision: pending change requests of projects they
// lead (when they hold change approvals, never their own request) and logged decisions naming them
// as an approver they have not answered yet.
func (s *Service) approvals(ctx context.Context, tenantID uuid.UUID, d *tenantData, ids []uuid.UUID, get func(uuid.UUID) *Summary) error {
	crs, err := s.client.ProjectChangeRequest.Query().
		Where(entcr.TenantID(tenantID), entcr.ProjectIDIn(ids...), entcr.Status("pending")).
		Order(ent.Asc(entcr.FieldCreatedAt)).Limit(maxTenantRows).All(ctx)
	if err != nil {
		return fmt.Errorf("digest change requests: %w", err)
	}
	if len(crs) > 0 {
		cand := map[uuid.UUID]bool{}
		for _, cr := range crs {
			for u := range d.leads[cr.ProjectID] {
				cand[u] = true
			}
		}
		list := make([]uuid.UUID, 0, len(cand))
		for u := range cand {
			list = append(list, u)
		}
		holders, err := rbac.HoldersAmong(ctx, s.client.ProjectsUser, tenantID, list, rbac.PermChangeApprovals)
		if err != nil {
			return err
		}
		for _, cr := range crs {
			for u := range d.leads[cr.ProjectID] {
				if holders[u] && u != cr.RequestedBy {
					sm := get(u)
					sm.add(&sm.PendingApprovals, &sm.ApprovalCount, Item{Title: "Change request: " + cr.Title, Project: d.projects[cr.ProjectID].Name})
				}
			}
		}
	}
	decisions, err := s.client.ProjectDecision.Query().
		Where(entdecision.TenantID(tenantID), entdecision.ProjectIDIn(ids...), entdecision.Status("proposed")).
		Order(ent.Asc(entdecision.FieldCreatedAt)).Limit(maxTenantRows).All(ctx)
	if err != nil {
		return fmt.Errorf("digest decisions: %w", err)
	}
	for _, dc := range decisions {
		answered := map[uuid.UUID]bool{}
		for _, a := range dc.Approvals {
			answered[a.UserID] = true
		}
		for _, u := range dc.ApproverIds {
			if answered[u] || !d.staff[u] {
				continue
			}
			sm := get(u)
			sm.add(&sm.PendingApprovals, &sm.ApprovalCount, Item{Title: fmt.Sprintf("Decision %d: %s", dc.Number, dc.Title), Project: d.projects[dc.ProjectID].Name})
		}
	}
	return nil
}

// RunTenant writes this week's digest for every person of one tenant with something to report.
func (s *Service) RunTenant(ctx context.Context, tenantID uuid.UUID, now time.Time) (int, error) {
	w := WeekOf(now)
	summaries, err := s.Build(ctx, tenantID, w, now)
	if err != nil {
		return 0, err
	}
	users := make([]uuid.UUID, 0, len(summaries))
	for u, sm := range summaries {
		if !sm.Empty() {
			users = append(users, u)
		}
	}
	if len(users) == 0 {
		return 0, nil
	}
	known, err := s.client.ProjectsUser.Query().Where(entprojectsuser.TenantID(tenantID), entprojectsuser.AuthServiceUserIDIn(users...)).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("digest recipients: %w", err)
	}
	who := map[uuid.UUID]*ent.ProjectsUser{}
	for _, u := range known {
		who[u.AuthServiceUserID] = u
	}
	sent := 0
	for _, u := range users {
		ok, err := s.send(ctx, tenantID, u, who[u], w, summaries[u])
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	return sent, nil
}

// send writes one person's digest and its week marker in one transaction. A marker already there
// (this week's digest went out) skips the person.
func (s *Service) send(ctx context.Context, tenantID, userID uuid.UUID, u *ent.ProjectsUser, w Week, sm *Summary) (bool, error) {
	email, name := "", ""
	if u != nil {
		email, name = strings.TrimSpace(u.Email), strings.TrimSpace(u.Name)
	}
	sent := false
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		// The marker insert says whether this week is new for the person: no row inserted means a
		// digest already went out (on this pod or another).
		res, err := tx.ExecContext(ctx, `INSERT INTO project_digest_sends (id, tenant_id, user_id, week, sent_at)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (tenant_id, user_id, week) DO NOTHING`,
			uuid.New(), tenantID, userID, w.Label, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("digest marker: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		sent = true
		return events.Write(ctx, tx, events.AggregateProject, EventWeekly, userID, tenantID, map[string]any{
			"recipient_user_id": userID.String(), "recipient_email": email, "recipient_name": name,
			"week": w.Label, "week_start": w.Start.Format(time.DateOnly), "week_end": w.End.AddDate(0, 0, -1).Format(time.DateOnly),
			"overdue_count": sm.OverdueCount, "due_count": sm.DueCount, "milestone_count": sm.MilestoneCount,
			"risk_count": sm.RiskCount, "approval_count": sm.ApprovalCount,
			"overdue": sm.Overdue, "due_this_week": sm.DueThisWeek, "milestones": sm.Milestones,
			"rising_risks": sm.RisingRisks, "pending_approvals": sm.PendingApprovals,
			"action_path": "",
		})
	})
	return sent, err
}

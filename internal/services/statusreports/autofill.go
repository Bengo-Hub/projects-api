package statusreports

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entmilestone "github.com/bengobox/projects-service/internal/ent/milestone"
	entcr "github.com/bengobox/projects-service/internal/ent/projectchangerequest"
	entrisk "github.com/bengobox/projects-service/internal/ent/projectrisk"
	enttask "github.com/bengobox/projects-service/internal/ent/task"
	"github.com/bengobox/projects-service/internal/reportmodel"
	"github.com/bengobox/projects-service/internal/services/people"
)

// The auto-fill: what a report starts with, read from the project when the draft opens (and again
// on refresh). Each section is one bounded query.

const (
	// TopRisks is how many of the register's open risks a report starts with.
	TopRisks = 5
	// HighRiskScore is the score from which a risk counts as high (likelihood x impact, 1-25).
	HighRiskScore = 15
	// milestoneLookahead is how far past the period a milestone still shows as coming up.
	milestoneLookahead = 30 * 24 * time.Hour
	// maxHighlightMilestones caps the milestones a report's highlights name.
	maxHighlightMilestones = 5
)

// Milestone states that count as done.
var milestoneDone = []string{"completed", "approved"}

// openRiskStatuses are the risks still in play.
var openRiskStatuses = []string{"open", "monitoring"}

// Fill is everything the auto-fill produces.
type Fill struct {
	Risks      []reportmodel.RiskLine
	Milestones []reportmodel.MilestoneLine
	KPIs       reportmodel.KPIs
	Financials *reportmodel.Financials
	Suggested  reportmodel.Suggestion
	Highlights []string
}

// fill reads the project into a Fill for the period [start, end] (dates, end inclusive).
func (s *Service) fill(ctx context.Context, p *ent.Project, start, end time.Time, acc Access) (Fill, error) {
	f := Fill{Risks: []reportmodel.RiskLine{}, Milestones: []reportmodel.MilestoneLine{}, Highlights: []string{}}
	tenantID, projectID := p.TenantID, p.ID
	endExcl := end.AddDate(0, 0, 1)

	// Delivery: task progress by the earned value weights, without money.
	if s.fin != nil {
		prog, err := s.fin.ProjectProgress(ctx, tenantID, projectID)
		if err != nil {
			return f, err
		}
		f.KPIs.TasksTotal, f.KPIs.TasksDone, f.KPIs.TasksOverdue = prog.TasksTotal, prog.TasksDone, prog.TasksOverdue
		f.KPIs.PercentComplete, f.KPIs.PercentPlanned, f.KPIs.ScheduleIndex = prog.PercentComplete, prog.PercentPlanned, prog.ScheduleIndex
	}
	completed, err := s.client.Task.Query().Where(enttask.TenantID(tenantID), enttask.ProjectID(projectID), enttask.Status("done"),
		enttask.CompletedAtGTE(start), enttask.CompletedAtLT(endExcl)).Count(ctx)
	if err != nil {
		return f, fmt.Errorf("count completed tasks: %w", err)
	}
	f.KPIs.TasksCompletedInPeriod = completed

	if err := s.fillMilestones(ctx, &f, tenantID, projectID, start, endExcl); err != nil {
		return f, err
	}
	if err := s.fillRisks(ctx, &f, tenantID, projectID); err != nil {
		return f, err
	}
	pending, err := s.client.ProjectChangeRequest.Query().Where(entcr.TenantID(tenantID), entcr.ProjectID(projectID), entcr.Status("pending")).
		Select(entcr.FieldKind).Strings(ctx)
	if err != nil {
		return f, fmt.Errorf("pending change requests: %w", err)
	}
	f.KPIs.PendingChanges = len(pending)
	for _, k := range pending {
		if k == "scope" {
			f.KPIs.PendingScopeChanges++
		}
	}

	if acc.Financials && s.fin != nil {
		f.Financials = s.financials(ctx, tenantID, projectID)
	}
	if completed > 0 {
		f.Highlights = append([]string{fmt.Sprintf("%d %s completed in the period", completed, plural(completed, "task", "tasks"))}, f.Highlights...)
	}
	f.Suggested = Suggest(f.KPIs, f.Financials)
	return f, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// fillMilestones lists the milestones due from the period's start to milestoneLookahead past its
// end, plus any still overdue from before, and counts them all.
func (s *Service) fillMilestones(ctx context.Context, f *Fill, tenantID, projectID uuid.UUID, start, endExcl time.Time) error {
	all, err := s.client.Milestone.Query().Where(entmilestone.TenantID(tenantID), entmilestone.ProjectID(projectID)).
		Order(ent.Asc(entmilestone.FieldTargetDate)).Limit(500).All(ctx)
	if err != nil {
		return fmt.Errorf("load milestones: %w", err)
	}
	horizon := endExcl.Add(milestoneLookahead)
	for _, m := range all {
		done := slices.Contains(milestoneDone, m.Status)
		f.KPIs.MilestonesTotal++
		if done {
			f.KPIs.MilestonesDone++
			if !m.CompletedAt.IsZero() && !m.CompletedAt.Before(start) && m.CompletedAt.Before(endExcl) &&
				len(f.Highlights) < maxHighlightMilestones {
				f.Highlights = append(f.Highlights, "Milestone reached: "+m.Name)
			}
		}
		if m.TargetDate.IsZero() {
			continue
		}
		overdue := !done && m.TargetDate.Before(endExcl)
		if overdue {
			f.KPIs.MilestonesOverdue++
		}
		inWindow := !m.TargetDate.Before(start) && m.TargetDate.Before(horizon)
		if (inWindow || overdue) && len(f.Milestones) < MaxMilestoneLines {
			td := m.TargetDate
			f.Milestones = append(f.Milestones, reportmodel.MilestoneLine{
				MilestoneID: m.ID, Name: m.Name, TargetDate: &td, Status: m.Status, Overdue: overdue,
			})
		}
	}
	return nil
}

// fillRisks takes the register's top open risks by score and counts the open and high ones.
func (s *Service) fillRisks(ctx context.Context, f *Fill, tenantID, projectID uuid.UUID) error {
	open := s.client.ProjectRisk.Query().Where(entrisk.TenantID(tenantID), entrisk.ProjectID(projectID), entrisk.StatusIn(openRiskStatuses...))
	n, err := open.Clone().Count(ctx)
	if err != nil {
		return fmt.Errorf("count risks: %w", err)
	}
	high, err := open.Clone().Where(entrisk.ScoreGTE(HighRiskScore)).Count(ctx)
	if err != nil {
		return fmt.Errorf("count high risks: %w", err)
	}
	f.KPIs.OpenRisks, f.KPIs.HighRisks = n, high
	top, err := open.Clone().Order(ent.Desc(entrisk.FieldScore), ent.Asc(entrisk.FieldDueDate), ent.Asc(entrisk.FieldID)).
		Limit(TopRisks).All(ctx)
	if err != nil {
		return fmt.Errorf("top risks: %w", err)
	}
	owners := []uuid.UUID{}
	for _, r := range top {
		if r.OwnerID != nil {
			owners = append(owners, *r.OwnerID)
		}
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, owners)
	if err != nil {
		return err
	}
	for _, r := range top {
		id := r.ID
		line := reportmodel.RiskLine{RiskID: &id, Title: r.Title, Likelihood: r.Likelihood, Impact: r.Impact, Score: r.Score,
			Status: r.Status, Mitigation: clean(r.Mitigation, MaxHighlightRunes*3)}
		if r.OwnerID != nil {
			line.OwnerName = names[*r.OwnerID].Label()
		}
		f.Risks = append(f.Risks, line)
	}
	return nil
}

// financials takes the money snapshot. Treasury being down is written into the snapshot rather
// than failing the report.
func (s *Service) financials(ctx context.Context, tenantID, projectID uuid.UUID) *reportmodel.Financials {
	pf, err := s.fin.Project(ctx, tenantID, projectID)
	if err != nil {
		s.log.Warn("status report: financials unavailable", zap.String("project", projectID.String()), zap.Error(err))
		return &reportmodel.Financials{TreasuryError: "financials unavailable", Health: "none"}
	}
	e := pf.EVM
	out := &reportmodel.Financials{
		Currency: pf.Currency, BAC: e.BAC, AC: e.AC, EV: e.EV, PV: e.PV, EAC: e.EAC, ETC: e.ETC, VAC: e.VAC,
		CPI: e.CPI, SPI: e.SPI, PercentSpent: e.PercentSpent, Health: e.Health, HealthReason: e.HealthReason,
	}
	if pf.MoneyError != "" {
		out.TreasuryError = pf.MoneyError
	}
	if m := pf.Money; m != nil {
		out.Committed, out.Revenue, out.Margin, out.MarginPct = float64(m.Committed), float64(m.ActualRevenue), float64(m.Margin), m.MarginPct
	}
	return out
}

// Suggest proposes the RAG ratings from the filled figures:
//   - schedule: the schedule index (earned over planned work) at 0.95 or above is green, at 0.85
//     or above amber, below that red; a milestone past its date makes green amber; without
//     planned work an overdue task or milestone is amber, else green;
//   - cost: the earned value health (spend against the budget and the cost index), only with a
//     money snapshot and a budget, else not rated;
//   - scope: a scope change waiting for a decision is amber, else green;
//   - overall: the worst of the three.
func Suggest(k reportmodel.KPIs, fin *reportmodel.Financials) reportmodel.Suggestion {
	s := reportmodel.Suggestion{Reasons: map[string]string{}}
	switch {
	case k.ScheduleIndex != nil && *k.ScheduleIndex < 0.85:
		s.Schedule, s.Reasons["schedule"] = reportmodel.RAGRed, fmt.Sprintf("schedule index %.2f, well behind plan", *k.ScheduleIndex)
	case k.ScheduleIndex != nil && *k.ScheduleIndex < 0.95:
		s.Schedule, s.Reasons["schedule"] = reportmodel.RAGAmber, fmt.Sprintf("schedule index %.2f, behind plan", *k.ScheduleIndex)
	case k.MilestonesOverdue > 0:
		s.Schedule, s.Reasons["schedule"] = reportmodel.RAGAmber, fmt.Sprintf("%d %s past %s date", k.MilestonesOverdue,
			plural(k.MilestonesOverdue, "milestone", "milestones"), plural(k.MilestonesOverdue, "its", "their"))
	case k.ScheduleIndex == nil && k.TasksOverdue > 0:
		s.Schedule, s.Reasons["schedule"] = reportmodel.RAGAmber, fmt.Sprintf("%d overdue %s", k.TasksOverdue, plural(k.TasksOverdue, "task", "tasks"))
	default:
		s.Schedule, s.Reasons["schedule"] = reportmodel.RAGGreen, "on plan"
	}
	if fin != nil && fin.TreasuryError == "" && reportmodel.RAGRank(fin.Health) > 0 {
		s.Cost = fin.Health
		s.Reasons["cost"] = fin.HealthReason
		if s.Reasons["cost"] == "" {
			s.Reasons["cost"] = "within budget"
		}
	}
	if k.PendingScopeChanges > 0 {
		s.Scope, s.Reasons["scope"] = reportmodel.RAGAmber, fmt.Sprintf("%d scope %s waiting for a decision", k.PendingScopeChanges,
			plural(k.PendingScopeChanges, "change", "changes"))
	} else {
		s.Scope, s.Reasons["scope"] = reportmodel.RAGGreen, "no scope change waiting"
	}
	s.Overall = reportmodel.Worst(s.Schedule, s.Cost, s.Scope)
	return s
}

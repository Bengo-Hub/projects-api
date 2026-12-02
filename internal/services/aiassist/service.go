package aiassist

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entmilestone "github.com/bengobox/projects-service/internal/ent/milestone"
	"github.com/bengobox/projects-service/internal/ent/predicate"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	entrisk "github.com/bengobox/projects-service/internal/ent/projectrisk"
	enttask "github.com/bengobox/projects-service/internal/ent/task"
	enttender "github.com/bengobox/projects-service/internal/ent/tender"
	"github.com/bengobox/projects-service/internal/platform/vera"
	"github.com/bengobox/projects-service/internal/services/membership"
)

// statusDone is the task status of finished work (tasks.StatusDone).
const statusDone = "done"

// Deps are the service's collaborators. Answers and Usage may be nil.
type Deps struct {
	Client  *ent.Client
	Model   Model
	Wallet  Wallet
	Answers AnswerCache
	Usage   UsageStore
	// CreditsPerCall is the price of one answer (default 1).
	CreditsPerCall int64
}

// Service runs the AI features.
type Service struct {
	client         *ent.Client
	model          Model
	wallet         Wallet
	answers        AnswerCache
	usage          UsageStore
	creditsPerCall int64
	log            *zap.Logger
	now            func() time.Time
}

// NewService creates the service.
func NewService(d Deps, log *zap.Logger) *Service {
	price := d.CreditsPerCall
	if price <= 0 {
		price = 1
	}
	return &Service{client: d.Client, model: d.Model, wallet: d.Wallet, answers: d.Answers, usage: d.Usage,
		creditsPerCall: price, log: log.Named("aiassist"), now: time.Now}
}

// runTask runs one task on marketflow-ai and maps a failure to ErrUnavailable.
func (s *Service) runTask(ctx context.Context, tenantID uuid.UUID, key, instructions string, data map[string]any) (vera.TaskResult, error) {
	res, err := s.model.RunTask(ctx, vera.TaskInput{RunID: key, TenantID: tenantID, Instructions: instructions, Data: data})
	if err != nil {
		s.log.Warn("ai task failed", zap.String("run_id", key), zap.Error(err))
		return vera.TaskResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return res, nil
}

// project loads a project of the tenant the viewer may see. The handler has already applied
// membership scoping; this repeats it so the service is safe on its own.
func (s *Service) project(ctx context.Context, v Viewer, projectID uuid.UUID) (*ent.Project, error) {
	q := s.client.Project.Query().Where(entproject.ID(projectID), entproject.TenantID(v.TenantID))
	if v.VisibleTo != nil {
		q = q.Where(membership.Visible(*v.VisibleTo))
	}
	p, err := q.Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load project: %w", err)
	}
	return p, nil
}

func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

// projectData is what every feature tells the model about the project: no client, owner or money.
func projectData(p *ent.Project) map[string]any {
	return map[string]any{
		"name": capChars(p.Name, maxShortChars), "description": plain(p.Description, maxDescriptionChars),
		"status": p.Status, "start_date": day(p.StartDate), "end_date": day(p.EndDate),
	}
}

func hours(h *float64) any {
	if h == nil {
		return nil
	}
	return math.Round(*h*10) / 10
}

// ---- Task breakdown ----

// TaskBreakdown drafts tasks for a brief. Nothing is created.
func (s *Service) TaskBreakdown(ctx context.Context, v Viewer, projectID uuid.UUID, req TaskBreakdownRequest, requestKey string) (*TaskBreakdown, error) {
	brief := plain(req.Brief, maxBriefChars)
	if brief == "" {
		return nil, ValidationError{Msg: "brief is required"}
	}
	p, err := s.project(ctx, v, projectID)
	if err != nil {
		return nil, err
	}
	data := map[string]any{"project": projectData(p), "brief": brief}
	existing := s.client.Task.Query().Where(enttask.TenantID(v.TenantID), enttask.ProjectID(projectID))
	if req.ParentTaskID != nil {
		parent, err := s.client.Task.Query().Where(enttask.ID(*req.ParentTaskID), enttask.TenantID(v.TenantID), enttask.ProjectID(projectID)).
			Select(enttask.FieldTitle, enttask.FieldDescription).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("load parent task: %w", err)
		}
		data["parent_task"] = map[string]any{"title": capChars(parent.Title, maxShortChars), "description": plain(parent.Description, maxDescriptionChars)}
		existing = existing.Where(enttask.ParentID(*req.ParentTaskID))
	} else {
		existing = existing.Where(enttask.ParentIDIsNil())
	}
	titles, err := existing.Order(ent.Asc(enttask.FieldCreatedAt)).Limit(maxContextTasks).Select(enttask.FieldTitle).Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("existing tasks: %w", err)
	}
	for i, t := range titles {
		titles[i] = capChars(t, maxShortChars)
	}
	data["existing_tasks"] = titles

	out := &TaskBreakdown{Draft: Draft{IsDraft: true}, ProjectID: projectID, ParentTaskID: req.ParentTaskID, Tasks: []DraftTask{}}
	key := creditKey(FeatureTaskBreakdown, projectID.String(), v.UserID, requestKey)
	credits, err := s.metered(ctx, paidCall{Viewer: v, ProjectID: &projectID, Feature: FeatureTaskBreakdown, Key: key,
		Description: "Projects AI: task breakdown"}, out, func(ctx context.Context) (int, error) {
		res, err := s.runTask(ctx, v.TenantID, key, taskBreakdownInstructions, data)
		if err != nil {
			return 0, err
		}
		var ans struct {
			Tasks []struct {
				Title          string   `json:"title"`
				Description    string   `json:"description"`
				Priority       string   `json:"priority"`
				EstimatedHours *float64 `json:"estimated_hours"`
			} `json:"tasks"`
		}
		if !decodeAnswer(res.Answer, &ans) {
			return res.TotalTokens, fmt.Errorf("%w: the task list could not be read", ErrUnavailable)
		}
		for _, t := range ans.Tasks {
			title := outText(t.Title, maxOutTitleChars)
			if title == "" {
				continue
			}
			out.Tasks = append(out.Tasks, DraftTask{Title: title, Description: outText(t.Description, maxOutTextChars),
				Priority: priorityOr(t.Priority), EstimatedHours: cleanHours(t.EstimatedHours)})
			if len(out.Tasks) == maxDraftTasks {
				break
			}
		}
		if len(out.Tasks) == 0 {
			return res.TotalTokens, fmt.Errorf("%w: no task in the answer", ErrUnavailable)
		}
		out.Review = reviewOf(res)
		return res.TotalTokens, nil
	})
	if err != nil {
		return nil, err
	}
	out.Credits = credits
	return out, nil
}

var taskPriorities = []string{"low", "medium", "high", "critical"}

func priorityOr(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if slices.Contains(taskPriorities, p) {
		return p
	}
	return "medium"
}

// cleanHours keeps a positive estimate under the cap, rounded to a quarter hour.
func cleanHours(h *float64) *float64 {
	if h == nil || math.IsNaN(*h) || *h <= 0 || *h > maxEstimateHours {
		return nil
	}
	v := math.Round(*h*4) / 4
	if v == 0 {
		v = 0.25
	}
	return &v
}

// ---- Status summary ----

// StatusSummary drafts a status narrative for the period. Nothing is saved: the status report
// editor (or any caller) shows it for the person to edit.
func (s *Service) StatusSummary(ctx context.Context, v Viewer, projectID uuid.UUID, req StatusSummaryRequest, requestKey string) (*StatusSummary, error) {
	days := req.PeriodDays
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		return nil, ValidationError{Msg: "period_days must be 1 to 90"}
	}
	p, err := s.project(ctx, v, projectID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	from := now.AddDate(0, 0, -days)
	facts, err := s.projectFacts(ctx, v.TenantID, projectID, from, now)
	if err != nil {
		return nil, err
	}
	proj := projectData(p)
	if v.Financials && p.Budget > 0 {
		proj["budget"] = p.Budget
		proj["currency"] = p.Currency
	}
	data := map[string]any{"project": proj, "period": map[string]string{"from": day(from), "to": day(now)}, "facts": facts}

	out := &StatusSummary{Draft: Draft{IsDraft: true}, ProjectID: projectID, PeriodFrom: from, PeriodTo: now,
		Accomplishments: []string{}, NextSteps: []string{}, Issues: []string{}, IncludesFinancials: v.Financials && p.Budget > 0}
	key := creditKey(FeatureStatusSummary, projectID.String(), v.UserID, requestKey)
	credits, err := s.metered(ctx, paidCall{Viewer: v, ProjectID: &projectID, Feature: FeatureStatusSummary, Key: key,
		Description: "Projects AI: status summary"}, out, func(ctx context.Context) (int, error) {
		res, err := s.runTask(ctx, v.TenantID, key, statusSummaryInstructions, data)
		if err != nil {
			return 0, err
		}
		var ans struct {
			Health          string   `json:"health"`
			Summary         string   `json:"summary"`
			Accomplishments []string `json:"accomplishments"`
			NextSteps       []string `json:"next_steps"`
			Issues          []string `json:"issues"`
		}
		if !decodeAnswer(res.Answer, &ans) || strings.TrimSpace(ans.Summary) == "" {
			return res.TotalTokens, fmt.Errorf("%w: the summary could not be read", ErrUnavailable)
		}
		out.Health = healthOr(ans.Health)
		out.Summary = outText(ans.Summary, maxOutSummaryChars)
		out.Accomplishments = outList(ans.Accomplishments, maxListedItems)
		out.NextSteps = outList(ans.NextSteps, maxListedItems)
		out.Issues = outList(ans.Issues, maxListedItems)
		out.Review = reviewOf(res)
		return res.TotalTokens, nil
	})
	if err != nil {
		return nil, err
	}
	out.Credits = credits
	return out, nil
}

func healthOr(h string) string {
	switch h = strings.ToLower(strings.TrimSpace(h)); h {
	case "on_track", "at_risk", "off_track":
		return h
	}
	return "at_risk"
}

// taskCounts is one grouped row of a project's tasks.
type taskCounts struct {
	Total       int `json:"total"`
	Done        int `json:"done"`
	Overdue     int `json:"overdue"`
	Unassigned  int `json:"unassigned"`
	NoEstimate  int `json:"no_estimate"`
	DoneInRange int `json:"done_in_range"`
}

// projectFacts gathers the period's facts in a fixed number of queries, whatever the project size:
// task counts (one grouped query), the latest finished and the most overdue tasks, milestones due
// or missed, and the open risks by score.
func (s *Service) projectFacts(ctx context.Context, tenantID, projectID uuid.UUID, from, now time.Time) (map[string]any, error) {
	base := func() *ent.TaskQuery {
		return s.client.Task.Query().Where(enttask.TenantID(tenantID), enttask.ProjectID(projectID))
	}
	var c taskCounts
	var err error
	if c.Total, err = base().Count(ctx); err != nil {
		return nil, fmt.Errorf("task count: %w", err)
	}
	if c.Done, err = base().Where(enttask.Status(statusDone)).Count(ctx); err != nil {
		return nil, fmt.Errorf("done count: %w", err)
	}
	overdueQ := func() *ent.TaskQuery {
		return base().Where(enttask.StatusNEQ(statusDone), enttask.DueDateNotNil(), enttask.DueDateLT(now))
	}
	if c.Overdue, err = overdueQ().Count(ctx); err != nil {
		return nil, fmt.Errorf("overdue count: %w", err)
	}
	if c.Unassigned, err = base().Where(enttask.StatusNEQ(statusDone), enttask.Not(enttask.HasAssignees())).Count(ctx); err != nil {
		return nil, fmt.Errorf("unassigned count: %w", err)
	}
	if c.NoEstimate, err = base().Where(enttask.StatusNEQ(statusDone), enttask.EstimatedHoursIsNil()).Count(ctx); err != nil {
		return nil, fmt.Errorf("no estimate count: %w", err)
	}
	doneQ := func() *ent.TaskQuery {
		return base().Where(enttask.Status(statusDone), enttask.CompletedAtGTE(from))
	}
	if c.DoneInRange, err = doneQ().Count(ctx); err != nil {
		return nil, fmt.Errorf("done in range count: %w", err)
	}
	done, err := doneQ().Order(ent.Desc(enttask.FieldCompletedAt)).Limit(maxListedItems).
		Select(enttask.FieldTitle, enttask.FieldCompletedAt).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("finished tasks: %w", err)
	}
	overdue, err := overdueQ().Order(ent.Asc(enttask.FieldDueDate)).Limit(maxListedItems).
		Select(enttask.FieldTitle, enttask.FieldDueDate, enttask.FieldPriority).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("overdue tasks: %w", err)
	}
	upcoming, err := base().Where(enttask.StatusNEQ(statusDone), enttask.DueDateGTE(now), enttask.DueDateLT(now.AddDate(0, 0, 14))).
		Order(ent.Asc(enttask.FieldDueDate)).Limit(maxListedItems).
		Select(enttask.FieldTitle, enttask.FieldDueDate, enttask.FieldPriority).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("upcoming tasks: %w", err)
	}
	ms, err := s.client.Milestone.Query().
		Where(entmilestone.TenantID(tenantID), entmilestone.ProjectID(projectID), entmilestone.TargetDateNotNil(),
			entmilestone.Or(
				entmilestone.And(entmilestone.StatusNEQ("completed"), entmilestone.TargetDateLT(now.AddDate(0, 0, 30))),
				entmilestone.CompletedAtGTE(from),
			)).
		Order(ent.Asc(entmilestone.FieldTargetDate)).Limit(maxListedItems).
		Select(entmilestone.FieldName, entmilestone.FieldTargetDate, entmilestone.FieldStatus, entmilestone.FieldCompletedAt).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("milestones: %w", err)
	}
	risks, err := s.client.ProjectRisk.Query().
		Where(entrisk.TenantID(tenantID), entrisk.ProjectID(projectID), entrisk.StatusNotIn("closed", "mitigated")).
		Order(ent.Desc(entrisk.FieldScore)).Limit(5).
		Select(entrisk.FieldTitle, entrisk.FieldScore, entrisk.FieldMitigation).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("risks: %w", err)
	}
	return map[string]any{
		"tasks":           c,
		"finished":        taskLines(done, func(t *ent.Task) map[string]any { return map[string]any{"title": capChars(t.Title, maxShortChars), "completed": day(t.CompletedAt)} }),
		"overdue":         taskLines(overdue, func(t *ent.Task) map[string]any { return map[string]any{"title": capChars(t.Title, maxShortChars), "due": day(t.DueDate), "priority": t.Priority} }),
		"due_next_14days": taskLines(upcoming, func(t *ent.Task) map[string]any { return map[string]any{"title": capChars(t.Title, maxShortChars), "due": day(t.DueDate), "priority": t.Priority} }),
		"milestones":      milestoneLines(ms, now),
		"open_risks":      riskLines(risks),
	}, nil
}

func taskLines(ts []*ent.Task, f func(*ent.Task) map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(ts))
	for _, t := range ts {
		out = append(out, f(t))
	}
	return out
}

func milestoneLines(ms []*ent.Milestone, now time.Time) []map[string]any {
	out := make([]map[string]any, 0, len(ms))
	for _, m := range ms {
		state := m.Status
		if m.Status != "completed" && m.TargetDate.Before(now) {
			state = "missed"
		}
		out = append(out, map[string]any{"name": capChars(m.Name, maxShortChars), "target": day(m.TargetDate), "state": state, "completed": day(m.CompletedAt)})
	}
	return out
}

func riskLines(rs []*ent.ProjectRisk) []map[string]any {
	out := make([]map[string]any, 0, len(rs))
	for _, r := range rs {
		out = append(out, map[string]any{"title": capChars(r.Title, maxShortChars), "score": r.Score, "mitigation": plain(r.Mitigation, maxShortChars)})
	}
	return out
}

// ---- Risk suggestions ----

// RiskSuggestions drafts risks the register does not hold yet. Nothing is created.
func (s *Service) RiskSuggestions(ctx context.Context, v Viewer, projectID uuid.UUID, requestKey string) (*RiskSuggestions, error) {
	p, err := s.project(ctx, v, projectID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	facts, err := s.projectFacts(ctx, v.TenantID, projectID, now.AddDate(0, 0, -30), now)
	if err != nil {
		return nil, err
	}
	existing, err := s.client.ProjectRisk.Query().Where(entrisk.TenantID(v.TenantID), entrisk.ProjectID(projectID)).
		Order(ent.Desc(entrisk.FieldScore)).Limit(maxExistingRisks).Select(entrisk.FieldTitle).Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("existing risks: %w", err)
	}
	for i, t := range existing {
		existing[i] = capChars(t, maxShortChars)
	}
	data := map[string]any{"project": projectData(p), "today": day(now), "facts": facts, "risks_already_in_register": existing}

	out := &RiskSuggestions{Draft: Draft{IsDraft: true}, ProjectID: projectID, Risks: []DraftRisk{}}
	key := creditKey(FeatureRiskSuggestions, projectID.String(), v.UserID, requestKey)
	credits, err := s.metered(ctx, paidCall{Viewer: v, ProjectID: &projectID, Feature: FeatureRiskSuggestions, Key: key,
		Description: "Projects AI: risk suggestions"}, out, func(ctx context.Context) (int, error) {
		res, err := s.runTask(ctx, v.TenantID, key, riskSuggestionsInstructions, data)
		if err != nil {
			return 0, err
		}
		var ans struct {
			Risks []DraftRisk `json:"risks"`
		}
		if !decodeAnswer(res.Answer, &ans) {
			return res.TotalTokens, fmt.Errorf("%w: the risks could not be read", ErrUnavailable)
		}
		for _, r := range ans.Risks {
			title := outText(r.Title, maxOutTitleChars)
			if title == "" {
				continue
			}
			out.Risks = append(out.Risks, DraftRisk{Title: title, Description: outText(r.Description, maxOutTextChars),
				Category: categoryOr(r.Category), Likelihood: scale(r.Likelihood), Impact: scale(r.Impact),
				Mitigation: outText(r.Mitigation, maxOutTextChars)})
			if len(out.Risks) == maxDraftRisks {
				break
			}
		}
		if len(out.Risks) == 0 {
			return res.TotalTokens, fmt.Errorf("%w: no risk in the answer", ErrUnavailable)
		}
		out.Review = reviewOf(res)
		return res.TotalTokens, nil
	})
	if err != nil {
		return nil, err
	}
	out.Credits = credits
	return out, nil
}

var riskCategories = []string{"schedule", "scope", "resource", "budget", "quality", "client", "technical", "other"}

func categoryOr(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	if slices.Contains(riskCategories, c) {
		return c
	}
	return "other"
}

func scale(n int) int { return min(max(n, 1), 5) }

// ---- Effort estimates ----

// Estimates drafts effort for the named tasks of the project. Nothing is updated.
func (s *Service) Estimates(ctx context.Context, v Viewer, projectID uuid.UUID, req EstimatesRequest, requestKey string) (*Estimates, error) {
	ids := uniqueIDs(req.TaskIDs)
	if len(ids) == 0 || len(ids) > MaxEstimateTasks {
		return nil, ValidationError{Msg: fmt.Sprintf("task_ids must name 1 to %d tasks", MaxEstimateTasks)}
	}
	p, err := s.project(ctx, v, projectID)
	if err != nil {
		return nil, err
	}
	targets, err := s.client.Task.Query().
		Where(enttask.TenantID(v.TenantID), enttask.ProjectID(projectID), enttask.IDIn(ids...)).
		Select(enttask.FieldTitle, enttask.FieldDescription, enttask.FieldPriority, enttask.FieldEstimatedHours).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load tasks: %w", err)
	}
	if len(targets) != len(ids) {
		return nil, ErrNotFound
	}
	refs, err := s.client.Task.Query().
		Where(enttask.TenantID(v.TenantID), enttask.ProjectID(projectID), enttask.EstimatedHoursNotNil(), enttask.IDNotIn(ids...)).
		Order(ent.Desc(enttask.FieldUpdatedAt)).Limit(maxReferenceTasks).
		Select(enttask.FieldTitle, enttask.FieldStatus, enttask.FieldEstimatedHours).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("reference tasks: %w", err)
	}
	byID := make(map[uuid.UUID]*ent.Task, len(targets))
	taskData := make([]map[string]any, 0, len(targets))
	for _, t := range targets {
		byID[t.ID] = t
		taskData = append(taskData, map[string]any{"task_id": t.ID.String(), "title": capChars(t.Title, maxShortChars),
			"description": plain(t.Description, maxShortChars*2), "priority": t.Priority})
	}
	refData := make([]map[string]any, 0, len(refs))
	for _, t := range refs {
		refData = append(refData, map[string]any{"title": capChars(t.Title, maxShortChars), "status": t.Status, "estimated_hours": hours(t.EstimatedHours)})
	}
	data := map[string]any{"project": projectData(p), "tasks": taskData, "reference_tasks": refData}

	out := &Estimates{Draft: Draft{IsDraft: true}, ProjectID: projectID, Estimates: []Estimate{}}
	key := creditKey(FeatureEstimates, projectID.String(), v.UserID, requestKey)
	credits, err := s.metered(ctx, paidCall{Viewer: v, ProjectID: &projectID, Feature: FeatureEstimates, Key: key,
		Description: "Projects AI: effort estimates"}, out, func(ctx context.Context) (int, error) {
		res, err := s.runTask(ctx, v.TenantID, key, estimatesInstructions, data)
		if err != nil {
			return 0, err
		}
		var ans struct {
			Estimates []struct {
				TaskID         string   `json:"task_id"`
				EstimatedHours *float64 `json:"estimated_hours"`
				Confidence     string   `json:"confidence"`
				Reasoning      string   `json:"reasoning"`
			} `json:"estimates"`
		}
		if !decodeAnswer(res.Answer, &ans) {
			return res.TotalTokens, fmt.Errorf("%w: the estimates could not be read", ErrUnavailable)
		}
		seen := map[uuid.UUID]bool{}
		for _, e := range ans.Estimates {
			id, err := uuid.Parse(strings.TrimSpace(e.TaskID))
			t, ok := byID[id]
			h := cleanHours(e.EstimatedHours)
			if err != nil || !ok || seen[id] || h == nil {
				continue // only the tasks asked about, once each
			}
			seen[id] = true
			out.Estimates = append(out.Estimates, Estimate{TaskID: id, Title: t.Title, CurrentHours: t.EstimatedHours,
				EstimatedHours: *h, Confidence: confidenceOr(e.Confidence), Reasoning: outText(e.Reasoning, maxOutTextChars)})
		}
		if len(out.Estimates) == 0 {
			return res.TotalTokens, fmt.Errorf("%w: no estimate in the answer", ErrUnavailable)
		}
		out.Review = reviewOf(res)
		return res.TotalTokens, nil
	})
	if err != nil {
		return nil, err
	}
	out.Credits = credits
	return out, nil
}

func uniqueIDs(in []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(in))
	for _, id := range in {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func confidenceOr(c string) string {
	switch c = strings.ToLower(strings.TrimSpace(c)); c {
	case "low", "medium", "high":
		return c
	}
	return "low"
}

// ---- Smart search ----

// candidate is one project or tender the model may rank.
type candidate struct {
	ref, kind, title, status string
	id                       uuid.UUID
}

// searchWords are the query's words worth matching (four letters or more), at most eight.
func searchWords(q string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
	}) {
		if len([]rune(w)) >= 4 && !slices.Contains(out, w) {
			out = append(out, w)
		}
		if len(out) == 8 {
			break
		}
	}
	return out
}

// Search ranks the caller's projects (membership scoped) and, with tenders.view, the tenant's
// tenders against a plain-language question. Candidates are keyword matches first, then the most
// recently updated, at most maxSearchPerKind of each kind, in two queries per kind.
func (s *Service) Search(ctx context.Context, v Viewer, req SearchRequest, requestKey string) (*SearchResults, error) {
	query := plain(req.Query, maxQueryChars)
	if len([]rune(query)) < 3 {
		return nil, ValidationError{Msg: "query must be at least 3 characters"}
	}
	words := searchWords(query)
	var cands []candidate
	var items []map[string]any

	pq := func() *ent.ProjectQuery {
		q := s.client.Project.Query().Where(entproject.TenantID(v.TenantID))
		if v.VisibleTo != nil {
			q = q.Where(membership.Visible(*v.VisibleTo))
		}
		return q
	}
	projects, err := pickProjects(ctx, pq, words)
	if err != nil {
		return nil, err
	}
	for i, p := range projects {
		ref := fmt.Sprintf("p%d", i+1)
		cands = append(cands, candidate{ref: ref, kind: "project", id: p.ID, title: p.Name, status: p.Status})
		items = append(items, map[string]any{"ref": ref, "kind": "project", "title": capChars(p.Name, maxShortChars),
			"status": p.Status, "description": plain(p.Description, maxShortChars)})
	}
	if v.Tenders {
		tq := func() *ent.TenderQuery { return s.client.Tender.Query().Where(enttender.TenantID(v.TenantID)) }
		tenders, err := pickTenders(ctx, tq, words)
		if err != nil {
			return nil, err
		}
		for i, t := range tenders {
			ref := fmt.Sprintf("t%d", i+1)
			cands = append(cands, candidate{ref: ref, kind: "tender", id: t.ID, title: t.Title, status: t.Status})
			items = append(items, map[string]any{"ref": ref, "kind": "tender", "title": capChars(t.Title, maxShortChars),
				"client": capChars(t.ClientName, maxShortChars), "status": t.Status, "deadline": day(t.Deadline),
				"description": plain(t.Description, maxShortChars)})
		}
	}
	out := &SearchResults{Query: query, Results: []SearchResult{}, Review: Review{ReviewNotes: []string{}}}
	if len(cands) == 0 {
		return out, nil // nothing to rank, nothing spent
	}
	byRef := make(map[string]candidate, len(cands))
	for _, c := range cands {
		byRef[c.ref] = c
	}
	data := map[string]any{"question": query, "candidates": items}
	key := creditKey(FeatureSearch, "tenant", v.UserID, requestKey)
	credits, err := s.metered(ctx, paidCall{Viewer: v, Feature: FeatureSearch, Key: key,
		Description: "Projects AI: smart search"}, out, func(ctx context.Context) (int, error) {
		res, err := s.runTask(ctx, v.TenantID, key, searchInstructions, data)
		if err != nil {
			return 0, err
		}
		var ans struct {
			Results []struct {
				Ref    string `json:"ref"`
				Reason string `json:"reason"`
			} `json:"results"`
		}
		if !decodeAnswer(res.Answer, &ans) {
			return res.TotalTokens, fmt.Errorf("%w: the ranking could not be read", ErrUnavailable)
		}
		seen := map[string]bool{}
		for _, r := range ans.Results {
			c, ok := byRef[strings.TrimSpace(r.Ref)]
			if !ok || seen[c.ref] {
				continue // only candidates the caller may see, once each
			}
			seen[c.ref] = true
			out.Results = append(out.Results, SearchResult{Kind: c.kind, ID: c.id, Title: c.title, Status: c.status,
				Reason: outText(r.Reason, maxOutTextChars), Rank: len(out.Results) + 1})
			if len(out.Results) == maxSearchResults {
				break
			}
		}
		out.Review = reviewOf(res)
		return res.TotalTokens, nil
	})
	if err != nil {
		return nil, err
	}
	out.Credits = credits
	return out, nil
}

// pickProjects returns keyword matches first, then the most recently updated, without repeats.
func pickProjects(ctx context.Context, q func() *ent.ProjectQuery, words []string) ([]*ent.Project, error) {
	sel := []string{entproject.FieldID, entproject.FieldName, entproject.FieldStatus, entproject.FieldDescription}
	var out []*ent.Project
	if len(words) > 0 {
		preds := make([]predicate.Project, 0, len(words)*2)
		for _, w := range words {
			preds = append(preds, entproject.NameContainsFold(w), entproject.DescriptionContainsFold(w))
		}
		hits, err := q().Where(entproject.Or(preds...)).Order(ent.Desc(entproject.FieldUpdatedAt)).
			Limit(maxSearchPerKind).Select(sel...).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("search projects: %w", err)
		}
		out = hits
	}
	if len(out) < maxSearchPerKind {
		ids := make([]uuid.UUID, 0, len(out))
		for _, p := range out {
			ids = append(ids, p.ID)
		}
		rq := q()
		if len(ids) > 0 {
			rq = rq.Where(entproject.IDNotIn(ids...))
		}
		recent, err := rq.Order(ent.Desc(entproject.FieldUpdatedAt)).
			Limit(maxSearchPerKind - len(out)).Select(sel...).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("recent projects: %w", err)
		}
		out = append(out, recent...)
	}
	return out, nil
}

// pickTenders is pickProjects for tenders.
func pickTenders(ctx context.Context, q func() *ent.TenderQuery, words []string) ([]*ent.Tender, error) {
	sel := []string{enttender.FieldID, enttender.FieldTitle, enttender.FieldClientName, enttender.FieldStatus,
		enttender.FieldDeadline, enttender.FieldDescription}
	var out []*ent.Tender
	if len(words) > 0 {
		preds := make([]predicate.Tender, 0, len(words)*3)
		for _, w := range words {
			preds = append(preds, enttender.TitleContainsFold(w), enttender.ClientNameContainsFold(w), enttender.DescriptionContainsFold(w))
		}
		hits, err := q().Where(enttender.Or(preds...)).Order(ent.Desc(enttender.FieldUpdatedAt)).
			Limit(maxSearchPerKind).Select(sel...).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("search tenders: %w", err)
		}
		out = hits
	}
	if len(out) < maxSearchPerKind {
		ids := make([]uuid.UUID, 0, len(out))
		for _, t := range out {
			ids = append(ids, t.ID)
		}
		rq := q()
		if len(ids) > 0 {
			rq = rq.Where(enttender.IDNotIn(ids...))
		}
		recent, err := rq.Order(ent.Desc(enttender.FieldUpdatedAt)).
			Limit(maxSearchPerKind - len(out)).Select(sel...).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("recent tenders: %w", err)
		}
		out = append(out, recent...)
	}
	return out, nil
}

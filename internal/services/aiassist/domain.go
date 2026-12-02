// Package aiassist is the projects AI assistant (sprint 10): a task breakdown from a brief, a
// status summary draft, risk suggestions, effort estimates and smart search.
//
// Every model call runs in marketflow-ai (Vera); projects-api builds the instructions and sends only
// the fields a feature needs, from projects the caller may see. Every call is paid from the
// tenant's prepaid AI credits in subscriptions-api: checked before the model runs, spent once after
// a usable answer, under a key that makes a retry free. Every answer is a draft: nothing here
// writes a task, risk, estimate or report. The person accepts a draft through the ordinary create
// and update routes.
package aiassist

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/aicredits"
	"github.com/bengobox/projects-service/internal/platform/vera"
)

// Feature names one AI task. It is part of the credit key, the credit history line and the usage log.
type Feature string

const (
	FeatureTaskBreakdown   Feature = "task_breakdown"
	FeatureStatusSummary   Feature = "status_summary"
	FeatureRiskSuggestions Feature = "risk_suggestions"
	FeatureEstimates       Feature = "estimates"
	FeatureSearch          Feature = "search"
)

// Features lists every feature, for the usage totals.
var Features = []Feature{FeatureTaskBreakdown, FeatureStatusSummary, FeatureRiskSuggestions, FeatureEstimates, FeatureSearch}

var (
	// ErrCreditsExhausted is a refusal by the wallet: no credit left, no subscription or the AI
	// service not activated. The CreditError carries the wallet's reason.
	ErrCreditsExhausted = errors.New("aiassist: not enough AI credits")
	// ErrCreditsUnknown means the wallet could not be read, so the AI did not run (fail closed).
	ErrCreditsUnknown = errors.New("aiassist: AI credits could not be checked")
	// ErrUnavailable means marketflow-ai produced nothing usable; nothing was charged.
	ErrUnavailable = errors.New("aiassist: AI is unavailable")
	// ErrNotFound is a project or task that is not the caller's to see.
	ErrNotFound = errors.New("aiassist: not found")
	// ErrInFlight means another request with the same Idempotency-Key is still running.
	ErrInFlight = errors.New("aiassist: a request with this key is still running")
	// ErrKeyUsed means the Idempotency-Key was answered before and its answer has expired; a new
	// request needs a new key (so a reused key never buys a free model call).
	ErrKeyUsed = errors.New("aiassist: this request key was already used")
)

// ValidationError is a bad request (an empty brief, too many tasks).
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

// CreditError is a wallet refusal with subscriptions-api's reason.
type CreditError struct{ Reason string }

func (e *CreditError) Error() string { return "aiassist: AI credits refused: " + e.Reason }

// Unwrap lets errors.Is match ErrCreditsExhausted.
func (e *CreditError) Unwrap() error { return ErrCreditsExhausted }

// Model is marketflow-ai as projects-api uses it (vera.Client).
type Model interface {
	RunTask(ctx context.Context, in vera.TaskInput) (vera.TaskResult, error)
}

// Wallet is the prepaid AI credit wallet (aicredits.Client).
type Wallet interface {
	Check(ctx context.Context, tenantID uuid.UUID, units int64) (aicredits.Decision, error)
	Consume(ctx context.Context, tenantID uuid.UUID, units int64, key, description string) (aicredits.Decision, error)
}

// Viewer is who asks, and what their permissions let the model read.
type Viewer struct {
	TenantID uuid.UUID
	UserID   uuid.UUID
	// VisibleTo limits projects to the ones this user owns or belongs to (nil: every project).
	VisibleTo *uuid.UUID
	// Financials lets the project's budget into a status summary (projects.financials.view).
	Financials bool
	// Tenders lets tenders into smart search (projects.tenders.view).
	Tenders bool
}

// Credits is what one AI answer cost. Charged is 0 for an exempt tenant (the platform owner) and
// for a replayed request key.
type Credits struct {
	Charged  int64 `json:"charged"`
	Exempt   bool  `json:"exempt"`
	Replayed bool  `json:"replayed"`
}

// Review is marketflow-ai's own check of the answer: figure and commitment notes (advice, never a
// block) and whether the data carried an injection phrase.
type Review struct {
	ReviewNotes []string `json:"review_notes"`
	Tainted     bool     `json:"tainted"`
	// StoppedEarly means the answer may be partial (a token cap).
	StoppedEarly bool `json:"stopped_early"`
}

func reviewOf(res vera.TaskResult) Review {
	notes := res.ReviewNotes
	if notes == nil {
		notes = []string{}
	}
	return Review{ReviewNotes: notes, Tainted: res.Tainted, StoppedEarly: res.StoppedEarly}
}

// Draft marks every answer: nothing was saved, the person decides.
type Draft struct {
	// IsDraft is always true; the UI shows the answer for review and saves only what is accepted.
	IsDraft bool `json:"draft"`
}

// TaskBreakdownRequest is a brief to split into tasks, optionally under an existing task.
type TaskBreakdownRequest struct {
	Brief        string     `json:"brief"`
	ParentTaskID *uuid.UUID `json:"parent_task_id,omitempty"`
}

// DraftTask is one suggested task. Accepting it is an ordinary task create.
type DraftTask struct {
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	Priority       string   `json:"priority"`
	EstimatedHours *float64 `json:"estimated_hours"`
}

// TaskBreakdown is the draft task list.
type TaskBreakdown struct {
	Draft
	ProjectID    uuid.UUID   `json:"project_id"`
	ParentTaskID *uuid.UUID  `json:"parent_task_id"`
	Tasks        []DraftTask `json:"tasks"`
	Review
	Credits Credits `json:"credits"`
}

// StatusSummaryRequest is the period a summary covers (default 14 days, at most 90).
type StatusSummaryRequest struct {
	PeriodDays int `json:"period_days"`
}

// StatusSummary is a status narrative draft, shaped for a status report: an overall health, a
// summary paragraph, and lists the report editor can drop into its sections.
type StatusSummary struct {
	Draft
	ProjectID       uuid.UUID `json:"project_id"`
	PeriodFrom      time.Time `json:"period_from"`
	PeriodTo        time.Time `json:"period_to"`
	Health          string    `json:"health"`
	Summary         string    `json:"summary"`
	Accomplishments []string  `json:"accomplishments"`
	NextSteps       []string  `json:"next_steps"`
	Issues          []string  `json:"issues"`
	// IncludesFinancials says whether the budget was part of what the model read.
	IncludesFinancials bool `json:"includes_financials"`
	Review
	Credits Credits `json:"credits"`
}

// DraftRisk is one suggested risk. Accepting it is an ordinary risk create.
type DraftRisk struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Likelihood  int    `json:"likelihood"`
	Impact      int    `json:"impact"`
	Mitigation  string `json:"mitigation"`
}

// RiskSuggestions are the draft risks.
type RiskSuggestions struct {
	Draft
	ProjectID uuid.UUID   `json:"project_id"`
	Risks     []DraftRisk `json:"risks"`
	Review
	Credits Credits `json:"credits"`
}

// EstimatesRequest names the project's tasks to estimate (1 to MaxEstimateTasks).
type EstimatesRequest struct {
	TaskIDs []uuid.UUID `json:"task_ids"`
}

// Estimate is one suggested effort. Applying it is an ordinary task update.
type Estimate struct {
	TaskID         uuid.UUID `json:"task_id"`
	Title          string    `json:"title"`
	CurrentHours   *float64  `json:"current_hours"`
	EstimatedHours float64   `json:"estimated_hours"`
	Confidence     string    `json:"confidence"`
	Reasoning      string    `json:"reasoning"`
}

// Estimates are the draft efforts.
type Estimates struct {
	Draft
	ProjectID uuid.UUID  `json:"project_id"`
	Estimates []Estimate `json:"estimates"`
	Review
	Credits Credits `json:"credits"`
}

// SearchRequest is a plain-language question about the tenant's projects and tenders.
type SearchRequest struct {
	Query string `json:"query"`
}

// SearchResult is one ranked match the caller may open.
type SearchResult struct {
	Kind   string    `json:"kind"` // project or tender
	ID     uuid.UUID `json:"id"`
	Title  string    `json:"title"`
	Status string    `json:"status"`
	Reason string    `json:"reason"`
	Rank   int       `json:"rank"`
}

// SearchResults are the ranked matches, best first. With no candidate at all the list is empty and
// nothing is spent.
type SearchResults struct {
	Query   string         `json:"query"`
	Results []SearchResult `json:"results"`
	Review
	Credits Credits `json:"credits"`
}

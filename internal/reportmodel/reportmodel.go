// Package reportmodel holds the JSON shapes of a project status report (sprint 7) so the ent schema
// and the reports service share one definition. Every section is a snapshot taken when the report
// was filled: a published report reads the same however the project changes afterwards.
package reportmodel

import (
	"time"

	"github.com/google/uuid"
)

// RAG ratings. An empty rating means not rated.
const (
	RAGGreen = "green"
	RAGAmber = "amber"
	RAGRed   = "red"
)

// ValidRAG reports whether v is a rating or empty.
func ValidRAG(v string) bool {
	return v == "" || v == RAGGreen || v == RAGAmber || v == RAGRed
}

// RAGRank orders ratings from best to worst; an empty rating ranks below green.
func RAGRank(v string) int {
	switch v {
	case RAGGreen:
		return 1
	case RAGAmber:
		return 2
	case RAGRed:
		return 3
	}
	return 0
}

// Worst returns the worst of the ratings ("" when none is rated).
func Worst(ratings ...string) string {
	out := ""
	for _, r := range ratings {
		if RAGRank(r) > RAGRank(out) {
			out = r
		}
	}
	return out
}

// RiskLine is one risk as the report shows it: the risk register's top open items when the report
// was filled, which the project manager may trim or annotate before publishing.
type RiskLine struct {
	RiskID     *uuid.UUID `json:"risk_id,omitempty"`
	Title      string     `json:"title"`
	Likelihood int        `json:"likelihood"`
	Impact     int        `json:"impact"`
	Score      int        `json:"score"`
	Status     string     `json:"status"`
	OwnerName  string     `json:"owner_name,omitempty"`
	Mitigation string     `json:"mitigation,omitempty"`
}

// MilestoneLine is one milestone due in or soon after the period.
type MilestoneLine struct {
	MilestoneID uuid.UUID  `json:"milestone_id"`
	Name        string     `json:"name"`
	TargetDate  *time.Time `json:"target_date,omitempty"`
	Status      string     `json:"status"`
	// Overdue is a milestone past its date and not completed or approved when the report was filled.
	Overdue bool `json:"overdue"`
}

// KPIs are the delivery figures of the project when the report was filled. None of them is money:
// the schedule index is the ratio of earned to planned work, weighted by estimate, so a reader
// without financial access may see it.
type KPIs struct {
	TasksTotal             int      `json:"tasks_total"`
	TasksDone              int      `json:"tasks_done"`
	TasksOverdue           int      `json:"tasks_overdue"`
	TasksCompletedInPeriod int      `json:"tasks_completed_in_period"`
	PercentComplete        float64  `json:"percent_complete"`
	PercentPlanned         float64  `json:"percent_planned"`
	ScheduleIndex          *float64 `json:"schedule_index,omitempty"`
	MilestonesTotal        int      `json:"milestones_total"`
	MilestonesDone         int      `json:"milestones_done"`
	MilestonesOverdue      int      `json:"milestones_overdue"`
	OpenRisks              int      `json:"open_risks"`
	HighRisks              int      `json:"high_risks"`
	PendingChanges         int      `json:"pending_change_requests"`
	PendingScopeChanges    int      `json:"pending_scope_changes"`
}

// Financials is the money snapshot (earned value and treasury's figures). It is taken only for a
// filler who may see project financials, shown only to a reader who may, and reaches a client only
// when the project manager ticked include financials while sharing.
type Financials struct {
	Currency      string  `json:"currency"`
	BAC           float64 `json:"bac"`
	AC            float64 `json:"ac"`
	EV            float64 `json:"ev"`
	PV            float64 `json:"pv"`
	EAC           float64 `json:"eac"`
	ETC           float64 `json:"etc"`
	VAC           float64 `json:"vac"`
	CPI           float64 `json:"cpi"`
	SPI           float64 `json:"spi"`
	PercentSpent  float64 `json:"percent_spent"`
	Committed     float64 `json:"committed"`
	Revenue       float64 `json:"revenue"`
	Margin        float64 `json:"margin"`
	MarginPct     float64 `json:"margin_pct"`
	Health        string  `json:"health"`
	HealthReason  string  `json:"health_reason,omitempty"`
	TreasuryError string  `json:"treasury_error,omitempty"`
}

// Suggestion is the RAG the auto-fill proposed, with the reason for each, kept beside the ratings
// the project manager chose.
type Suggestion struct {
	Overall  string            `json:"overall"`
	Schedule string            `json:"schedule"`
	Cost     string            `json:"cost"`
	Scope    string            `json:"scope"`
	Reasons  map[string]string `json:"reasons,omitempty"`
}

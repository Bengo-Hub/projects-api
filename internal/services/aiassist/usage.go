package aiassist

import (
	"context"
	"fmt"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entaiusage "github.com/bengobox/projects-service/internal/ent/aiusage"
)

// UsageStore keeps the usage log.
type UsageStore interface {
	Record(ctx context.Context, in UsageInput) error
}

// UsageInput is one usage row.
type UsageInput struct {
	TenantID       uuid.UUID
	UserID         uuid.UUID
	ProjectID      *uuid.UUID
	Feature        Feature
	Status         string
	Reason         string
	CreditKey      string
	CreditsCharged int64
	Exempt         bool
	Replayed       bool
	TotalTokens    int
}

type usageRow struct {
	Status  string
	Reason  string
	Tokens  int
	Credits Credits
}

// logUsage writes one usage row. The log is best effort: a failed write is logged and never
// changes the answer, because the credits themselves are kept by subscriptions-api.
func (s *Service) logUsage(ctx context.Context, c paidCall, row usageRow) {
	if s.usage == nil {
		return
	}
	err := s.usage.Record(context.WithoutCancel(ctx), UsageInput{
		TenantID: c.Viewer.TenantID, UserID: c.Viewer.UserID, ProjectID: c.ProjectID, Feature: c.Feature,
		Status: row.Status, Reason: row.Reason, CreditKey: c.Key, CreditsCharged: row.Credits.Charged,
		Exempt: row.Credits.Exempt, Replayed: row.Credits.Replayed, TotalTokens: row.Tokens,
	})
	if err != nil {
		s.log.Warn("ai usage log write failed", zap.String("feature", string(c.Feature)), zap.Error(err))
	}
}

// EntUsage is the usage log in Postgres (ai_usages).
type EntUsage struct{ client *ent.Client }

// NewEntUsage returns the Postgres usage log.
func NewEntUsage(client *ent.Client) *EntUsage { return &EntUsage{client: client} }

// Record inserts one row.
func (u *EntUsage) Record(ctx context.Context, in UsageInput) error {
	c := u.client.AIUsage.Create().
		SetTenantID(in.TenantID).SetFeature(string(in.Feature)).SetStatus(in.Status).
		SetCreditKey(in.CreditKey).SetCreditsCharged(in.CreditsCharged).SetExempt(in.Exempt).
		SetReplayed(in.Replayed).SetTotalTokens(in.TotalTokens)
	if in.UserID != uuid.Nil {
		c.SetUserID(in.UserID)
	}
	if in.ProjectID != nil {
		c.SetProjectID(*in.ProjectID)
	}
	if in.Reason != "" {
		c.SetReason(in.Reason)
	}
	return c.Exec(ctx)
}

// UsageFilter pages the tenant's usage, newest first.
type UsageFilter struct {
	Since  time.Time
	Limit  int
	Offset int
}

// FeatureTotal is one feature's totals in the period.
type FeatureTotal struct {
	Feature     string `json:"feature"`
	Calls       int    `json:"calls"`
	Completed   int    `json:"completed"`
	Credits     int64  `json:"credits"`
	TotalTokens int64  `json:"total_tokens"`
}

// UsageEntry is one usage row as the usage page shows it.
type UsageEntry struct {
	ID             uuid.UUID  `json:"id"`
	UserID         *uuid.UUID `json:"user_id"`
	ProjectID      *uuid.UUID `json:"project_id"`
	Feature        string     `json:"feature"`
	Status         string     `json:"status"`
	Reason         string     `json:"reason,omitempty"`
	CreditsCharged int64      `json:"credits_charged"`
	Exempt         bool       `json:"exempt"`
	TotalTokens    int        `json:"total_tokens"`
	CreatedAt      time.Time  `json:"created_at"`
}

// UsageReport is the tenant's AI usage since a date: per-feature totals and one page of rows.
type UsageReport struct {
	Since  time.Time      `json:"since"`
	Totals []FeatureTotal `json:"totals"`
	Items  []UsageEntry   `json:"items"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// Report reads the tenant's usage: one grouped query for the totals, one count and one page.
func (u *EntUsage) Report(ctx context.Context, tenantID uuid.UUID, f UsageFilter) (*UsageReport, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	base := u.client.AIUsage.Query().Where(entaiusage.TenantID(tenantID), entaiusage.CreatedAtGTE(f.Since))
	var rows []struct {
		Feature   string `json:"feature"`
		Calls     int    `json:"calls"`
		Completed int    `json:"completed"`
		Credits   int64  `json:"credits"`
		Tokens    int64  `json:"tokens"`
	}
	err := base.Clone().GroupBy(entaiusage.FieldFeature).Aggregate(
		func(s *sql.Selector) string { return sql.As(sql.Count("*"), "calls") },
		func(s *sql.Selector) string {
			return sql.As("COUNT(*) FILTER (WHERE "+s.C(entaiusage.FieldStatus)+" = 'completed')", "completed")
		},
		func(s *sql.Selector) string {
			return sql.As("COALESCE(SUM("+s.C(entaiusage.FieldCreditsCharged)+"), 0)::bigint", "credits")
		},
		func(s *sql.Selector) string {
			return sql.As("COALESCE(SUM("+s.C(entaiusage.FieldTotalTokens)+"), 0)::bigint", "tokens")
		},
	).Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("ai usage totals: %w", err)
	}
	totals := make([]FeatureTotal, 0, len(rows))
	for _, r := range rows {
		totals = append(totals, FeatureTotal{Feature: r.Feature, Calls: r.Calls, Completed: r.Completed, Credits: r.Credits, TotalTokens: r.Tokens})
	}
	total, err := base.Clone().Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("ai usage count: %w", err)
	}
	items, err := base.Order(ent.Desc(entaiusage.FieldCreatedAt), ent.Desc(entaiusage.FieldID)).
		Offset(f.Offset).Limit(f.Limit).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("ai usage page: %w", err)
	}
	out := &UsageReport{Since: f.Since, Totals: totals, Items: make([]UsageEntry, 0, len(items)), Total: total, Limit: f.Limit, Offset: f.Offset}
	for _, it := range items {
		out.Items = append(out.Items, UsageEntry{ID: it.ID, UserID: it.UserID, ProjectID: it.ProjectID, Feature: it.Feature,
			Status: it.Status, Reason: it.Reason, CreditsCharged: it.CreditsCharged, Exempt: it.Exempt,
			TotalTokens: it.TotalTokens, CreatedAt: it.CreatedAt})
	}
	return out, nil
}

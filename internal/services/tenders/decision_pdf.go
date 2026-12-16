package tenders

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/people"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// goDecision is metadata.go_decision as Decide stores it.
type goDecision struct {
	Scored
	Decision    string    `json:"decision"`
	Comment     string    `json:"comment"`
	DecidedBy   uuid.UUID `json:"decided_by"`
	DecidedAt   time.Time `json:"decided_at"`
	Evaluations struct {
		Count        int     `json:"count"`
		AverageScore float64 `json:"average_score"`
	} `json:"evaluations"`
}

// DecisionDoc is what the go/no-go PDF shows.
type DecisionDoc struct {
	Tender      *ent.Tender
	Decision    goDecision
	DeciderName string
	// Signature is the decider's PNG, held in memory for one render; nil prints a blank line.
	Signature []byte
}

// DecisionDocument loads a tender's current go/no-go decision for its PDF. A tender nobody decided
// on yet is a state error.
func (s *Service) DecisionDocument(ctx context.Context, tenantID, tenderID uuid.UUID) (DecisionDoc, error) {
	t, err := s.GetTender(ctx, tenantID, tenderID)
	if err != nil {
		return DecisionDoc{}, err
	}
	raw, ok := t.Metadata[MetaGoDecision].(map[string]any)
	if !ok {
		return DecisionDoc{}, stateErr("tender_not_decided", "this tender has no go/no-go decision yet")
	}
	doc := DecisionDoc{Tender: t}
	b, err := json.Marshal(raw)
	if err == nil {
		err = json.Unmarshal(b, &doc.Decision)
	}
	if err != nil {
		return DecisionDoc{}, fmt.Errorf("read go/no-go decision: %w", err)
	}
	by := doc.Decision.DecidedBy
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, []uuid.UUID{by})
	if err != nil {
		return DecisionDoc{}, err
	}
	doc.DeciderName = names[by].Label()
	doc.Signature = signoff.Image(ctx, s.sigs, tenantID, by, signatures.FromMetadata(raw))
	return doc, nil
}

// decisionWords are the go/no-go codes as printed.
var decisionWords = map[string]string{RecommendGo: "Go", RecommendReview: "Review", RecommendNoGo: "No go"}

// BuildDecisionPDF maps a go/no-go decision to the shared report model: the decision, the scored
// criteria behind it, and the decider's signature.
func BuildDecisionPDF(d DecisionDoc, tenantName, primaryColor string) *reports.Report {
	t, g := d.Tender, d.Decision
	r := &reports.Report{
		Title:        "Go/no-go decision: " + t.Title,
		Subtitle:     t.Number,
		TenantName:   tenantName,
		PrimaryColor: primaryColor,
		GeneratedAt:  time.Now().UTC(),
		Meta:         [][2]string{{"Tender", t.Number}, {"Decision", decisionWords[g.Decision]}},
		Footer:       "Tender " + t.Number,
	}
	pairs := []reports.KV{
		{Label: "Decision", Value: decisionWords[g.Decision], Bold: true},
		{Label: "Recommendation", Value: decisionWords[g.Recommendation]},
		{Label: "Weighted score", Value: fmt.Sprintf("%.1f out of 100", g.WeightedScore)},
		{Label: "Threshold for go", Value: num(g.Threshold)},
		{Label: "Decided by", Value: d.DeciderName},
		{Label: "Decided on", Value: reports.Date(g.DecidedAt)},
	}
	if g.Evaluations.Count > 0 {
		pairs = append(pairs, reports.KV{Label: "Committee evaluations",
			Value: fmt.Sprintf("%d, average score %s", g.Evaluations.Count, num(g.Evaluations.AverageScore))})
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Decision", Pairs: pairs})
	if paras := signoff.Paragraphs(g.Comment); len(paras) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Reason", Paragraphs: paras})
	}
	criteria := make([]reports.KV, 0, len(g.Criteria))
	for _, c := range g.Criteria {
		v := fmt.Sprintf("%s of %d, weight %s", num(c.Score), MaxCriterionScore, num(c.Weight))
		if c.Note != "" {
			v += ". " + c.Note
		}
		criteria = append(criteria, reports.KV{Label: c.Label, Value: v})
	}
	r.Sections = append(r.Sections,
		reports.Section{Kind: reports.SectionKeyValue, Title: "Scored criteria", Pairs: criteria, Note: defaultCriteriaNote},
		reports.Section{Kind: reports.SectionSignature, Title: "Sign-off", Signatures: []reports.Signature{{
			Role: "Decided by", Name: d.DeciderName, DateLabel: "Date", Image: d.Signature,
			Note: "Decided in the app on " + reports.Date(g.DecidedAt),
		}}})
	return r
}

// num prints a score or weight without trailing zeros.
func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

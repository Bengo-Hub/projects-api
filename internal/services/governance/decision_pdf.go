package governance

import (
	"context"
	"fmt"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	"github.com/bengobox/projects-service/internal/govmodel"
	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// WithSignatures makes every approval of a logged decision keep the approver's signature: a fixed
// private copy in object storage, its key and version on their approval.
func (s *Service) WithSignatures(sigs signoff.Signatures) *Service {
	s.sigs = sigs
	return s
}

// approvalCopy reads the signature copy recorded on an approval.
func approvalCopy(a govmodel.Approval) signatures.Copy {
	return signatures.Copy{Version: a.SignatureVersion, Key: a.SignatureKey, Unsigned: a.SignatureUnsigned}
}

// DecisionDoc is what the decision PDF shows.
type DecisionDoc struct {
	Decision
	ProjectName string
	// Signatures are the approvers' PNGs by user id, held in memory for one render. An approver
	// without one gets a blank line.
	Signatures map[uuid.UUID][]byte
}

// DecisionDocument loads a logged decision for its PDF.
func (s *Service) DecisionDocument(ctx context.Context, tenantID, projectID, id uuid.UUID) (DecisionDoc, error) {
	d, err := s.GetDecision(ctx, tenantID, projectID, id)
	if err != nil {
		return DecisionDoc{}, err
	}
	p, err := s.client.Project.Query().Where(entproject.ID(projectID), entproject.TenantID(tenantID)).Only(ctx)
	if ent.IsNotFound(err) {
		return DecisionDoc{}, ErrNotFound
	}
	if err != nil {
		return DecisionDoc{}, fmt.Errorf("load project: %w", err)
	}
	doc := DecisionDoc{Decision: d, ProjectName: p.Name, Signatures: map[uuid.UUID][]byte{}}
	for _, a := range d.Approvals {
		if a.Decision == "approve" {
			doc.Signatures[a.UserID] = signoff.Image(ctx, s.sigs, tenantID, a.UserID, approvalCopy(a))
		}
	}
	return doc, nil
}

// BuildDecisionPDF maps a logged decision to the shared report model: what was decided and why,
// each approver's answer, and one signature line per approver who has not rejected it.
func BuildDecisionPDF(d DecisionDoc, tenantName, primaryColor string) *reports.Report {
	number := fmt.Sprintf("Decision %d", d.Number)
	name := func(id uuid.UUID) string { return d.People[id.String()] }
	r := &reports.Report{
		Title:        number + ": " + d.Title,
		Subtitle:     d.ProjectName,
		TenantName:   tenantName,
		PrimaryColor: primaryColor,
		GeneratedAt:  time.Now().UTC(),
		Meta:         [][2]string{{"Project", d.ProjectName}, {"Status", signoff.Label(d.Status)}},
		Footer:       number + " of " + d.ProjectName,
	}
	pairs := []reports.KV{
		{Label: "Status", Value: signoff.Label(d.Status), Bold: true},
		{Label: "Proposed by", Value: name(d.ProposedBy)},
		{Label: "Logged on", Value: reports.Date(d.CreatedAt)},
	}
	if d.Impact != "" {
		pairs = append(pairs, reports.KV{Label: "Affects", Value: signoff.Label(d.Impact)})
	}
	if d.DecidedAt != nil {
		pairs = append(pairs, reports.KV{Label: "Decided on", Value: reports.Date(*d.DecidedAt)})
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Summary", Pairs: pairs})
	for _, part := range []struct{ title, text string }{
		{"Context", d.Context}, {"Decision", d.ProjectDecision.Decision}, {"Rationale", d.Rationale},
	} {
		if paras := signoff.Paragraphs(part.text); len(paras) > 0 {
			r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: part.title, Paragraphs: paras})
		}
	}
	if len(d.ApproverIds) == 0 {
		return r
	}

	answers := map[uuid.UUID]govmodel.Approval{}
	for _, a := range d.Approvals {
		answers[a.UserID] = a
	}
	var rows []reports.KV
	var sigs []reports.Signature
	for _, id := range d.ApproverIds {
		a, answered := answers[id]
		line := reports.Signature{Role: "Approver", Name: name(id), DateLabel: "Date"}
		switch {
		case !answered:
			rows = append(rows, reports.KV{Label: name(id), Value: "No answer yet"})
		case a.Decision == "approve":
			rows = append(rows, reports.KV{Label: name(id), Value: withComment("Approved on "+reports.Date(a.At), a.Comment)})
			line.Role, line.Image = "Approved by", d.Signatures[id]
			line.Note = "Approved in the app on " + reports.Date(a.At)
		default:
			rows = append(rows, reports.KV{Label: name(id), Value: withComment("Rejected on "+reports.Date(a.At), a.Comment)})
			continue
		}
		sigs = append(sigs, line)
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Approvers", Pairs: rows})
	if len(sigs) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionSignature, Title: "Sign-off", Signatures: sigs})
	}
	return r
}

func withComment(s, comment string) string {
	for _, p := range signoff.Paragraphs(comment) {
		s += ". " + p
	}
	return s
}

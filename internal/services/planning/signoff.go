package planning

import (
	"context"
	"fmt"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// WithSignatures makes every change request approval keep the approver's signature: a fixed
// private copy in object storage, its key and version in the request's metadata next to
// decided_by. The change request PDF prints it.
func (s *Service) WithSignatures(sigs signoff.Signatures) *Service {
	s.sigs = sigs
	return s
}

// ChangeRequestDoc is what the change request PDF shows.
type ChangeRequestDoc struct {
	ChangeRequest
	ProjectName string
	// ApproverSignature is the approver's PNG, held in memory for one render: the fixed copy kept
	// at approval, or their current signature for a request approved before copies existed. nil
	// prints a blank line.
	ApproverSignature []byte
}

// ChangeRequestDocument loads a change request for its PDF.
func (s *Service) ChangeRequestDocument(ctx context.Context, tenantID, projectID, id uuid.UUID) (ChangeRequestDoc, error) {
	cr, err := s.GetChangeRequest(ctx, tenantID, projectID, id)
	if err != nil {
		return ChangeRequestDoc{}, err
	}
	p, err := s.project(ctx, s.client.Project, tenantID, projectID)
	if err != nil {
		return ChangeRequestDoc{}, err
	}
	doc := ChangeRequestDoc{ChangeRequest: cr, ProjectName: p.Name}
	if cr.Status == CRApproved && cr.DecidedBy != nil {
		doc.ApproverSignature = signoff.Image(ctx, s.sigs, tenantID, *cr.DecidedBy, signatures.FromMetadata(cr.Metadata))
	}
	return doc, nil
}

// RenderChangeRequestPDF renders the change request as an A4 PDF through the shared reports module
// and returns it with its SHA-256.
func RenderChangeRequestPDF(d ChangeRequestDoc, tenantName, primaryColor string) ([]byte, string, error) {
	return signoff.Render(BuildChangeRequestPDF(d, tenantName, primaryColor), "change request")
}

// BuildChangeRequestPDF maps a change request to the shared report model: the request, the
// decision, and a sign-off block with the approver's signature above their line.
func BuildChangeRequestPDF(d ChangeRequestDoc, tenantName, primaryColor string) *reports.Report {
	cr := d.ChangeRequest
	r := &reports.Report{
		Title:        "Change request: " + cr.Title,
		Subtitle:     d.ProjectName,
		TenantName:   tenantName,
		PrimaryColor: primaryColor,
		GeneratedAt:  time.Now().UTC(),
		Meta: [][2]string{
			{"Project", d.ProjectName},
			{"Status", cr.Status},
		},
		Footer: "Change request " + cr.ID.String(),
	}
	shifts, _ := cr.Metadata[crMetaShifts].([]any)
	_, hasBudget := cr.Metadata[crMetaBudget]
	budgetID, _ := cr.Metadata[crMetaBudgetID].(string)
	budget := "No"
	if hasBudget || budgetID != "" {
		budget = "Yes, sent to treasury for its own budget approval"
	}
	pairs := []reports.KV{
		{Label: "Kind", Value: cr.Kind},
		{Label: "Raised by", Value: cr.RequestedByName},
		{Label: "Raised on", Value: reports.Date(cr.CreatedAt)},
		{Label: "Task date changes", Value: fmt.Sprint(len(shifts))},
		{Label: "Budget change", Value: budget},
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Request", Pairs: pairs})
	if paras := signoff.Paragraphs(cr.Description); len(paras) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Description", Paragraphs: paras})
	}

	if cr.DecidedBy != nil {
		decided := []reports.KV{{Label: "Decision", Value: cr.Status, Bold: true}, {Label: "Decided by", Value: cr.DecidedByName}}
		if cr.DecidedAt != nil {
			decided = append(decided, reports.KV{Label: "Decided on", Value: reports.Date(*cr.DecidedAt)})
		}
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Decision", Pairs: decided})
		if paras := signoff.Paragraphs(cr.DecisionComment); len(paras) > 0 {
			r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Decision comment", Paragraphs: paras})
		}
	}

	approver := reports.Signature{Role: "Approved by", DateLabel: "Date"}
	if cr.Status == CRApproved {
		approver.Name = cr.DecidedByName
		approver.Image = d.ApproverSignature
		if cr.DecidedAt != nil {
			approver.Note = "Approved in the app on " + reports.Date(*cr.DecidedAt)
		}
	}
	r.Sections = append(r.Sections, reports.Section{
		Kind: reports.SectionSignature, Title: "Sign-off",
		Signatures: []reports.Signature{{Role: "Raised by", Name: cr.RequestedByName, DateLabel: "Date"}, approver},
	})
	return r
}

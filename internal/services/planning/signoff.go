package planning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/signatures"
)

// Signatures keeps an approver's saved signature at sign-off and answers the image to print for a
// record (platform/signatures.Service, which is valid as a nil pointer).
type Signatures interface {
	Capture(ctx context.Context, tenantID, userID uuid.UUID) signatures.Copy
	ForRecord(ctx context.Context, tenantID, userID uuid.UUID, c signatures.Copy) []byte
}

// WithSignatures makes every change request approval keep the approver's signature: a fixed
// private copy in object storage, its key and version in the request's metadata next to
// decided_by. The change request PDF prints it.
func (s *Service) WithSignatures(sigs Signatures) *Service {
	s.sigs = sigs
	return s
}

// captureSignature is the approver's signature copy for an approval, or an empty Copy (a
// rejection, no service, no user, none saved).
func (s *Service) captureSignature(ctx context.Context, tenantID, userID uuid.UUID, approve bool) signatures.Copy {
	if !approve || s.sigs == nil || userID == uuid.Nil {
		return signatures.Copy{}
	}
	return s.sigs.Capture(ctx, tenantID, userID)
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
	if cr.Status == CRApproved && cr.DecidedBy != nil && s.sigs != nil {
		doc.ApproverSignature = s.sigs.ForRecord(ctx, tenantID, *cr.DecidedBy, signatures.FromMetadata(cr.Metadata))
	}
	return doc, nil
}

// RenderChangeRequestPDF renders the change request as an A4 PDF through the shared reports module
// and returns it with its SHA-256.
func RenderChangeRequestPDF(d ChangeRequestDoc, tenantName, primaryColor string) ([]byte, string, error) {
	pdf, _, err := reports.Generate(BuildChangeRequestPDF(d, tenantName, primaryColor), reports.FormatPDF)
	if err != nil {
		return nil, "", fmt.Errorf("render change request: %w", err)
	}
	sum := sha256.Sum256(pdf)
	return pdf, hex.EncodeToString(sum[:]), nil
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
	if paras := plainParagraphs(cr.Description); len(paras) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Description", Paragraphs: paras})
	}

	if cr.DecidedBy != nil {
		decided := []reports.KV{{Label: "Decision", Value: cr.Status, Bold: true}, {Label: "Decided by", Value: cr.DecidedByName}}
		if cr.DecidedAt != nil {
			decided = append(decided, reports.KV{Label: "Decided on", Value: reports.Date(*cr.DecidedAt)})
		}
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionKeyValue, Title: "Decision", Pairs: decided})
		if paras := plainParagraphs(cr.DecisionComment); len(paras) > 0 {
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

// plainParagraphs turns stored text (plain or sanitised rich text) into plain paragraphs.
func plainParagraphs(s string) []string {
	if richtext.IsHTML(s) {
		s = richtext.PlainText(s)
	}
	out := []string{}
	for _, p := range strings.Split(s, "\n") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

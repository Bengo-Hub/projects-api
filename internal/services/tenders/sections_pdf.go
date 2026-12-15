package tenders

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/people"
)

// SectionsDoc is what the bid sections PDF shows.
type SectionsDoc struct {
	Tender   *ent.Tender
	Sections []Section
	Summary  SectionSummary
	// ReviewedBy names who reviewed each section (Section.ReviewerName is who it was assigned to;
	// a tender manager may have reviewed it instead).
	ReviewedBy map[uuid.UUID]string
	SignOffs   []SectionSignOff
}

// SectionSignOff is one reviewer's approvals made with the same signature.
type SectionSignOff struct {
	Reviewer string
	Sections []int // section numbers as printed, in order
	Last     time.Time
	// Signature is the PNG, held in memory for one render; nil prints a blank line.
	Signature []byte
}

// SectionsDocument loads a tender's sections for their PDF. Each approved section prints the
// signature its reviewer approved with. Approvals by one reviewer with the same signature share a
// line, so a bid with many sections reads each stored copy once.
func (s *Service) SectionsDocument(ctx context.Context, tenantID, tenderID uuid.UUID) (SectionsDoc, error) {
	t, err := s.GetTender(ctx, tenantID, tenderID)
	if err != nil {
		return SectionsDoc{}, err
	}
	items, summary, err := s.ListSections(ctx, tenantID, tenderID)
	if err != nil {
		return SectionsDoc{}, err
	}
	doc := SectionsDoc{Tender: t, Sections: items, Summary: summary, ReviewedBy: map[uuid.UUID]string{}}
	ids := make([]uuid.UUID, 0, len(items))
	for _, sec := range items {
		if sec.ReviewedBy != nil {
			ids = append(ids, *sec.ReviewedBy)
		}
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, ids)
	if err != nil {
		return SectionsDoc{}, err
	}
	for _, id := range ids {
		doc.ReviewedBy[id] = names[id].Label()
	}

	type signer struct {
		user uuid.UUID
		sig  signatures.Copy
	}
	at := map[signer]int{}
	for i, sec := range items {
		if sec.Status != SectionApproved || sec.ReviewedBy == nil {
			continue
		}
		k := signer{user: *sec.ReviewedBy, sig: signatures.FromMetadata(sec.Metadata)}
		n, ok := at[k]
		if !ok {
			so := SectionSignOff{Reviewer: doc.ReviewedBy[k.user]}
			if s.sigs != nil {
				so.Signature = s.sigs.ForRecord(ctx, tenantID, k.user, k.sig)
			}
			n = len(doc.SignOffs)
			at[k] = n
			doc.SignOffs = append(doc.SignOffs, so)
		}
		so := &doc.SignOffs[n]
		so.Sections = append(so.Sections, i+1)
		if sec.ReviewedAt != nil && sec.ReviewedAt.After(so.Last) {
			so.Last = *sec.ReviewedAt
		}
	}
	return doc, nil
}

// RenderSectionsPDF renders the bid sections as an A4 PDF through the shared reports module and
// returns it with its SHA-256.
func RenderSectionsPDF(d SectionsDoc, tenantName, primaryColor string) ([]byte, string, error) {
	pdf, _, err := reports.Generate(BuildSectionsPDF(d, tenantName, primaryColor), reports.FormatPDF)
	if err != nil {
		return nil, "", fmt.Errorf("render tender sections: %w", err)
	}
	sum := sha256.Sum256(pdf)
	return pdf, hex.EncodeToString(sum[:]), nil
}

// BuildSectionsPDF maps the bid sections to the shared report model: the tender, each section
// with its review, and the reviewers' sign-off.
func BuildSectionsPDF(d SectionsDoc, tenantName, primaryColor string) *reports.Report {
	t := d.Tender
	r := &reports.Report{
		Title:        "Bid sections: " + t.Title,
		Subtitle:     t.Number,
		TenantName:   tenantName,
		PrimaryColor: primaryColor,
		GeneratedAt:  time.Now().UTC(),
		Meta: [][2]string{
			{"Tender", t.Number},
			{"Approved", fmt.Sprintf("%d of %d sections", d.Summary.ByStatus[SectionApproved], d.Summary.Total)},
		},
		Footer: "Tender " + t.Number,
	}
	if len(d.Sections) == 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Sections", Paragraphs: []string{"This tender has no sections yet."}})
		return r
	}
	for i, sec := range d.Sections {
		pairs := []reports.KV{{Label: "Status", Value: statusLabel(sec.Status), Bold: true}}
		add := func(label, value string) {
			if value != "" {
				pairs = append(pairs, reports.KV{Label: label, Value: value})
			}
		}
		add("Assigned to", sec.AssigneeName)
		if sec.DueDate != nil {
			add("Due", reports.Date(*sec.DueDate))
		}
		if sec.ReviewedBy != nil && (sec.Status == SectionApproved || sec.Status == SectionChangesRequested) {
			add("Reviewed by", d.ReviewedBy[*sec.ReviewedBy])
			if sec.ReviewedAt != nil {
				add("Reviewed on", reports.Date(*sec.ReviewedAt))
			}
			add("Review comment", strings.Join(plainParagraphs(sec.ReviewComment), " "))
		} else {
			add("Reviewer", sec.ReviewerName)
		}
		r.Sections = append(r.Sections, reports.Section{
			Kind: reports.SectionKeyValue, Title: fmt.Sprintf("%d. %s", i+1, sec.Title), Pairs: pairs,
		})
		if paras := plainParagraphs(sec.Description); len(paras) > 0 {
			r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Paragraphs: paras})
		}
	}
	if len(d.SignOffs) == 0 {
		return r
	}
	sigs := make([]reports.Signature, 0, len(d.SignOffs))
	for _, so := range d.SignOffs {
		note := "Approved in the app"
		if !so.Last.IsZero() {
			note += " on " + reports.Date(so.Last)
		}
		sigs = append(sigs, reports.Signature{
			Role: "Approved by, " + sectionNumbers(so.Sections), Name: so.Reviewer, DateLabel: "Date",
			Image: so.Signature, Note: note,
		})
	}
	r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionSignature, Title: "Sign-off", Signatures: sigs})
	return r
}

// statusLabel turns a status code into words ("changes_requested" to "Changes requested").
func statusLabel(status string) string {
	s := strings.ReplaceAll(status, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// sectionNumbers is "section 2" or "sections 1 to 3, 5".
func sectionNumbers(nums []int) string {
	var parts []string
	for i := 0; i < len(nums); {
		j := i
		for j+1 < len(nums) && nums[j+1] == nums[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d to %d", nums[i], nums[j]))
		} else {
			parts = append(parts, strconv.Itoa(nums[i]))
		}
		i = j + 1
	}
	if len(nums) == 1 {
		return "section " + parts[0]
	}
	return "sections " + strings.Join(parts, ", ")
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

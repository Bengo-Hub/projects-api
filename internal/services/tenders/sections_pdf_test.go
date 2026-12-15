package tenders

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
)

func TestSectionNumbers(t *testing.T) {
	for want, in := range map[string][]int{
		"section 2": {2}, "sections 1 to 3, 5": {1, 2, 3, 5}, "sections 1, 3": {1, 3},
	} {
		if got := sectionNumbers(in); got != want {
			t.Errorf("sectionNumbers(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestSectionsPDFSignsOnlyApprovals(t *testing.T) {
	reviewer, now := uuid.New(), time.Now()
	doc := SectionsDoc{
		Tender: &ent.Tender{Title: "Road markings", Number: "TND-2026-0001"},
		Sections: []Section{
			{TenderSection: &ent.TenderSection{Title: "Method", Status: SectionApproved, ReviewedBy: &reviewer, ReviewedAt: &now, Description: "How we work"}},
			{TenderSection: &ent.TenderSection{Title: "Pricing", Status: SectionInReview, ReviewedBy: &reviewer}, ReviewerName: "Someone"},
		},
		Summary:    Summarize([]string{SectionApproved, SectionInReview}),
		ReviewedBy: map[uuid.UUID]string{reviewer: "Asha N."},
		SignOffs:   []SectionSignOff{{Reviewer: "Asha N.", Sections: []int{1}, Last: now}},
	}
	r := BuildSectionsPDF(doc, "Acme", "")
	last := r.Sections[len(r.Sections)-1]
	if last.Kind != reports.SectionSignature || len(last.Signatures) != 1 ||
		last.Signatures[0].Name != "Asha N." || !strings.HasSuffix(last.Signatures[0].Role, "section 1") {
		t.Fatalf("sign-off = %+v", last)
	}
	for _, kv := range r.Sections[2].Pairs { // the section back in review shows no reviewer decision
		if kv.Label == "Reviewed by" {
			t.Fatal("a section in review printed a past review")
		}
	}
	pdf, hash, err := RenderSectionsPDF(doc, "Acme", "")
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF")) || hash == "" {
		t.Fatalf("render: %v", err)
	}
}

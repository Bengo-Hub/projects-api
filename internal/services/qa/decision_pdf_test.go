package qa

import (
	"bytes"
	"testing"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/qamodel"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// Only an acceptance has a signature line, and the page names the report it is about by its hash.
func TestDecisionPageSignsAcceptanceOnly(t *testing.T) {
	for status, signed := range map[string]bool{qamodel.SessionAccepted: true, qamodel.SessionRejected: false} {
		r := buildDecision(decisionDoc{
			session:     &ent.QASession{ID: uuid.New(), Title: "Release 4", Status: status, DocumentHash: "abc123"},
			reason:      "Checked",
			at:          time.Now(),
			deciderName: "Asha N.",
		})
		var hash, line bool
		for _, s := range r.Sections {
			if s.Kind == reports.SectionSignature {
				line = len(s.Signatures) == 1 && s.Signatures[0].Name == "Asha N."
			}
			for _, p := range s.Paragraphs {
				hash = hash || p == "abc123"
			}
		}
		if line != signed || !hash {
			t.Errorf("%s: signature line %v, report hash %v", status, line, hash)
		}
		pdf, _, err := signoff.Render(r, "decision")
		if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF")) {
			t.Fatalf("%s: render: %v", status, err)
		}
	}
}

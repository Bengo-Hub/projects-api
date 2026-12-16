package tenders

import (
	"bytes"
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

type fakeSigs struct{ captured []uuid.UUID }

func (f *fakeSigs) Capture(_ context.Context, _, user uuid.UUID) signatures.Copy {
	f.captured = append(f.captured, user)
	return signatures.Copy{Version: "v1", Key: "key-" + user.String()}
}

func (f *fakeSigs) ForRecord(_ context.Context, _, _ uuid.UUID, c signatures.Copy) []byte {
	return []byte(c.Key)
}

// Both answers are signed by the decider, and the PDF reads back exactly what was decided.
func TestGoDecisionIsSignedAndPrinted(t *testing.T) {
	f := newTFx(t)
	sigs := &fakeSigs{}
	f.svc.WithSignatures(sigs)
	if _, err := f.svc.DecisionDocument(f.asLead, f.tenant, f.tender.ID); stateCode(err) != "tender_not_decided" {
		t.Fatalf("a PDF before any decision: %v", err)
	}
	for _, decision := range []string{DecisionNoGo, DecisionGo} {
		in := DecisionInput{Criteria: f.evalCriteria, Decision: decision, Comment: "Because"}
		if _, err := f.svc.Decide(f.asLead, f.tenant, f.tender.ID, in); err != nil {
			t.Fatal(err)
		}
		doc, err := f.svc.DecisionDocument(f.asLead, f.tenant, f.tender.ID)
		if err != nil {
			t.Fatal(err)
		}
		g := doc.Decision
		if g.Decision != decision || g.Comment != "Because" || len(g.Criteria) != len(f.evalCriteria) || g.WeightedScore == 0 || g.DecidedAt.IsZero() {
			t.Fatalf("decision = %+v", g)
		}
		if string(doc.Signature) != "key-"+g.DecidedBy.String() {
			t.Fatalf("signature = %q", doc.Signature)
		}
		doc.Signature = nil // the fake is not an image
		pdf, _, err := signoff.Render(BuildDecisionPDF(doc, "Acme", ""), "decision")
		if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF")) {
			t.Fatalf("render: %v", err)
		}
	}
	if len(sigs.captured) != 2 {
		t.Fatalf("captured %d signatures, want 2", len(sigs.captured))
	}
}

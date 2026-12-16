package governance

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/govmodel"
	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// fakeSigs signs for everyone and prints the key it is asked for.
type fakeSigs struct{ captured []uuid.UUID }

func (f *fakeSigs) Capture(_ context.Context, _, user uuid.UUID) signatures.Copy {
	f.captured = append(f.captured, user)
	return signatures.Copy{Version: "v1", Key: "key-" + user.String()}
}

func (f *fakeSigs) ForRecord(_ context.Context, _, _ uuid.UUID, c signatures.Copy) []byte {
	return []byte(c.Key)
}

func TestDecisionPDFSignsApprovalsOnly(t *testing.T) {
	ana, ben, cli, now := uuid.New(), uuid.New(), uuid.New(), time.Now()
	doc := DecisionDoc{
		ProjectName: "Bridge",
		Decision: Decision{
			ProjectDecision: &ent.ProjectDecision{
				Number: 4, Title: "Use steel", Decision: "<p>Steel deck</p>", Status: DecisionRejected, ProposedBy: ana,
				ApproverIds: []uuid.UUID{ana, ben, cli},
				Approvals: []govmodel.Approval{
					{UserID: ana, Decision: "approve", At: now},
					{UserID: ben, Decision: "reject", Comment: "Too dear", At: now},
				},
			},
			People: map[string]string{ana.String(): "Ana", ben.String(): "Ben", cli.String(): "Cli"},
		},
	}
	r := BuildDecisionPDF(doc, "Acme", "")
	last := r.Sections[len(r.Sections)-1]
	if last.Kind != reports.SectionSignature || len(last.Signatures) != 2 {
		t.Fatalf("sign-off = %+v", last)
	}
	if got := last.Signatures[0]; got.Name != "Ana" || got.Role != "Approved by" {
		t.Errorf("approved line = %+v", got)
	}
	if got := last.Signatures[1]; got.Name != "Cli" || got.Role != "Approver" || got.Note != "" {
		t.Errorf("an approver still to answer = %+v", got)
	}
	if rows := r.Sections[len(r.Sections)-2].Pairs; len(rows) != 3 || !strings.Contains(rows[1].Value, "Too dear") {
		t.Errorf("approvers = %+v", rows)
	}
	pdf, hash, err := signoff.Render(r, "decision")
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF")) || hash == "" {
		t.Fatalf("render: %v", err)
	}
}

func TestApprovalKeepsItsOwnSignature(t *testing.T) {
	f := newFx(t)
	sigs := &fakeSigs{}
	f.svc.WithSignatures(sigs)
	d, err := f.svc.LogDecision(f.as(f.owner), f.tenant, f.project.ID, DecisionInput{
		Title: str("Use steel"), Decision: str("Steel deck"), ApproverIDs: &[]uuid.UUID{f.ana, f.ben}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Decide(f.as(f.ana), f.tenant, f.project.ID, d.ID, VerdictInput{Decision: "approve"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Decide(f.as(f.ben), f.tenant, f.project.ID, d.ID, VerdictInput{Decision: "reject", Comment: "No"}); err != nil {
		t.Fatal(err)
	}
	if len(sigs.captured) != 1 || sigs.captured[0] != f.ana {
		t.Fatalf("captured for %v, want the approver only", sigs.captured)
	}
	doc, err := f.svc.DecisionDocument(context.Background(), f.tenant, f.project.ID, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Signatures) != 1 || string(doc.Signatures[f.ana]) != "key-"+f.ana.String() {
		t.Fatalf("signatures = %v", doc.Signatures)
	}
	if _, err := f.svc.DecisionDocument(context.Background(), uuid.New(), f.project.ID, d.ID); err != ErrNotFound {
		t.Fatalf("another tenant read the decision: %v", err)
	}
}

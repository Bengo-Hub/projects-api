package governance

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/testutil"
)

type fx struct {
	client               *ent.Client
	svc                  *Service
	tenant               uuid.UUID
	owner, ana, ben, cli uuid.UUID
	project              *ent.Project
}

func newFx(t *testing.T) *fx {
	t.Helper()
	client := testutil.Client(t)
	ctx := context.Background()
	f := &fx{client: client, svc: NewService(client, zap.NewNop()), tenant: uuid.New(), owner: uuid.New(), ana: uuid.New(), ben: uuid.New(), cli: uuid.New()}
	f.project = client.Project.Create().SetTenantID(f.tenant).SetName("Bridge").SetOwnerID(f.owner).SaveX(ctx)
	for _, u := range []uuid.UUID{f.ana, f.ben} {
		client.ProjectMember.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetUserID(u).SetRoleCode("member").SaveX(ctx)
	}
	client.ProjectMember.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetUserID(f.cli).SetRoleCode(rbac.RoleClient).SaveX(ctx)
	return f
}

func (f *fx) as(u uuid.UUID) context.Context { return activity.WithActor(context.Background(), u) }

func str(s string) *string { return &s }

// A seat holds a teammate or an outside name, never a client.
func TestGovernanceRoles(t *testing.T) {
	f := newFx(t)
	ctx := f.as(f.owner)
	if _, err := f.svc.CreateRole(ctx, f.tenant, f.project.ID, RoleInput{Role: str("sponsor")}); err == nil {
		t.Error("seat with nobody accepted")
	}
	if _, err := f.svc.CreateRole(ctx, f.tenant, f.project.ID, RoleInput{Role: str("king"), PersonName: str("X")}); err == nil {
		t.Error("unknown role accepted")
	}
	if _, err := f.svc.CreateRole(ctx, f.tenant, f.project.ID, RoleInput{Role: str("sponsor"), UserID: str(f.cli.String())}); err == nil {
		t.Error("client as a governance seat accepted")
	}
	r, err := f.svc.CreateRole(ctx, f.tenant, f.project.ID, RoleInput{Role: str("steering_committee"), PersonName: str("Dr  Wanjiku"), Organisation: str("County")})
	if err != nil || r.PersonName != "Dr Wanjiku" {
		t.Fatalf("outside seat %+v %v", r, err)
	}
	if _, err := f.svc.CreateRole(ctx, f.tenant, f.project.ID, RoleInput{Role: str("sponsor"), UserID: str(f.ana.String())}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.svc.ListRoles(ctx, f.tenant, f.project.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("roles %v %v", rows, err)
	}
	if _, err := f.svc.ListRoles(ctx, uuid.New(), f.project.ID); err != nil {
		t.Fatal(err)
	}
}

// RACI rows: one accountable, at least one responsible, one letter per person, team only.
func TestRACIRules(t *testing.T) {
	f := newFx(t)
	ctx := f.as(f.owner)
	acc := f.owner.String()
	bad := []RACIInput{
		{Activity: str("Design"), Responsible: &[]uuid.UUID{f.ana}},
		{Activity: str("Design"), AccountableID: &acc},
		{Activity: str("Design"), AccountableID: &acc, Responsible: &[]uuid.UUID{f.ana}, Consulted: &[]uuid.UUID{f.ana}},
		{Activity: str("Design"), AccountableID: &acc, Responsible: &[]uuid.UUID{f.ana}, Informed: &[]uuid.UUID{f.owner}},
		{Activity: str("Design"), AccountableID: &acc, Responsible: &[]uuid.UUID{f.cli}},
	}
	for i, in := range bad {
		var verr ValidationError
		if _, err := f.svc.CreateRACI(ctx, f.tenant, f.project.ID, in); !errors.As(err, &verr) {
			t.Errorf("bad row %d: %v", i, err)
		}
	}
	row, err := f.svc.CreateRACI(ctx, f.tenant, f.project.ID, RACIInput{Activity: str("Design"), AccountableID: &acc,
		Responsible: &[]uuid.UUID{f.owner, f.ana}, Informed: &[]uuid.UUID{f.ben}})
	if err != nil {
		t.Fatal(err)
	}
	if len(row.People) != 3 || len(row.ConsultedIds) != 0 {
		t.Errorf("row %+v", row)
	}
	benAcc := f.ben.String()
	up, err := f.svc.UpdateRACI(ctx, f.tenant, f.project.ID, row.ID, RACIInput{AccountableID: &benAcc, Informed: &[]uuid.UUID{}})
	if err != nil || up.AccountableID != f.ben {
		t.Fatalf("update %+v %v", up, err)
	}
}

// Decisions are numbered per project; with approvers they wait for every approval, a rejection
// ends them, only named approvers answer, once.
func TestDecisionLog(t *testing.T) {
	f := newFx(t)
	ctx := f.as(f.owner)
	noted, err := f.svc.LogDecision(ctx, f.tenant, f.project.ID, DecisionInput{Title: str("Use steel"), Rationale: str("<p>cheaper</p><script>x</script>")})
	if err != nil {
		t.Fatal(err)
	}
	if noted.Number != 1 || noted.Status != DecisionApproved || noted.Rationale != "<p>cheaper</p>" {
		t.Errorf("recorded decision %+v", noted.ProjectDecision)
	}
	prop, err := f.svc.LogDecision(ctx, f.tenant, f.project.ID, DecisionInput{Title: str("Night shifts"), ApproverIDs: &[]uuid.UUID{f.ana, f.ben}})
	if err != nil {
		t.Fatal(err)
	}
	if prop.Number != 2 || prop.Status != DecisionProposed {
		t.Fatalf("proposed %+v", prop.ProjectDecision)
	}
	if _, err := f.svc.Decide(f.as(f.owner), f.tenant, f.project.ID, prop.ID, VerdictInput{Decision: "approve"}); !errors.Is(err, ErrNotApprover) {
		t.Errorf("non approver: %v", err)
	}
	d1, err := f.svc.Decide(f.as(f.ana), f.tenant, f.project.ID, prop.ID, VerdictInput{Decision: "approve"})
	if err != nil || d1.Status != DecisionProposed {
		t.Fatalf("first approval %+v %v", d1.ProjectDecision, err)
	}
	var serr *StateError
	if _, err := f.svc.Decide(f.as(f.ana), f.tenant, f.project.ID, prop.ID, VerdictInput{Decision: "approve"}); !errors.As(err, &serr) {
		t.Errorf("second answer: %v", err)
	}
	d2, err := f.svc.Decide(f.as(f.ben), f.tenant, f.project.ID, prop.ID, VerdictInput{Decision: "approve"})
	if err != nil || d2.Status != DecisionApproved || d2.DecidedAt == nil {
		t.Fatalf("last approval %+v %v", d2.ProjectDecision, err)
	}
	if _, err := f.svc.Supersede(ctx, f.tenant, f.project.ID, noted.ID, &prop.ID); err != nil {
		t.Fatal(err)
	}
	rej, _ := f.svc.LogDecision(ctx, f.tenant, f.project.ID, DecisionInput{Title: str("Close the road"), ApproverIDs: &[]uuid.UUID{f.ana}})
	if _, err := f.svc.Decide(f.as(f.ana), f.tenant, f.project.ID, rej.ID, VerdictInput{Decision: "reject"}); err == nil {
		t.Error("rejection without a comment accepted")
	}
	out, err := f.svc.Decide(f.as(f.ana), f.tenant, f.project.ID, rej.ID, VerdictInput{Decision: "reject", Comment: "Traffic"})
	if err != nil || out.Status != DecisionRejected || out.Number != 3 {
		t.Fatalf("rejected %+v %v", out.ProjectDecision, err)
	}
	if err := f.svc.DeleteDecision(ctx, f.tenant, f.project.ID, rej.ID); !errors.As(err, &serr) {
		t.Errorf("deleting a decided entry: %v", err)
	}
	if _, err := f.svc.LogDecision(ctx, f.tenant, f.project.ID, DecisionInput{Title: str("X"), ApproverIDs: &[]uuid.UUID{f.cli}}); err == nil {
		t.Error("client as approver accepted")
	}
}

package digest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	entoutbox "github.com/bengobox/projects-service/internal/ent/outboxevent"
	"github.com/bengobox/projects-service/internal/govmodel"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/testutil"
)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestWeekOf(t *testing.T) {
	w := WeekOf(time.Date(2026, 11, 22, 23, 0, 0, 0, time.UTC)) // a Sunday
	if w.Label != "2026-W47" || !w.Start.Equal(day("2026-11-16")) || !w.End.Equal(day("2026-11-23")) {
		t.Errorf("week %+v", w)
	}
	if WeekOf(day("2027-01-01")).Label != "2026-W53" {
		t.Errorf("new year's day 2027 is in ISO week 2026-W53, got %s", WeekOf(day("2027-01-01")).Label)
	}
}

// One digest per person with something in it: their own tasks, the milestones and rising risks of
// projects they lead, decisions waiting for them. Clients and people with nothing get none, and a
// second run in the same week sends nothing.
func TestDigestRunIsPerPersonAndOncePerWeek(t *testing.T) {
	client := testutil.Client(t)
	ctx := context.Background()
	svc := NewService(client, zap.NewNop())
	tenant, owner, ana, idle, cli := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	p := client.Project.Create().SetTenantID(tenant).SetName("Bridge").SetOwnerID(owner).SaveX(ctx)
	closed := client.Project.Create().SetTenantID(tenant).SetName("Old").SetOwnerID(owner).SetStatus("completed").SaveX(ctx)
	for _, u := range []uuid.UUID{ana, idle} {
		client.ProjectMember.Create().SetTenantID(tenant).SetProjectID(p.ID).SetUserID(u).SetRoleCode("member").SaveX(ctx)
	}
	client.ProjectMember.Create().SetTenantID(tenant).SetProjectID(p.ID).SetUserID(cli).SetRoleCode(rbac.RoleClient).SaveX(ctx)
	client.ProjectsUser.Create().SetTenantID(tenant).SetAuthServiceUserID(ana).SetEmail("ana@acme.test").SetName("Ana").SaveX(ctx)

	task := func(projectID uuid.UUID, title, due string, who ...uuid.UUID) {
		tk := client.Task.Create().SetTenantID(tenant).SetProjectID(projectID).SetTitle(title).SetDueDate(day(due)).SaveX(ctx)
		for _, u := range who {
			client.TaskAssignee.Create().SetTenantID(tenant).SetTaskID(tk.ID).SetUserID(u).SaveX(ctx)
		}
	}
	task(p.ID, "Late drawing", "2026-11-10", ana)
	task(p.ID, "Pour deck", "2026-11-18", ana, cli)
	task(p.ID, "Next week", "2026-11-25", ana)
	task(closed.ID, "Closed project task", "2026-11-10", ana)
	client.Milestone.Create().SetTenantID(tenant).SetProjectID(p.ID).SetName("Deck done").SetTargetDate(day("2026-11-20")).SaveX(ctx)
	risk := client.ProjectRisk.Create().SetTenantID(tenant).SetProjectID(p.ID).SetTitle("Supplier late").SetLikelihood(4).SetImpact(5).
		SetScore(20).SetOwnerID(ana).SaveX(ctx)
	client.Activity.Create().SetTenantID(tenant).SetProjectID(p.ID).SetUserID(owner).SetActivityType("risk.updated").
		SetOccurredAt(day("2026-11-14")).SetPayload(map[string]any{
		"entity_type": "risk", "entity_id": risk.ID.String(), "action": "updated",
		"changes": map[string]any{"score": map[string]any{"from": 8, "to": 20}},
	}).SaveX(ctx)
	client.ProjectDecision.Create().SetTenantID(tenant).SetProjectID(p.ID).SetNumber(1).SetTitle("Use steel").SetProposedBy(owner).
		SetApproverIds([]uuid.UUID{ana}).SetApprovals([]govmodel.Approval{}).SaveX(ctx)

	now := time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)
	n, err := svc.Run(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := client.OutboxEvent.Query().Where(entoutbox.EventType(EventWeekly)).AllX(ctx)
	got := map[string]map[string]any{}
	for _, r := range rows {
		var env struct {
			Payload map[string]any `json:"payload"`
		}
		_ = json.Unmarshal(r.Payload, &env)
		got[env.Payload["recipient_user_id"].(string)] = env.Payload
	}
	if n != 2 || len(got) != 2 || got[idle.String()] != nil || got[cli.String()] != nil {
		t.Fatalf("sent %d, digests %v", n, got)
	}
	a := got[ana.String()]
	if a["overdue_count"] != float64(1) || a["due_count"] != float64(1) || a["approval_count"] != float64(1) ||
		a["risk_count"] != float64(1) || a["milestone_count"] != float64(0) || a["week"] != "2026-W47" ||
		a["recipient_email"] != "ana@acme.test" {
		t.Errorf("ana's digest %v", a)
	}
	o := got[owner.String()]
	if o["milestone_count"] != float64(1) || o["risk_count"] != float64(1) || o["overdue_count"] != float64(0) {
		t.Errorf("owner's digest %v", o)
	}

	// Same week again (another pod, a later wake): nothing new.
	if n, err := svc.Run(ctx, now.Add(2*time.Hour)); err != nil || n != 0 {
		t.Errorf("second run sent %d (%v)", n, err)
	}
	if c := client.OutboxEvent.Query().Where(entoutbox.EventType(EventWeekly)).CountX(ctx); c != 2 {
		t.Errorf("%d digest events after the rerun, want 2", c)
	}

	// Switched off: next week sends nothing.
	if _, err := SetSettings(ctx, client, tenant, Settings{WeeklyEnabled: false}); err != nil {
		t.Fatal(err)
	}
	if st, _ := GetSettings(ctx, client, tenant); st.WeeklyEnabled {
		t.Error("setting not saved")
	}
	if n, err := svc.Run(ctx, now.AddDate(0, 0, 7)); err != nil || n != 0 {
		t.Errorf("switched off, still sent %d (%v)", n, err)
	}
}

package statusreports

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entoutbox "github.com/bengobox/projects-service/internal/ent/outboxevent"
	"github.com/bengobox/projects-service/internal/modules/rbac"
	"github.com/bengobox/projects-service/internal/platform/marketflow"
	"github.com/bengobox/projects-service/internal/reportmodel"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/financials"
	"github.com/bengobox/projects-service/internal/services/notify"
	"github.com/bengobox/projects-service/internal/testutil"
)

// fakeFin answers progress and money without treasury.
type fakeFin struct {
	progress financials.Progress
	money    *financials.ProjectFinancials
}

func (f fakeFin) ProjectProgress(context.Context, uuid.UUID, uuid.UUID) (financials.Progress, error) {
	return f.progress, nil
}

func (f fakeFin) Project(context.Context, uuid.UUID, uuid.UUID) (*financials.ProjectFinancials, error) {
	return f.money, nil
}

type fakeCRM map[uuid.UUID]marketflow.Contact

func (f fakeCRM) GetContact(_ context.Context, _, id uuid.UUID) (marketflow.Contact, error) {
	c, ok := f[id]
	if !ok {
		return marketflow.Contact{}, marketflow.ErrContactNotFound
	}
	return c, nil
}

type fx struct {
	client          *ent.Client
	svc             *Service
	tenant          uuid.UUID
	owner, ana, cli uuid.UUID
	contact         uuid.UUID
	project         *ent.Project
	ctx             context.Context
}

func d(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func newFx(t *testing.T) *fx {
	t.Helper()
	client := testutil.Client(t)
	ctx := context.Background()
	f := &fx{client: client, tenant: uuid.New(), owner: uuid.New(), ana: uuid.New(), cli: uuid.New(), contact: uuid.New()}
	si := 0.8
	fin := fakeFin{
		progress: financials.Progress{TasksTotal: 10, TasksDone: 4, TasksOverdue: 2, PercentComplete: 40, PercentPlanned: 50, ScheduleIndex: &si},
		money:    &financials.ProjectFinancials{Currency: "KES", EVM: financials.EVM{BAC: 1000, AC: 500, CPI: 0.8, Health: "red", HealthReason: "over cost for the work done"}},
	}
	f.svc = NewService(client, fin, zap.NewNop()).WithContacts(fakeCRM{f.contact: {FirstName: "Joan", LastName: "Client", Email: "joan@example.com", Phone: "+254700000001"}})
	f.svc.now = func() time.Time { return d("2026-11-17") }
	f.project = client.Project.Create().SetTenantID(f.tenant).SetName("Bridge").SetOwnerID(f.owner).SaveX(ctx)
	client.ProjectMember.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetUserID(f.ana).SetRoleCode("member").SaveX(ctx)
	client.ProjectMember.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetUserID(f.cli).SetRoleCode(rbac.RoleClient).SaveX(ctx)
	client.ProjectMember.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetUserID(uuid.Nil).SetRoleCode(rbac.RoleClient).
		SetMetadata(map[string]any{notify.MetaCRMContactID: f.contact.String(), notify.MetaContactName: "Joan"}).SaveX(ctx)
	client.ProjectsUser.Create().SetTenantID(f.tenant).SetAuthServiceUserID(f.cli).SetEmail("cli@example.com").SetName("Cli").SaveX(ctx)
	client.ProjectsUser.Create().SetTenantID(f.tenant).SetAuthServiceUserID(f.owner).SetEmail("owner@example.com").SetName("Owen").SaveX(ctx)
	// Register: a high open risk, a low one, a closed one.
	for _, r := range []struct {
		title  string
		l, i   int
		status string
	}{{"Supplier late", 4, 5, "open"}, {"Rain", 2, 2, "monitoring"}, {"Old", 5, 5, "closed"}} {
		client.ProjectRisk.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetTitle(r.title).SetLikelihood(r.l).SetImpact(r.i).
			SetScore(r.l * r.i).SetStatus(r.status).SetOwnerID(f.ana).SaveX(ctx)
	}
	// Milestones: one overdue, one in the period done, one far away.
	client.Milestone.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetName("Design").SetTargetDate(d("2026-11-05")).SaveX(ctx)
	client.Milestone.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetName("Survey").SetTargetDate(d("2026-11-12")).
		SetStatus("completed").SetCompletedAt(d("2026-11-11")).SaveX(ctx)
	client.Milestone.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetName("Handover").SetTargetDate(d("2027-06-01")).SaveX(ctx)
	client.ProjectChangeRequest.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetTitle("Add a lane").SetKind("scope").
		SetRequestedBy(f.ana).SaveX(ctx)
	f.ctx = notify.WithOrgSlug(activity.WithActor(ctx, f.owner), "acme")
	return f
}

func (f *fx) events(t *testing.T, eventType string) []map[string]any {
	t.Helper()
	rows := f.client.OutboxEvent.Query().Where(entoutbox.EventType(eventType)).AllX(context.Background())
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		var env struct {
			Payload map[string]any `json:"payload"`
		}
		_ = json.Unmarshal(r.Payload, &env)
		out = append(out, env.Payload)
	}
	return out
}

// A new draft defaults to last week and fills KPIs, top open risks, milestones, highlights and the
// suggested ratings; the money snapshot only with financial access.
func TestCreateFillsFromTheProject(t *testing.T) {
	f := newFx(t)
	r, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{}, Access{Financials: true})
	if err != nil {
		t.Fatal(err)
	}
	if !r.PeriodStart.Equal(d("2026-11-09")) || !r.PeriodEnd.Equal(d("2026-11-15")) || r.Status != StatusDraft {
		t.Fatalf("period %v to %v, status %s", r.PeriodStart, r.PeriodEnd, r.Status)
	}
	if len(r.Risks) != 2 || r.Risks[0].Title != "Supplier late" || r.Risks[0].Score != 20 {
		t.Errorf("risks %+v", r.Risks)
	}
	if r.Kpis.OpenRisks != 2 || r.Kpis.HighRisks != 1 || r.Kpis.MilestonesTotal != 3 || r.Kpis.MilestonesDone != 1 ||
		r.Kpis.MilestonesOverdue != 1 || r.Kpis.PendingScopeChanges != 1 || r.Kpis.TasksTotal != 10 {
		t.Errorf("kpis %+v", r.Kpis)
	}
	names := map[string]bool{}
	for _, m := range r.Milestones {
		names[m.Name] = true
	}
	if !names["Design"] || !names["Survey"] || names["Handover"] {
		t.Errorf("milestones %+v", r.Milestones)
	}
	if len(r.Highlights) != 1 || r.Highlights[0] != "Milestone reached: Survey" {
		t.Errorf("highlights %v", r.Highlights)
	}
	if r.Suggested.Schedule != reportmodel.RAGRed || r.Suggested.Cost != reportmodel.RAGRed || r.Suggested.Scope != reportmodel.RAGAmber ||
		r.RagOverall != reportmodel.RAGRed {
		t.Errorf("suggested %+v overall %s", r.Suggested, r.RagOverall)
	}
	if r.Financials == nil || r.Financials.BAC != 1000 {
		t.Errorf("financials %+v", r.Financials)
	}
	// Same period again: 409.
	var serr *StateError
	if _, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{}, Access{}); !errors.As(err, &serr) || serr.Code != "report_exists" {
		t.Errorf("second report for the period: %v", err)
	}
	// Without financial access: no snapshot taken, and a read hides an existing one.
	other, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{PeriodStart: &Date{d("2026-11-01")}, PeriodEnd: &Date{d("2026-11-08")}}, Access{})
	if err != nil {
		t.Fatal(err)
	}
	if other.Financials != nil || other.RagCost != "" {
		t.Errorf("no access still took money: %+v %s", other.Financials, other.RagCost)
	}
	v, err := f.svc.Get(f.ctx, f.tenant, f.project.ID, r.ID, Access{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Financials != nil || !v.FinancialsHidden {
		t.Errorf("read without access shows financials: %+v", v.Financials)
	}
}

// A draft is edited and published; a published report is frozen and cannot be deleted.
func TestEditPublishAndFreeze(t *testing.T) {
	f := newFx(t)
	r, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{}, Access{})
	if err != nil {
		t.Fatal(err)
	}
	empty, bad := "", "purple"
	if _, err := f.svc.Update(f.ctx, f.tenant, f.project.ID, r.ID, UpdateInput{RAGOverall: &bad}); err == nil {
		t.Error("purple rating accepted")
	}
	narr := `<p>All good</p><script>alert(1)</script>`
	hl := []string{" Poured  the deck ", ""}
	up, err := f.svc.Update(f.ctx, f.tenant, f.project.ID, r.ID, UpdateInput{RAGOverall: &empty, Narrative: &narr, Highlights: &hl})
	if err != nil {
		t.Fatal(err)
	}
	if up.Narrative != "<p>All good</p>" || len(up.Highlights) != 1 || up.Highlights[0] != "Poured the deck" {
		t.Errorf("narrative %q highlights %v", up.Narrative, up.Highlights)
	}
	if _, err := f.svc.Publish(f.ctx, f.tenant, f.project.ID, r.ID); err == nil {
		t.Error("published without an overall rating")
	}
	green := "green"
	if _, err := f.svc.Update(f.ctx, f.tenant, f.project.ID, r.ID, UpdateInput{RAGOverall: &green}); err != nil {
		t.Fatal(err)
	}
	pub, err := f.svc.Publish(f.ctx, f.tenant, f.project.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pub.Status != StatusPublished || pub.PublishedBy == nil || *pub.PublishedBy != f.owner {
		t.Errorf("published %+v", pub)
	}
	if len(f.events(t, EventPublished)) != 1 {
		t.Error("no published event")
	}
	var serr *StateError
	if _, err := f.svc.Update(f.ctx, f.tenant, f.project.ID, r.ID, UpdateInput{RAGOverall: &green}); !errors.As(err, &serr) {
		t.Errorf("edit after publish: %v", err)
	}
	if err := f.svc.Delete(f.ctx, f.tenant, f.project.ID, r.ID); !errors.As(err, &serr) {
		t.Errorf("delete after publish: %v", err)
	}
	if _, err := f.svc.Refresh(f.ctx, f.tenant, f.project.ID, r.ID, Access{}); !errors.As(err, &serr) {
		t.Errorf("refresh after publish: %v", err)
	}
	// Another tenant never reaches it.
	if _, err := f.svc.Get(f.ctx, uuid.New(), f.project.ID, r.ID, Access{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other tenant: %v", err)
	}
}

// Sharing: only a published report; the first share tells each signed-in client in the transaction
// and each invited client at their CRM contact; a client reads only shared reports, and financials
// only when included.
func TestShareScoping(t *testing.T) {
	f := newFx(t)
	r, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{}, Access{Financials: true})
	if err != nil {
		t.Fatal(err)
	}
	var serr *StateError
	if _, err := f.svc.Share(f.ctx, f.tenant, f.project.ID, r.ID, ShareInput{}); !errors.As(err, &serr) || serr.Code != "report_not_published" {
		t.Fatalf("share a draft: %v", err)
	}
	if _, err := f.svc.Publish(f.ctx, f.tenant, f.project.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	// Not shared yet: the portal sees nothing.
	if list, total, err := f.svc.PortalList(f.ctx, f.tenant, f.project.ID, 20, 0); err != nil || total != 0 || len(list) != 0 {
		t.Fatalf("portal before share: %v %d %v", list, total, err)
	}
	if _, err := f.svc.PortalGet(f.ctx, f.tenant, f.project.ID, r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("portal get before share: %v", err)
	}
	if _, err := f.svc.Share(f.ctx, f.tenant, f.project.ID, r.ID, ShareInput{}); err != nil {
		t.Fatal(err)
	}
	ev := f.events(t, EventShared)
	var member, invited map[string]any
	for _, e := range ev {
		if e["recipient_user_id"] == "" {
			invited = e
		} else {
			member = e
		}
	}
	link := "/acme/portal/projects/" + f.project.ID.String() + "?tab=reports&report=" + r.ID.String()
	if len(ev) != 2 || member == nil || member["recipient_user_id"] != f.cli.String() || member["action_path"] != link {
		t.Fatalf("shared events %v", ev)
	}
	if invited == nil || invited["recipient_email"] != "joan@example.com" || invited["recipient_phone"] != "+254700000001" ||
		invited["report_title"] != r.Title {
		t.Fatalf("invited client's event %v", invited)
	}
	v, err := f.svc.PortalGet(f.ctx, f.tenant, f.project.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v.Financials != nil || v.RAGCost != "" {
		t.Errorf("client sees money without include_financials: %+v %q", v.Financials, v.RAGCost)
	}
	for _, rk := range v.Risks {
		if rk.RiskID != nil {
			t.Error("client sees a risk register id")
		}
	}
	// Sharing again with financials only changes the choice; no second notice.
	if _, err := f.svc.Share(f.ctx, f.tenant, f.project.ID, r.ID, ShareInput{IncludeFinancials: true}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.events(t, EventShared)); n != 2 {
		t.Errorf("re-share sent %d notices, want still 2", n)
	}
	v, _ = f.svc.PortalGet(f.ctx, f.tenant, f.project.ID, r.ID)
	if v.Financials == nil || v.RAGCost != reportmodel.RAGRed {
		t.Errorf("included financials not shown: %+v %q", v.Financials, v.RAGCost)
	}
	// Unshared: gone from the portal.
	if _, err := f.svc.Unshare(f.ctx, f.tenant, f.project.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PortalGet(f.ctx, f.tenant, f.project.ID, r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("unshared still readable: %v", err)
	}
}

// The PDF renders through the shared module for a draft and a client copy.
func TestRenderPDF(t *testing.T) {
	f := newFx(t)
	r, err := f.svc.Create(f.ctx, f.tenant, f.project.ID, CreateInput{}, Access{Financials: true})
	if err != nil {
		t.Fatal(err)
	}
	narr := "<p>First block</p><ul><li>One</li><li>Two</li></ul>"
	if _, err := f.svc.Update(f.ctx, f.tenant, f.project.ID, r.ID, UpdateInput{Narrative: &narr}); err != nil {
		t.Fatal(err)
	}
	v, _ := f.svc.Get(f.ctx, f.tenant, f.project.ID, r.ID, Access{Financials: true})
	pdf, hash, err := RenderPDF(TeamDoc(v.ProjectStatusReport, v.ProjectName, Access{Financials: true}), true, Branding{TenantName: "Acme"})
	if err != nil || len(pdf) < 1000 || string(pdf[:4]) != "%PDF" || len(hash) != 64 {
		t.Fatalf("pdf %d bytes, hash %q, err %v", len(pdf), hash, err)
	}
	if got := paragraphs(narr); len(got) != 3 || got[0] != "First block" || got[1] != "- One" || got[2] != "- Two" {
		t.Errorf("paragraphs %q", got)
	}
}

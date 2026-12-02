package aiassist

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entaiusage "github.com/bengobox/projects-service/internal/ent/aiusage"
	"github.com/bengobox/projects-service/internal/platform/aicredits"
	"github.com/bengobox/projects-service/internal/platform/vera"
	"github.com/bengobox/projects-service/internal/testutil"
)

// fakeVera is marketflow-ai's agent/run route: it answers with answer (or status 502 when down)
// and keeps every context it was sent.
type fakeVera struct {
	mu       sync.Mutex
	answer   string
	down     bool
	contexts []map[string]any
}

func (f *fakeVera) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Context map[string]any `json:"context"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.contexts = append(f.contexts, body.Context)
		down, answer := f.down, f.answer
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "answer": answer, "total_tokens": 250})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeVera) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.contexts)
}

// fakeSubscriptions is subscriptions-api's ai_credits check and consume routes over a balance.
type fakeSubscriptions struct {
	mu       sync.Mutex
	balance  int64
	consumed []string
}

func (f *fakeSubscriptions) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/s2s/credits/ai_credits/check":
			if f.balance < 1 {
				_, _ = w.Write([]byte(`{"allowed":false,"reason":"insufficient_credits"}`))
				return
			}
			_, _ = w.Write([]byte(`{"allowed":true}`))
		case "/api/v1/s2s/credits/ai_credits/consume":
			var b struct {
				Key   string `json:"key"`
				Units int64  `json:"units"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			f.balance -= b.Units
			f.consumed = append(f.consumed, b.Key)
			_, _ = w.Write([]byte(`{"allowed":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type fixture struct {
	client   *ent.Client
	svc      *Service
	model    *fakeVera
	wallet   *fakeSubscriptions
	tenant   uuid.UUID
	member   uuid.UUID
	project  *ent.Project
	hidden   *ent.Project
	taskA    *ent.Task
	taskDone *ent.Task
}

func setup(t *testing.T, balance int64) *fixture {
	t.Helper()
	client := testutil.Client(t)
	ctx := context.Background()
	f := &fixture{client: client, model: &fakeVera{}, wallet: &fakeSubscriptions{balance: balance}, tenant: uuid.New(), member: uuid.New()}
	f.svc = NewService(Deps{
		Client: client,
		Model:  vera.NewClient(f.model.server(t).URL, "svc", 5*time.Second, zap.NewNop()),
		Wallet: aicredits.NewClient(f.wallet.server(t).URL, "svc", zap.NewNop()),
		Usage:  NewEntUsage(client),
	}, zap.NewNop())
	f.svc.now = func() time.Time { return time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC) }
	f.project = client.Project.Create().SetTenantID(f.tenant).SetName("Ministry website redesign").
		SetDescription("<p>Redesign for the <b>ministry</b></p>").SetOwnerID(f.member).SetBudget(1250000).SetCurrency("KES").SaveX(ctx)
	f.hidden = client.Project.Create().SetTenantID(f.tenant).SetName("Secret merger website").SetOwnerID(uuid.New()).SaveX(ctx)
	f.taskA = client.Task.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetTitle("Design home page").
		SetDueDate(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)).SaveX(ctx)
	f.taskDone = client.Task.Create().SetTenantID(f.tenant).SetProjectID(f.project.ID).SetTitle("Kick-off workshop").
		SetStatus("done").SetCompletedAt(time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)).SetEstimatedHours(3).SaveX(ctx)
	return f
}

func (f *fixture) viewer() Viewer {
	m := f.member
	return Viewer{TenantID: f.tenant, UserID: f.member, VisibleTo: &m}
}

func (f *fixture) taskCount(t *testing.T) int {
	return f.client.Task.Query().CountX(context.Background())
}

// A breakdown is a draft: the tasks come back cleaned, nothing is created, one credit is spent and
// the usage row records the tokens.
func TestTaskBreakdownIsADraft(t *testing.T) {
	f := setup(t, 3)
	f.model.answer = `{"tasks":[{"title":"Audit current site","description":"List pages","priority":"high","estimated_hours":6},{"title":"<b>Wireframes</b>","priority":"urgent","estimated_hours":-2},{"title":""}]}`
	before := f.taskCount(t)
	out, err := f.svc.TaskBreakdown(context.Background(), f.viewer(), f.project.ID, TaskBreakdownRequest{Brief: "Redesign the public site"}, "req-00001")
	if err != nil {
		t.Fatal(err)
	}
	if !out.IsDraft || len(out.Tasks) != 2 || out.Tasks[0].Priority != "high" || out.Tasks[1].Title != "Wireframes" ||
		out.Tasks[1].Priority != "medium" || out.Tasks[1].EstimatedHours != nil || out.Credits.Charged != 1 {
		t.Fatalf("out = %+v", out)
	}
	if f.taskCount(t) != before {
		t.Error("a draft created tasks")
	}
	if f.wallet.balance != 2 || len(f.wallet.consumed) != 1 {
		t.Errorf("wallet %d %v", f.wallet.balance, f.wallet.consumed)
	}
	row := f.client.AIUsage.Query().Where(entaiusage.TenantID(f.tenant)).OnlyX(context.Background())
	if row.Status != "completed" || row.TotalTokens != 250 || row.CreditsCharged != 1 || row.Feature != "task_breakdown" {
		t.Errorf("usage = %+v", row)
	}
	// The model read the project as plain text and the existing task titles, never the budget.
	sent, _ := json.Marshal(f.model.contexts[0])
	if strings.Contains(string(sent), "<b>") || strings.Contains(string(sent), "1250000") || !strings.Contains(string(sent), "Design home page") {
		t.Errorf("context = %s", sent)
	}
}

// Without credits the model is never called and the answer is a CreditError.
func TestInsufficientCreditsRefuses(t *testing.T) {
	f := setup(t, 0)
	f.model.answer = `{"risks":[{"title":"x"}]}`
	_, err := f.svc.RiskSuggestions(context.Background(), f.viewer(), f.project.ID, "req-00002")
	var ce *CreditError
	if !errors.As(err, &ce) || ce.Reason != "insufficient_credits" {
		t.Fatalf("err = %v", err)
	}
	if f.model.calls() != 0 || len(f.wallet.consumed) != 0 {
		t.Errorf("model calls %d consumed %v", f.model.calls(), f.wallet.consumed)
	}
}

// A provider failure, or an answer that cannot be read, spends nothing.
func TestProviderFailureDoesNotDebit(t *testing.T) {
	f := setup(t, 5)
	f.model.down = true
	if _, err := f.svc.StatusSummary(context.Background(), f.viewer(), f.project.ID, StatusSummaryRequest{}, "req-00003"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
	f.model.down, f.model.answer = false, "Sorry, I cannot help with that."
	if _, err := f.svc.StatusSummary(context.Background(), f.viewer(), f.project.ID, StatusSummaryRequest{}, "req-00004"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreadable: %v", err)
	}
	if f.wallet.balance != 5 || len(f.wallet.consumed) != 0 {
		t.Errorf("wallet %d %v", f.wallet.balance, f.wallet.consumed)
	}
	failed := f.client.AIUsage.Query().Where(entaiusage.Status("failed")).CountX(context.Background())
	if failed != 2 {
		t.Errorf("failed usage rows = %d", failed)
	}
}

// The status summary reads the period's facts; the budget goes in only for a financials viewer.
func TestStatusSummaryFinancialsOnlyWhenAllowed(t *testing.T) {
	f := setup(t, 5)
	f.model.answer = `{"health":"at_risk","summary":"Design is late.","accomplishments":["Kick-off held"],"next_steps":["Finish home page"],"issues":["Home page overdue"]}`
	out, err := f.svc.StatusSummary(context.Background(), f.viewer(), f.project.ID, StatusSummaryRequest{PeriodDays: 14}, "req-00005")
	if err != nil {
		t.Fatal(err)
	}
	if out.Health != "at_risk" || out.Summary != "Design is late." || len(out.Issues) != 1 || out.IncludesFinancials || !out.IsDraft {
		t.Fatalf("out = %+v", out)
	}
	sent, _ := json.Marshal(f.model.contexts[0])
	if strings.Contains(string(sent), "1250000") || !strings.Contains(string(sent), "Kick-off workshop") || !strings.Contains(string(sent), `"overdue":1`) {
		t.Errorf("context without financials = %s", sent)
	}
	v := f.viewer()
	v.Financials = true
	out, err = f.svc.StatusSummary(context.Background(), v, f.project.ID, StatusSummaryRequest{}, "req-00006")
	if err != nil || !out.IncludesFinancials {
		t.Fatalf("financials: %+v %v", out, err)
	}
	sent, _ = json.Marshal(f.model.contexts[1])
	if !strings.Contains(string(sent), "1250000") {
		t.Errorf("context with financials = %s", sent)
	}
	if _, err := f.svc.StatusSummary(context.Background(), v, f.project.ID, StatusSummaryRequest{PeriodDays: 400}, "req-00007"); !errors.As(err, new(ValidationError)) {
		t.Errorf("period 400: %v", err)
	}
}

// A project the caller may not see is not found, and nothing reaches the model.
func TestHiddenProjectNeverSent(t *testing.T) {
	f := setup(t, 5)
	f.model.answer = `{"tasks":[{"title":"x"}]}`
	if _, err := f.svc.TaskBreakdown(context.Background(), f.viewer(), f.hidden.ID, TaskBreakdownRequest{Brief: "b"}, "req-00008"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	other := f.viewer()
	other.TenantID = uuid.New()
	other.VisibleTo = nil
	if _, err := f.svc.TaskBreakdown(context.Background(), other, f.project.ID, TaskBreakdownRequest{Brief: "b"}, "req-00009"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other tenant: %v", err)
	}
	if f.model.calls() != 0 {
		t.Errorf("model called %d times", f.model.calls())
	}
}

// Search candidates are only the caller's projects (and tenders only with tenders.view); the
// model's refs map back to them, and an unknown ref is dropped.
func TestSearchScopesCandidates(t *testing.T) {
	f := setup(t, 5)
	ctx := context.Background()
	f.client.Tender.Create().SetTenantID(f.tenant).SetNumber("TND-2026-1").SetTitle("Ministry portal tender").
		SetClientName("Ministry of ICT").SetCreatedBy(f.member).SaveX(ctx)
	f.model.answer = `{"results":[{"ref":"p1","reason":"Website work"},{"ref":"p9","reason":"made up"},{"ref":"p1","reason":"again"}]}`
	out, err := f.svc.Search(ctx, f.viewer(), SearchRequest{Query: "ministry website"}, "req-00010")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 || out.Results[0].ID != f.project.ID || out.Results[0].Kind != "project" || out.Results[0].Rank != 1 {
		t.Fatalf("results = %+v", out.Results)
	}
	sent, _ := json.Marshal(f.model.contexts[0])
	if strings.Contains(string(sent), "Secret merger") || strings.Contains(string(sent), "Ministry portal tender") {
		t.Errorf("context leaked = %s", sent)
	}
	v := f.viewer()
	v.Tenders = true
	if _, err := f.svc.Search(ctx, v, SearchRequest{Query: "ministry portal"}, "req-00011"); err != nil {
		t.Fatal(err)
	}
	sent, _ = json.Marshal(f.model.contexts[1])
	if !strings.Contains(string(sent), "Ministry portal tender") || strings.Contains(string(sent), "Secret merger") {
		t.Errorf("context with tenders = %s", sent)
	}
	// A tenant with nothing to rank spends nothing.
	empty := Viewer{TenantID: uuid.New(), UserID: uuid.New()}
	res, err := f.svc.Search(ctx, empty, SearchRequest{Query: "anything"}, "req-00012")
	if err != nil || len(res.Results) != 0 || res.Credits.Charged != 0 || f.model.calls() != 2 {
		t.Errorf("empty search: %+v %v calls %d", res, err, f.model.calls())
	}
}

// Estimates come back only for the tasks asked about, once each; nothing is updated.
func TestEstimatesOnlyForRequestedTasks(t *testing.T) {
	f := setup(t, 5)
	f.model.answer = `{"estimates":[{"task_id":"` + f.taskA.ID.String() + `","estimated_hours":8,"confidence":"HIGH","reasoning":"Like the kick-off"},` +
		`{"task_id":"` + uuid.NewString() + `","estimated_hours":3},{"task_id":"` + f.taskA.ID.String() + `","estimated_hours":1}]}`
	out, err := f.svc.Estimates(context.Background(), f.viewer(), f.project.ID, EstimatesRequest{TaskIDs: []uuid.UUID{f.taskA.ID}}, "req-00013")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Estimates) != 1 || out.Estimates[0].EstimatedHours != 8 || out.Estimates[0].Confidence != "high" || out.Estimates[0].CurrentHours != nil {
		t.Fatalf("estimates = %+v", out.Estimates)
	}
	if got := f.client.Task.GetX(context.Background(), f.taskA.ID); got.EstimatedHours != nil {
		t.Error("a draft estimate was saved")
	}
	// A task of another project is not found.
	if _, err := f.svc.Estimates(context.Background(), f.viewer(), f.project.ID, EstimatesRequest{TaskIDs: []uuid.UUID{uuid.New()}}, "req-00014"); !errors.Is(err, ErrNotFound) {
		t.Errorf("foreign task: %v", err)
	}
}

// The usage report totals per feature and pages the rows.
func TestUsageReport(t *testing.T) {
	f := setup(t, 5)
	f.model.answer = `{"risks":[{"title":"Late sign-off","category":"client","likelihood":4,"impact":3}]}`
	if _, err := f.svc.RiskSuggestions(context.Background(), f.viewer(), f.project.ID, "req-00015"); err != nil {
		t.Fatal(err)
	}
	rep, err := NewEntUsage(f.client).Report(context.Background(), f.tenant, UsageFilter{Since: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 1 || len(rep.Totals) != 1 || rep.Totals[0].Feature != "risk_suggestions" || rep.Totals[0].Credits != 1 ||
		rep.Totals[0].Completed != 1 || rep.Totals[0].TotalTokens != 250 || len(rep.Items) != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

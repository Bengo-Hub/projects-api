package aiassist

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

type answer struct {
	Text string `json:"text"`
}

func meterService(w *fakeWallet, cache AnswerCache, usage *memUsage) *Service {
	d := Deps{Wallet: w, Answers: cache}
	// Only a real log: a nil *memUsage inside the interface would not be nil.
	if usage != nil {
		d.Usage = usage
	}
	return NewService(d, zap.NewNop())
}

func call(v Viewer, key string) paidCall {
	pid := uuid.New()
	return paidCall{Viewer: v, ProjectID: &pid, Feature: FeatureStatusSummary, Key: key, Description: "test"}
}

// No credit: the model never runs, nothing is spent, and the refusal names the wallet's reason.
func TestMeteredRefusesWithoutCredits(t *testing.T) {
	w, usage := &fakeWallet{balance: 0}, &memUsage{}
	s := meterService(w, nil, usage)
	ran := false
	_, err := s.metered(context.Background(), call(Viewer{TenantID: uuid.New()}, "k1"), &answer{}, func(context.Context) (int, error) {
		ran = true
		return 0, nil
	})
	var ce *CreditError
	if !errors.As(err, &ce) || ce.Reason != "insufficient_credits" || !errors.Is(err, ErrCreditsExhausted) {
		t.Fatalf("err = %v", err)
	}
	if ran || len(w.spent) != 0 {
		t.Errorf("model ran %v, spent %v", ran, w.spent)
	}
	if len(usage.rows) != 1 || usage.rows[0].Status != "refused" || usage.rows[0].Reason != "insufficient_credits" {
		t.Errorf("usage = %+v", usage.rows)
	}
}

// An unreadable wallet fails closed: no model call.
func TestMeteredFailsClosedOnWalletError(t *testing.T) {
	w := &fakeWallet{checkErr: errors.New("subscriptions down")}
	s := meterService(w, nil, nil)
	ran := false
	_, err := s.metered(context.Background(), call(Viewer{TenantID: uuid.New()}, "k1"), &answer{}, func(context.Context) (int, error) {
		ran = true
		return 0, nil
	})
	if !errors.Is(err, ErrCreditsUnknown) || ran {
		t.Fatalf("err = %v, ran = %v", err, ran)
	}
}

// A provider failure charges nothing.
func TestMeteredProviderFailureDoesNotDebit(t *testing.T) {
	w, usage := &fakeWallet{balance: 5}, &memUsage{}
	s := meterService(w, nil, usage)
	_, err := s.metered(context.Background(), call(Viewer{TenantID: uuid.New()}, "k1"), &answer{}, func(context.Context) (int, error) {
		return 0, fmt.Errorf("%w: down", ErrUnavailable)
	})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if w.balance != 5 || len(w.spent) != 0 {
		t.Errorf("balance %d spent %v", w.balance, w.spent)
	}
	if len(usage.rows) != 1 || usage.rows[0].Status != "failed" {
		t.Errorf("usage = %+v", usage.rows)
	}
}

// A usable answer is paid once; the same request key returns the kept answer free and never
// calls the model again.
func TestMeteredChargesOnceAndReplays(t *testing.T) {
	w, cache, usage := &fakeWallet{balance: 5}, &memAnswers{}, &memUsage{}
	s := meterService(w, cache, usage)
	v := Viewer{TenantID: uuid.New(), UserID: uuid.New()}
	runs := 0
	fn := func(out *answer) func(context.Context) (int, error) {
		return func(context.Context) (int, error) {
			runs++
			out.Text = "first"
			return 99, nil
		}
	}
	a1 := &answer{}
	c1, err := s.metered(context.Background(), call(v, "same"), a1, fn(a1))
	if err != nil || c1.Charged != 1 || a1.Text != "first" {
		t.Fatalf("first = %+v %v %+v", c1, err, a1)
	}
	a2 := &answer{}
	c2, err := s.metered(context.Background(), call(v, "same"), a2, fn(a2))
	if err != nil || !c2.Replayed || c2.Charged != 0 || a2.Text != "first" {
		t.Fatalf("replay = %+v %v %+v", c2, err, a2)
	}
	if runs != 1 || w.balance != 4 || len(w.spent) != 1 {
		t.Errorf("runs %d balance %d spent %v", runs, w.balance, w.spent)
	}
	if len(usage.rows) != 1 || usage.rows[0].Status != "completed" || usage.rows[0].CreditsCharged != 1 || usage.rows[0].TotalTokens != 99 {
		t.Errorf("usage = %+v", usage.rows)
	}
	// Another tenant with the same request key never reads the first tenant's answer.
	other := Viewer{TenantID: uuid.New(), UserID: v.UserID}
	a3 := &answer{}
	if _, err := s.metered(context.Background(), call(other, "same"), a3, fn(a3)); err != nil || runs != 2 {
		t.Errorf("other tenant: err %v runs %d", err, runs)
	}
}

// The platform owner (exempt) is never charged.
func TestMeteredExemptSpendsNothing(t *testing.T) {
	w := &fakeWallet{exempt: true}
	s := meterService(w, nil, nil)
	c, err := s.metered(context.Background(), call(Viewer{TenantID: uuid.New()}, "k"), &answer{}, func(context.Context) (int, error) { return 1, nil })
	if err != nil || !c.Exempt || c.Charged != 0 || len(w.spent) != 0 {
		t.Fatalf("credits %+v err %v spent %v", c, err, w.spent)
	}
}

func TestRequestKey(t *testing.T) {
	if RequestKey("abc12345") != "abc12345" {
		t.Error("well formed key not kept")
	}
	for _, bad := range []string{"", "short", "has space here", "../../etc/passwd"} {
		if k := RequestKey(bad); k == bad {
			t.Errorf("bad key %q kept", bad)
		}
	}
}

func TestDecodeAnswerAndCleaning(t *testing.T) {
	var v struct {
		Tasks []DraftTask `json:"tasks"`
	}
	if !decodeAnswer("```json\n{\"tasks\":[{\"title\":\"A\"}]}\n```", &v) || len(v.Tasks) != 1 {
		t.Errorf("fenced answer not read: %+v", v)
	}
	if decodeAnswer("no json here", &v) {
		t.Error("prose read as JSON")
	}
	if got := outText(`<p>Plan <b>site</b> visit</p><script>x()</script>`, 100); got != "Plan site visit x()" {
		t.Errorf("outText = %q", got)
	}
	big := 5000.0
	if cleanHours(&big) != nil {
		t.Error("over the cap kept")
	}
	h := 2.1
	if got := cleanHours(&h); got == nil || *got != 2 {
		t.Errorf("cleanHours = %v", got)
	}
	if priorityOr("URGENT") != "medium" || priorityOr("High") != "high" || healthOr("great") != "at_risk" || scale(9) != 5 || scale(0) != 1 {
		t.Error("normalisers")
	}
	if w := searchWords("Road works for KeNHA in Nyeri, 2026!"); len(w) != 5 || w[0] != "road" || w[4] != "2026" {
		t.Errorf("searchWords = %v", w)
	}
}

// One model call per key: a second request with the key while the first runs is refused (409),
// a key whose answer expired is refused rather than run free, and a failed call frees its key so
// the same key can be retried.
func TestMeteredOneModelCallPerKey(t *testing.T) {
	w, cache := &fakeWallet{balance: 10}, &memAnswers{}
	s := meterService(w, cache, &memUsage{})
	v := Viewer{TenantID: uuid.New()}
	ctx := context.Background()

	// While the first call runs, a second with the same key is refused.
	_, err := s.metered(ctx, call(v, "key-running"), &answer{}, func(context.Context) (int, error) {
		_, inner := s.metered(ctx, call(v, "key-running"), &answer{}, func(context.Context) (int, error) {
			t.Fatal("the second call must not run the model")
			return 0, nil
		})
		if !errors.Is(inner, ErrInFlight) {
			t.Errorf("concurrent call = %v, want ErrInFlight", inner)
		}
		return 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The answer expires (cache dropped) but the key stays used: no free model call.
	cache.mu.Lock()
	delete(cache.m, v.TenantID.String()+":key-running")
	cache.mu.Unlock()
	if _, err := s.metered(ctx, call(v, "key-running"), &answer{}, func(context.Context) (int, error) {
		t.Fatal("an expired key must not run the model again")
		return 0, nil
	}); !errors.Is(err, ErrKeyUsed) {
		t.Fatalf("reused key = %v, want ErrKeyUsed", err)
	}

	// A failed call frees the key: the retry with the same key runs and is charged once.
	failOnce := true
	run := func(context.Context) (int, error) {
		if failOnce {
			failOnce = false
			return 0, fmt.Errorf("provider down: %w", ErrUnavailable)
		}
		return 1, nil
	}
	if _, err := s.metered(ctx, call(v, "key-retry"), &answer{}, run); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("first try = %v", err)
	}
	if _, err := s.metered(ctx, call(v, "key-retry"), &answer{}, run); err != nil {
		t.Fatalf("retry = %v", err)
	}
	if len(w.spent) != 2 {
		t.Fatalf("spent = %v, want one charge for each successful key", w.spent)
	}
}

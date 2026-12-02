package aiassist

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/aicredits"
	"github.com/bengobox/projects-service/internal/platform/vera"
)

// fakeWallet is the prepaid AI credit wallet: a balance, an exemption, and the spends it took.
type fakeWallet struct {
	mu       sync.Mutex
	balance  int64
	exempt   bool
	checkErr error
	spent    []string
	checks   int
}

func (w *fakeWallet) Check(_ context.Context, _ uuid.UUID, units int64) (aicredits.Decision, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.checks++
	if w.checkErr != nil {
		return aicredits.Decision{}, w.checkErr
	}
	if w.exempt {
		return aicredits.Decision{Allowed: true, Exempt: true}, nil
	}
	if w.balance < units {
		return aicredits.Decision{Allowed: false, Reason: "insufficient_credits"}, nil
	}
	return aicredits.Decision{Allowed: true, BundleBalance: w.balance}, nil
}

func (w *fakeWallet) Consume(_ context.Context, _ uuid.UUID, units int64, key, _ string) (aicredits.Decision, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, k := range w.spent {
		if k == key {
			return aicredits.Decision{Allowed: true, Replayed: true}, nil
		}
	}
	if w.balance < units {
		return aicredits.Decision{Allowed: false, Reason: "insufficient_credits"}, nil
	}
	w.balance -= units
	w.spent = append(w.spent, key)
	return aicredits.Decision{Allowed: true}, nil
}

// fakeModel answers every task with a fixed answer or error and records what it was sent.
type fakeModel struct {
	mu     sync.Mutex
	answer string
	err    error
	calls  []vera.TaskInput
}

func (m *fakeModel) RunTask(_ context.Context, in vera.TaskInput) (vera.TaskResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, in)
	if m.err != nil {
		return vera.TaskResult{}, m.err
	}
	return vera.TaskResult{Answer: m.answer, TotalTokens: 120}, nil
}

// memAnswers is an in-memory AnswerCache.
type memAnswers struct {
	mu   sync.Mutex
	m    map[string][]byte
	keys map[string]string
}

func (c *memAnswers) Get(_ context.Context, key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.m[key]
	return b, ok
}

func (c *memAnswers) Set(_ context.Context, key string, val []byte, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string][]byte{}
	}
	c.m[key] = val
}

func (c *memAnswers) Claim(_ context.Context, key string) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys == nil {
		c.keys = map[string]string{}
	}
	switch c.keys[key] {
	case "running":
		return KeyRunning, nil
	case "used":
		return KeyUsed, nil
	}
	c.keys[key] = "running"
	return KeyClaimed, nil
}

func (c *memAnswers) Finish(_ context.Context, key string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ok {
		c.keys[key] = "used"
		return
	}
	delete(c.keys, key)
}

// memUsage records the usage rows.
type memUsage struct {
	mu   sync.Mutex
	rows []UsageInput
}

func (u *memUsage) Record(_ context.Context, in UsageInput) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.rows = append(u.rows, in)
	return nil
}

var errModelDown = errors.New("model down")

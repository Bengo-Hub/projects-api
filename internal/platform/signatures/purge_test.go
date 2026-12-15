package signatures

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func (f *fakeStore) Delete(_ context.Context, key string) error {
	f.deletes++
	if f.deletes <= f.delFailures {
		return errors.New("r2")
	}
	delete(f.objects, key)
	return nil
}

func shortPurgeBackoff(t *testing.T) {
	old := purgeBackoff
	purgeBackoff = time.Millisecond
	t.Cleanup(func() { purgeBackoff = old })
}

func TestPurgeDeletesOnlyTheTenantsCopies(t *testing.T) {
	shortPurgeBackoff(t)
	ctx, tenant, other, user := context.Background(), uuid.New(), uuid.New(), uuid.New()
	st := &fakeStore{remote: true, objects: map[string][]byte{}}
	s := newTestService(&fakeSource{png: tinyPNG, version: "v1"}, st)
	mine := s.Capture(ctx, tenant, user).Key
	theirs := s.Capture(ctx, other, user).Key
	st.delFailures = 1 // one passing storage error is retried

	if n := s.deleteCopies(ctx, tenant, map[string]bool{mine: true, theirs: true, "elsewhere/x.png": true}); n != 1 {
		t.Fatalf("deleted %d copies, want 1", n)
	}
	if _, left := st.objects[mine]; left {
		t.Fatal("the tenant's copy is still stored")
	}
	if _, left := st.objects[theirs]; !left {
		t.Fatal("another tenant's copy was deleted")
	}
}

func TestPurgeGivesUpOnAFailingStore(t *testing.T) {
	shortPurgeBackoff(t)
	ctx, tenant := context.Background(), uuid.New()
	st := &fakeStore{remote: true, objects: map[string][]byte{}, delFailures: 100}
	s := newTestService(&fakeSource{png: tinyPNG, version: "v1"}, st)
	key := s.Capture(ctx, tenant, uuid.New()).Key
	if n := s.deleteCopies(ctx, tenant, map[string]bool{key: true}); n != 0 || st.deletes != purgeAttempts {
		t.Fatalf("deleted %d after %d attempts, want 0 after %d", n, st.deletes, purgeAttempts)
	}
}

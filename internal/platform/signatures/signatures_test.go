package signatures

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Bengo-Hub/httpware/objectstore"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// A PNG signature followed by padding is enough for content sniffing.
var tinyPNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)

type fakeSource struct {
	png         []byte
	version     string
	err         error
	invalidated []string
}

func (f *fakeSource) UserSignatureInTenant(context.Context, string, string) ([]byte, string, error) {
	return f.png, f.version, f.err
}
func (f *fakeSource) Invalidate(userID string) { f.invalidated = append(f.invalidated, userID) }

type fakeStore struct {
	remote  bool
	putErr  error
	objects map[string][]byte

	deletes, delFailures int
}

func (f *fakeStore) Remote() bool { return f.remote }
func (f *fakeStore) Key(owner objectstore.Owner, mediaType string, parts ...string) (string, error) {
	return "projects/" + owner.TenantID + "/" + mediaType + "/" + strings.Join(parts, "/"), nil
}
func (f *fakeStore) Put(_ context.Context, key string, data []byte, _ string) error {
	if f.putErr != nil {
		return f.putErr
	}
	f.objects[key] = data
	return nil
}
func (f *fakeStore) Get(_ context.Context, key string) ([]byte, string, error) {
	b, ok := f.objects[key]
	if !ok {
		return nil, "", objectstore.ErrNotFound
	}
	return b, "image/png", nil
}
func (f *fakeStore) Owned(key string) bool { return strings.HasPrefix(key, "projects/") }

func newTestService(src *fakeSource, st *fakeStore) *Service {
	return &Service{src: src, store: st, log: zap.NewNop()}
}

func TestCaptureKeepsAFixedCopy(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	src := &fakeSource{png: tinyPNG, version: "v7"}
	st := &fakeStore{remote: true, objects: map[string][]byte{}}
	s := newTestService(src, st)

	c := s.Capture(context.Background(), tenant, user)
	if c.Version != "v7" || c.Key == "" {
		t.Fatalf("copy = %+v, want version v7 and a key", c)
	}
	if !strings.Contains(c.Key, tenant.String()) || !strings.Contains(c.Key, objectstore.TypeSignatures) {
		t.Fatalf("key %q is not tenant-owned under signatures", c.Key)
	}
	if len(src.invalidated) != 1 || src.invalidated[0] != user.String() {
		t.Fatalf("metadata not refreshed before capture: %v", src.invalidated)
	}
	// The same version maps to the same object, so many approvals store one copy.
	if again := s.Capture(context.Background(), tenant, user); again.Key != c.Key {
		t.Fatalf("same version gave a new key: %q vs %q", again.Key, c.Key)
	}
	// The record prints its copy even after the user's signature changed.
	src.png, src.version = []byte("other"), "v8"
	if got := s.ForRecord(context.Background(), tenant, user, c); string(got) != string(tinyPNG) {
		t.Fatalf("ForRecord did not print the fixed copy")
	}
}

func TestCaptureWithoutSignatureOrStorage(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()

	none := newTestService(&fakeSource{}, &fakeStore{remote: true, objects: map[string][]byte{}})
	if c := none.Capture(context.Background(), tenant, user); c != (Copy{Unsigned: true}) {
		t.Fatalf("no signature should be recorded as unsigned, got %+v", c)
	}

	down := newTestService(&fakeSource{err: errors.New("auth-api down")}, &fakeStore{remote: true, objects: map[string][]byte{}})
	if c := down.Capture(context.Background(), tenant, user); c != (Copy{}) {
		t.Fatalf("auth-api down should give an empty copy, got %+v", c)
	}

	local := newTestService(&fakeSource{png: tinyPNG, version: "v1"}, &fakeStore{remote: false, objects: map[string][]byte{}})
	if c := local.Capture(context.Background(), tenant, user); c.Version != "v1" || c.Key != "" {
		t.Fatalf("local storage must keep no copy on disk, got %+v", c)
	}

	failing := newTestService(&fakeSource{png: tinyPNG, version: "v1"}, &fakeStore{remote: true, putErr: errors.New("r2"), objects: map[string][]byte{}})
	if c := failing.Capture(context.Background(), tenant, user); c.Version != "v1" || c.Key != "" {
		t.Fatalf("failed upload should keep the version only, got %+v", c)
	}

	var nilSvc *Service
	if c := nilSvc.Capture(context.Background(), tenant, user); c != (Copy{}) {
		t.Fatalf("nil service should give an empty copy")
	}
	if b := nilSvc.ForRecord(context.Background(), tenant, user, Copy{Key: "projects/x"}); b != nil {
		t.Fatalf("nil service should print blank")
	}
}

func TestForRecordFallsBackForOlderApprovals(t *testing.T) {
	tenant, user := uuid.New(), uuid.New()
	src := &fakeSource{png: tinyPNG, version: "v2"}
	st := &fakeStore{remote: true, objects: map[string][]byte{}}
	s := newTestService(src, st)

	if got := s.ForRecord(context.Background(), tenant, user, Copy{}); string(got) != string(tinyPNG) {
		t.Fatalf("an approval without a copy should print the current signature")
	}
	// A copy that cannot be read prints blank, never a different signature.
	if got := s.ForRecord(context.Background(), tenant, user, Copy{Version: "v1", Key: "projects/missing.png"}); got != nil {
		t.Fatalf("unreadable copy should print blank")
	}
	// A key this service does not own is never read.
	if got := s.ForRecord(context.Background(), tenant, user, Copy{Version: "v1", Key: "erp/other.png"}); got != nil {
		t.Fatalf("a foreign key should print blank")
	}
}

// An approval never shows a signature its approver did not use.
func TestForRecordNeverPrintsALaterSignature(t *testing.T) {
	ctx, tenant, user := context.Background(), uuid.New(), uuid.New()
	src := &fakeSource{}
	st := &fakeStore{remote: true, objects: map[string][]byte{}}
	s := newTestService(src, st)

	// Approved without a signature, which is saved afterwards.
	rec := s.Capture(ctx, tenant, user).Metadata(map[string]any{"note": "kept"})
	src.png, src.version = tinyPNG, "v1"
	if got := s.ForRecord(ctx, tenant, user, FromMetadata(rec)); got != nil {
		t.Fatalf("an unsigned approval printed a signature saved later")
	}

	// The copy could not be stored: prints only while the version is unchanged.
	st.putErr = errors.New("r2")
	rec = s.Capture(ctx, tenant, user).Metadata(rec)
	if got := s.ForRecord(ctx, tenant, user, FromMetadata(rec)); string(got) != string(tinyPNG) {
		t.Fatalf("the same version should still print")
	}
	src.version = "v2"
	if got := s.ForRecord(ctx, tenant, user, FromMetadata(rec)); got != nil {
		t.Fatalf("a replaced signature printed on an older approval")
	}
}

type slowSource struct{ release chan struct{} }

func (f slowSource) UserSignatureInTenant(context.Context, string, string) ([]byte, string, error) {
	<-f.release // like the auth client, ignores the caller's deadline
	return tinyPNG, "v1", nil
}
func (slowSource) Invalidate(string) {}

func TestCaptureStopsWaitingForASlowAuthAPI(t *testing.T) {
	old := lookupTimeout
	lookupTimeout = 20 * time.Millisecond
	src := slowSource{release: make(chan struct{})}
	t.Cleanup(func() { lookupTimeout = old; close(src.release) })
	s := &Service{src: src, log: zap.NewNop()}

	done := make(chan Copy, 1)
	go func() { done <- s.Capture(context.Background(), uuid.New(), uuid.New()) }()
	select {
	case c := <-done:
		if c != (Copy{}) {
			t.Fatalf("an unanswered lookup is not a signature or an unsigned approval: %+v", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the approval waited on auth-api past its limit")
	}
}

func TestUnsignedMarkerIsReplacedAndCleared(t *testing.T) {
	m := Copy{Unsigned: true}.Metadata(nil)
	if !FromMetadata(m).Unsigned || Signed(m) {
		t.Fatalf("marker = %v", m)
	}
	if again := (Copy{Version: "v1", Key: "k"}).Metadata(m); again[MetaUnsigned] != nil || !Signed(again) {
		t.Fatalf("signing must remove the marker: %v", again)
	}
	if cleared := (Copy{}).Metadata(m); len(cleared) != 0 {
		t.Fatalf("a fresh copy of the record must carry no marker: %v", cleared)
	}
}

func TestMetadataRoundTrip(t *testing.T) {
	existing := map[string]any{"note": "kept"}
	m := Copy{Version: "v3", Key: "projects/k.png"}.Metadata(existing)
	if m["note"] != "kept" || len(existing) != 1 {
		t.Fatalf("existing metadata must be kept and not mutated: %v / %v", m, existing)
	}
	if got := FromMetadata(m); got.Version != "v3" || got.Key != "projects/k.png" || !Signed(m) {
		t.Fatalf("round trip = %+v", got)
	}
	if got := (Copy{}).Metadata(existing); len(got) != 1 {
		t.Fatalf("an empty copy leaves unsigned metadata as is")
	}
	// Approved again without a signature: the old one must not stay on the record.
	cleared := (Copy{}).Metadata(m)
	if Signed(cleared) || cleared[MetaKey] != nil || cleared["note"] != "kept" {
		t.Fatalf("an empty copy should clear an earlier signature: %v", cleared)
	}
	if !Signed(m) {
		t.Fatalf("clearing must not mutate the input")
	}
}

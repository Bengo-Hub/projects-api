// Package signatures puts users' saved signatures on projects approvals and their PDFs.
//
// auth-api owns one signature per user. When someone approves a change request or a tender
// section, Capture reads their current signature through the shared auth-client and keeps a fixed
// private copy in this service's own object storage (httpware objectstore, tenant-owned key, media
// type signatures). The approval record keeps only the copy's key and the signature version in its
// metadata, so a later change of the user's signature never alters something they already signed.
// A PDF prints that copy; an older approval without one falls back to the user's current
// signature. No signature bytes go into the database or onto local disk (copies are made only when
// object storage is remote). A missing signature, or auth-api or storage being unreachable, never
// fails the caller: the approval goes ahead unsigned and the PDF prints a blank signature line.
package signatures

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/objectstore"
	authclient "github.com/Bengo-Hub/shared-auth-client"
	sharedevents "github.com/Bengo-Hub/shared-events"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

// Metadata keys written on an approval record (project_change_requests.metadata,
// tender_sections.metadata).
const (
	MetaVersion = "signature_version"
	MetaKey     = "signature_key"
	// MetaUnsigned marks an approval by someone who had no saved signature, so one they save later
	// never appears on it. An approval made before signatures were recorded has no marker.
	MetaUnsigned = "signature_unsigned"
)

// lookupTimeout bounds one auth-api or storage call so an approval or a PDF never waits long. The
// auth-client retries a few times with jittered backoff and ignores the caller's deadline (its
// lookups are shared), so fetch stops waiting on its own; a late answer still warms the cache. A
// variable so tests can shorten it.
var lookupTimeout = 5 * time.Second

// source is the part of authclient.SignatureClient this package uses (a fake in tests).
type source interface {
	UserSignatureInTenant(ctx context.Context, tenantID, userID string) ([]byte, string, error)
	Invalidate(userID string)
}

// blobStore is the part of objectstore.Store this package uses.
type blobStore interface {
	Remote() bool
	Key(owner objectstore.Owner, mediaType string, parts ...string) (string, error)
	Put(ctx context.Context, key string, data []byte, contentType string) error
	Get(ctx context.Context, ref string) ([]byte, string, error)
	Owned(ref string) bool
	Delete(ctx context.Context, ref string) error
}

// Service fetches and copies signatures. A nil *Service is valid and always answers "no
// signature", which is what a deployment without INTERNAL_SERVICE_KEY gets.
type Service struct {
	src   source
	store blobStore
	log   *zap.Logger
}

// New builds the service for auth-api at authURL with the internal service key and this service's
// object store. It answers nil when the URL or key is missing. A store that is nil or not remote
// (no bucket configured) disables the fixed copies; approvals then record only the version.
func New(authURL, apiKey string, store *objectstore.Store, log *zap.Logger) *Service {
	if strings.TrimSpace(authURL) == "" || strings.TrimSpace(apiKey) == "" {
		return nil
	}
	if log == nil {
		log = zap.NewNop()
	}
	s := &Service{src: authclient.NewSignatureClient(authURL, apiKey, nil), log: log.Named("signatures")}
	if store != nil {
		s.store = store
	}
	return s
}

// Copy is what an approval records about the approver's signature.
type Copy struct {
	Version  string // auth-api version at sign-off; "" when the approver had none
	Key      string // this service's fixed private copy; "" when no copy could be kept
	Unsigned bool   // auth-api confirmed the approver had no saved signature at sign-off
}

// Metadata merges the copy into an approval record's metadata and answers a new map, leaving
// existing untouched. An empty copy removes any signature an earlier approval of the same record
// left behind, so a record approved again unsigned never prints the old signature. existing is
// answered as is when there is nothing to add or remove.
func (c Copy) Metadata(existing map[string]any) map[string]any {
	_, hadVersion := existing[MetaVersion]
	_, hadKey := existing[MetaKey]
	_, hadUnsigned := existing[MetaUnsigned]
	if c.Version == "" && !c.Unsigned && !hadVersion && !hadKey && !hadUnsigned {
		return existing
	}
	out := make(map[string]any, len(existing)+2)
	for k, v := range existing {
		out[k] = v
	}
	delete(out, MetaVersion)
	delete(out, MetaKey)
	delete(out, MetaUnsigned)
	if c.Version != "" {
		out[MetaVersion] = c.Version
	} else if c.Unsigned {
		out[MetaUnsigned] = true
	}
	if c.Version != "" && c.Key != "" {
		out[MetaKey] = c.Key
	}
	return out
}

// FromMetadata reads a copy back from an approval record's metadata.
func FromMetadata(m map[string]any) Copy {
	var c Copy
	if v, ok := m[MetaVersion].(string); ok {
		c.Version = v
	}
	if v, ok := m[MetaKey].(string); ok {
		c.Key = v
	}
	c.Unsigned, _ = m[MetaUnsigned].(bool)
	return c
}

// Signed reports whether the record's metadata says the approver signed.
func Signed(m map[string]any) bool { return FromMetadata(m).Version != "" }

// Capture reads the approver's current signature and keeps a fixed private copy of it. It drops
// the cached metadata first, so a signature saved a moment ago (the approve dialog saves it just
// before approving) is seen. The copy's key is derived from the user and version, so approving
// many records with the same signature stores one object. Never fails: a user without a signature
// answers an Unsigned copy, an unreachable auth-api an empty one, and a failed upload the version
// without a key.
func (s *Service) Capture(ctx context.Context, tenantID, userID uuid.UUID) Copy {
	if s == nil || userID == uuid.Nil {
		return Copy{}
	}
	s.src.Invalidate(userID.String())
	png, version, err := s.fetch(ctx, tenantID, userID)
	if err != nil {
		return Copy{}
	}
	if version == "" || len(png) == 0 {
		return Copy{Unsigned: true}
	}
	c := Copy{Version: version}
	if s.store == nil || !s.store.Remote() || tenantID == uuid.Nil {
		return c
	}
	if http.DetectContentType(png) != "image/png" {
		s.log.Warn("signature from auth-api is not a PNG; no copy kept", zap.String("user_id", userID.String()))
		return c
	}
	sum := sha256.Sum256([]byte(version))
	key, err := s.store.Key(objectstore.Owner{TenantID: tenantID.String()}, objectstore.TypeSignatures,
		userID.String(), hex.EncodeToString(sum[:16])+".png")
	if err != nil {
		s.log.Warn("signature copy key", zap.Error(err))
		return c
	}
	pctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	if err := s.store.Put(pctx, key, png, "image/png"); err != nil {
		s.log.Warn("signature copy upload failed; the record keeps the version only",
			zap.String("tenant_id", tenantID.String()), zap.String("user_id", userID.String()), zap.Error(err))
		return c
	}
	c.Key = key
	return c
}

// ForRecord answers the PNG to print for an approval: the fixed copy when the record has one. A
// record with only a version (its copy could not be stored) prints the user's current signature
// while that is still the version they signed with. A record with nothing on it (approved before
// signatures were recorded, or while auth-api was unreachable) prints their current signature.
// Anything else, such as an unsigned approval or an unreadable copy, prints blank rather than a
// signature the approver did not use. nil means a blank line.
func (s *Service) ForRecord(ctx context.Context, tenantID, userID uuid.UUID, c Copy) []byte {
	if s == nil || c.Unsigned {
		return nil
	}
	if c.Key != "" {
		if s.store == nil || !s.store.Owned(c.Key) {
			return nil
		}
		gctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		b, _, err := s.store.Get(gctx, c.Key)
		if err != nil {
			s.log.Warn("signature copy read failed; the line prints blank", zap.String("key", c.Key), zap.Error(err))
			return nil
		}
		return b
	}
	if userID == uuid.Nil {
		return nil
	}
	png, version, err := s.fetch(ctx, tenantID, userID)
	if err != nil || (c.Version != "" && c.Version != version) {
		return nil
	}
	return png
}

// fetch asks for the user's current signature, waiting at most lookupTimeout. No signature is not
// an error: it answers an empty version.
func (s *Service) fetch(ctx context.Context, tenantID, userID uuid.UUID) ([]byte, string, error) {
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	tenant := ""
	if tenantID != uuid.Nil {
		tenant = tenantID.String()
	}
	type answer struct {
		png     []byte
		version string
		err     error
	}
	done := make(chan answer, 1)
	go func() {
		png, version, err := s.src.UserSignatureInTenant(lctx, tenant, userID.String())
		done <- answer{png, version, err}
	}()
	var a answer
	select {
	case a = <-done:
	case <-lctx.Done():
		a.err = lctx.Err()
	}
	if a.err != nil {
		s.log.Warn("signature lookup failed; carrying on without it",
			zap.String("tenant_id", tenant), zap.String("user_id", userID.String()), zap.Error(a.err))
		return nil, "", a.err
	}
	return a.png, a.version, nil
}

// SubscribeInvalidation drops a user's cached signature metadata on every replica when auth-api
// publishes auth.user.signature_updated. It is a plain core NATS subscription, not a durable queue
// consumer, because each pod holds its own cache and every pod must hear the event. A pod that
// misses one (restart, network blip) still refreshes within the client's metadata TTL. Fixed
// copies on approvals are never touched by it.
func SubscribeInvalidation(nc *nats.Conn, log *zap.Logger) (*nats.Subscription, error) {
	if nc == nil {
		return nil, nil
	}
	if log == nil {
		log = zap.NewNop()
	}
	log = log.Named("signatures")
	return nc.Subscribe(authclient.EventUserSignatureUpdated, func(m *nats.Msg) {
		evt, err := sharedevents.FromJSON(m.Data)
		if err != nil {
			log.Warn("bad signature event", zap.Error(err))
			return
		}
		userID := ""
		if v, ok := evt.Payload["user_id"].(string); ok {
			userID = strings.TrimSpace(v)
		}
		if userID == "" && evt.AggregateID != uuid.Nil {
			userID = evt.AggregateID.String()
		}
		if userID != "" {
			authclient.InvalidateUserSignature(userID)
		}
	})
}

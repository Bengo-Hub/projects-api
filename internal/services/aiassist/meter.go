package aiassist

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// answerTTL is how long a request key's answer is kept, so a retried request gets the same answer
// without a second model call or a second charge.
const answerTTL = 24 * time.Hour

// keyRunTTL bounds a claim on a request key while its model call runs; keyUsedTTL is how long a
// finished key stays marked used after its answer expired, so reusing it is refused instead of
// buying a model call that the wallet would not charge again.
const (
	keyRunTTL  = 2 * time.Minute
	keyUsedTTL = 30 * 24 * time.Hour
)

// Key claim states.
const (
	KeyClaimed = iota // this request owns the key and runs the model
	KeyRunning        // another request with the key is running
	KeyUsed           // the key finished earlier
)

// AnswerCache keeps the answer of each paid request key and guards the key while it runs.
type AnswerCache interface {
	Get(ctx context.Context, key string) ([]byte, bool)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration)
	// Claim marks the key running when it is free (KeyClaimed), else reports KeyRunning or KeyUsed.
	Claim(ctx context.Context, key string) (int, error)
	// Finish marks the key used (ok) or frees it again (a failed call, so it can be retried).
	Finish(ctx context.Context, key string, ok bool)
}

// redisAnswers is the Redis AnswerCache. A Redis failure reads as a miss and a skipped write: the
// wallet's own key still keeps the charge to one.
type redisAnswers struct{ rdb redis.UniversalClient }

// NewRedisAnswerCache returns the Redis cache, or nil without Redis. It takes the concrete client
// so a nil client stays a nil cache (a nil *redis.Client in an interface would not).
func NewRedisAnswerCache(rdb *redis.Client) AnswerCache {
	if rdb == nil {
		return nil
	}
	return &redisAnswers{rdb: rdb}
}

func (c *redisAnswers) Get(ctx context.Context, key string) ([]byte, bool) {
	b, err := c.rdb.Get(ctx, "projects:ai:answer:"+key).Bytes()
	return b, err == nil
}

func (c *redisAnswers) Set(ctx context.Context, key string, val []byte, ttl time.Duration) {
	_ = c.rdb.Set(ctx, "projects:ai:answer:"+key, val, ttl).Err()
}

func (c *redisAnswers) Claim(ctx context.Context, key string) (int, error) {
	k := "projects:ai:key:" + key
	ok, err := c.rdb.SetNX(ctx, k, "running", keyRunTTL).Result()
	if err != nil {
		return 0, err
	}
	if ok {
		return KeyClaimed, nil
	}
	if v, err := c.rdb.Get(ctx, k).Result(); err == nil && v == "used" {
		return KeyUsed, nil
	}
	return KeyRunning, nil
}

func (c *redisAnswers) Finish(ctx context.Context, key string, ok bool) {
	k := "projects:ai:key:" + key
	if ok {
		_ = c.rdb.Set(ctx, k, "used", keyUsedTTL).Err()
		return
	}
	_ = c.rdb.Del(ctx, k).Err()
}

var requestKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,100}$`)

// RequestKey is the caller's Idempotency-Key when it is well formed, otherwise a new one, so a
// request without a key is simply never a repeat.
func RequestKey(header string) string {
	if requestKeyPattern.MatchString(header) {
		return header
	}
	return uuid.NewString()
}

// creditKey is the wallet key of one request: feature, the record it is about, the user and the
// request key. subscriptions-api keeps keys per tenant wallet, so tenants never collide.
func creditKey(f Feature, ref string, user uuid.UUID, requestKey string) string {
	return fmt.Sprintf("projects:ai:%s:%s:%s:%s", f, ref, user, requestKey)
}

// paidCall is one metered AI call.
type paidCall struct {
	Viewer      Viewer
	ProjectID   *uuid.UUID
	Feature     Feature
	Key         string
	Description string
}

// cacheKey scopes the kept answer to the tenant, so one tenant's request key never reads another's.
func (c paidCall) cacheKey() string { return c.Viewer.TenantID.String() + ":" + c.Key }

// metered runs fn, the model call, at most once per key and pays for it once:
//
//  1. a key already answered returns the kept answer, with no model call and no charge;
//  2. the wallet is checked for the call's credits; a refusal is a CreditError and the model never
//     runs, and an unreadable wallet is ErrCreditsUnknown (fail closed);
//  3. fn runs; when it fails nothing is charged;
//  4. the credits are spent under the key (an exempt tenant spends nothing). A replayed key is not
//     charged again; a spend refused in a race since the check withholds the answer.
//
// Every outcome is written to the usage log. out must be a pointer; fn fills it and returns the
// tokens marketflow-ai reported, and on a repeat the kept answer is decoded into it.
func (s *Service) metered(ctx context.Context, c paidCall, out any, fn func(ctx context.Context) (int, error)) (credits Credits, err error) {
	if s.answers != nil {
		if b, ok := s.answers.Get(ctx, c.cacheKey()); ok && json.Unmarshal(b, out) == nil {
			return Credits{Replayed: true}, nil
		}
		// One model call per key: a second request with the key while the first runs is refused,
		// and a key whose answer expired is not run again. Without Redis the wallet's own key still
		// keeps the charge to one.
		state, cerr := s.answers.Claim(ctx, c.cacheKey())
		switch {
		case cerr != nil:
			s.log.Warn("ai request key claim failed", zap.Error(cerr))
		case state == KeyRunning:
			return Credits{}, ErrInFlight
		case state == KeyUsed:
			return Credits{}, ErrKeyUsed
		default:
			defer func() { s.answers.Finish(context.WithoutCancel(ctx), c.cacheKey(), err == nil) }()
		}
	}
	price := s.creditsPerCall
	check, err := s.wallet.Check(ctx, c.Viewer.TenantID, price)
	if err != nil {
		s.log.Warn("ai credit check failed", zap.String("feature", string(c.Feature)), zap.Error(err))
		s.logUsage(ctx, c, usageRow{Status: "refused", Reason: "credits_unknown"})
		return Credits{}, fmt.Errorf("%w: %v", ErrCreditsUnknown, err)
	}
	if !check.Allowed {
		reason := reasonOr(check.Reason)
		s.logUsage(ctx, c, usageRow{Status: "refused", Reason: reason})
		return Credits{}, &CreditError{Reason: reason}
	}
	tokens, err := fn(ctx)
	if err != nil {
		s.logUsage(ctx, c, usageRow{Status: "failed", Reason: "ai_unavailable", Tokens: tokens})
		return Credits{}, err
	}
	credits = Credits{Exempt: check.Exempt}
	if !check.Exempt {
		spent, err := s.wallet.Consume(ctx, c.Viewer.TenantID, price, c.Key, c.Description)
		if err != nil {
			s.log.Warn("ai credit spend failed, answer withheld", zap.String("feature", string(c.Feature)), zap.Error(err))
			s.logUsage(ctx, c, usageRow{Status: "refused", Reason: "credits_unknown", Tokens: tokens})
			return Credits{}, fmt.Errorf("%w: %v", ErrCreditsUnknown, err)
		}
		if !spent.Allowed {
			reason := reasonOr(spent.Reason)
			s.logUsage(ctx, c, usageRow{Status: "refused", Reason: reason, Tokens: tokens})
			return Credits{}, &CreditError{Reason: reason}
		}
		credits.Exempt, credits.Replayed = spent.Exempt, spent.Replayed
		if !spent.Exempt && !spent.Replayed {
			credits.Charged = price
		}
	}
	s.logUsage(ctx, c, usageRow{Status: "completed", Tokens: tokens, Credits: credits})
	if s.answers != nil {
		if b, err := json.Marshal(out); err == nil {
			s.answers.Set(context.WithoutCancel(ctx), c.cacheKey(), b, answerTTL)
		}
	}
	return credits, nil
}

func reasonOr(r string) string {
	if r == "" {
		return "insufficient_credits"
	}
	return r
}

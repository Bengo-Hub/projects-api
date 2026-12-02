// Package aicredits reads and spends a tenant's prepaid AI credits in subscriptions-api, the one
// ledger the fleet keeps for them (service tag ai_credits; ticketing-api, marketflow-ai and
// notifications-api use the same routes). projects-api keeps no balance of its own.
//
//   - GET  /api/v1/s2s/credits/ai_credits/check?tenant_id=&units=  (nothing is spent)
//   - POST /api/v1/s2s/credits/ai_credits/consume {tenant_id, units, key, description}
//
// subscriptions-api decides the exemption (only the platform owner's tenant is free for AI), so
// there is no local exemption check. A spend is idempotent on its key, sent also as
// Idempotency-Key so the shared client may retry it safely.
package aicredits

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// service is the subscriptions-api metered service of the prepaid AI credit wallet.
const service = "ai_credits"

// Decision is subscriptions-api's answer to a check or a spend. Exempt tenants are allowed and
// nothing is written. Reason explains a refusal (insufficient_credits, no_subscription,
// service_not_activated). Replayed means the key was already spent, so nothing was charged again.
type Decision struct {
	Allowed       bool   `json:"allowed"`
	Exempt        bool   `json:"exempt"`
	Reason        string `json:"reason"`
	Replayed      bool   `json:"replayed"`
	BundleBalance int64  `json:"bundle_balance"`
	QuotaBalance  int64  `json:"quota_balance"`
}

// Client calls subscriptions-api with the shared INTERNAL_SERVICE_KEY.
type Client struct {
	apiKey string
	sc     *serviceclient.Client
}

// NewClient builds the client.
func NewClient(baseURL, apiKey string, log *zap.Logger) *Client {
	if strings.TrimSpace(baseURL) == "" {
		return &Client{apiKey: apiKey}
	}
	cfg := serviceclient.DefaultConfig(strings.TrimSuffix(baseURL, "/"), "subscriptions-api", log.Named("aicredits"))
	cfg.Timeout = 5 * time.Second
	cfg.MaxElapsedTime = 8 * time.Second
	return &Client{apiKey: apiKey, sc: serviceclient.New(cfg)}
}

func (c *Client) ready() error {
	if c == nil || c.sc == nil || c.apiKey == "" {
		return errors.New("aicredits: SUBSCRIPTIONS_SERVICE_URL or INTERNAL_SERVICE_KEY is not configured")
	}
	return nil
}

// Check reports whether units would fit the tenant's AI credits now, spending nothing.
func (c *Client) Check(ctx context.Context, tenantID uuid.UUID, units int64) (Decision, error) {
	if err := c.ready(); err != nil {
		return Decision{}, err
	}
	q := url.Values{"tenant_id": {tenantID.String()}, "units": {fmt.Sprint(units)}}
	resp, err := c.sc.Get(ctx, "/api/v1/s2s/credits/"+service+"/check?"+q.Encode(), map[string]string{"X-API-Key": c.apiKey})
	if err != nil {
		return Decision{}, fmt.Errorf("aicredits: check: %w", err)
	}
	if !resp.IsSuccess() {
		return Decision{}, fmt.Errorf("aicredits: check: status %d", resp.StatusCode)
	}
	var d Decision
	if err := resp.DecodeJSON(&d); err != nil {
		return Decision{}, fmt.Errorf("aicredits: check decode: %w", err)
	}
	return d, nil
}

// Consume spends units under key. A repeat of the same key charges nothing and answers Replayed.
func (c *Client) Consume(ctx context.Context, tenantID uuid.UUID, units int64, key, description string) (Decision, error) {
	if err := c.ready(); err != nil {
		return Decision{}, err
	}
	if key == "" {
		return Decision{}, errors.New("aicredits: a spend key is required")
	}
	body := map[string]any{"tenant_id": tenantID.String(), "units": units, "key": key, "description": description}
	resp, err := c.sc.Post(ctx, "/api/v1/s2s/credits/"+service+"/consume", body,
		map[string]string{"X-API-Key": c.apiKey, "Idempotency-Key": key})
	if err != nil {
		return Decision{}, fmt.Errorf("aicredits: consume: %w", err)
	}
	if !resp.IsSuccess() {
		return Decision{}, fmt.Errorf("aicredits: consume: status %d", resp.StatusCode)
	}
	var d Decision
	if err := resp.DecodeJSON(&d); err != nil {
		return Decision{}, fmt.Errorf("aicredits: consume decode: %w", err)
	}
	return d, nil
}

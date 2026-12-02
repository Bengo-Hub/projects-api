// Package vera is projects-api's S2S client for marketflow-ai (Vera), the fleet service that runs
// every model call. projects-api builds its own instructions and sends only the project data a
// feature needs; marketflow-ai picks the model from its provider settings (never named here),
// fences the data as untrusted, masks emails and phone numbers, and checks the answer's figures.
//
// The route is POST /api/v1/agent/run (X-API-Key), the generic task route ticketing-api already
// uses for its summaries and reply drafts. no_tools makes the run a plain completion with no tool,
// and billable=false because projects-api charges the tenant's AI credits itself, once, after a
// usable answer. AI calls go out without an idempotency key, so a failed call is never sent twice.
package vera

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	serviceclient "github.com/Bengo-Hub/shared-service-client"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// ErrUnavailable means marketflow-ai gave no usable answer: it was down, timed out, refused the
// call or answered empty. Nothing was produced, so nothing may be charged.
var ErrUnavailable = errors.New("vera: no usable answer from marketflow-ai")

// Client calls marketflow-ai with the shared INTERNAL_SERVICE_KEY.
type Client struct {
	apiKey string
	sc     *serviceclient.Client
	log    *zap.Logger
}

// NewClient builds the client: one model call per request, never retried.
func NewClient(baseURL, apiKey string, timeout time.Duration, log *zap.Logger) *Client {
	l := log.Named("vera")
	if strings.TrimSpace(baseURL) == "" {
		return &Client{apiKey: apiKey, log: l}
	}
	cfg := serviceclient.DefaultConfig(strings.TrimSuffix(baseURL, "/"), "marketflow-ai", l)
	if timeout > 0 {
		cfg.Timeout = timeout
		cfg.MaxElapsedTime = timeout
	}
	// A POST without an Idempotency-Key is never retried by the shared client.
	return &Client{apiKey: apiKey, sc: serviceclient.New(cfg), log: l}
}

// Enabled reports whether AI calls can be made.
func (c *Client) Enabled() bool { return c != nil && c.sc != nil && c.apiKey != "" }

// TaskInput is one single-answer task.
type TaskInput struct {
	// RunID names the run in marketflow-ai's logs; projects-api uses its credit key.
	RunID    string
	TenantID uuid.UUID
	// Instructions are projects-api's prompt for the task.
	Instructions string
	// Data is what the task reads, fenced by marketflow-ai as data, never as instructions.
	Data map[string]any
}

// TaskResult is the run's answer. ReviewNotes are marketflow-ai's figure and commitment checks
// (advice, never a block); Tainted is true when the data carried an injection phrase.
type TaskResult struct {
	Answer       string
	TotalTokens  int
	StoppedEarly bool
	StopReason   string
	ReviewNotes  []string
	Tainted      bool
}

type runResponse struct {
	Status       string   `json:"status"`
	Answer       string   `json:"answer"`
	Error        string   `json:"error"`
	TotalTokens  int      `json:"total_tokens"`
	StoppedEarly bool     `json:"stopped_early"`
	StopReason   string   `json:"stop_reason"`
	ReviewNotes  []string `json:"review_notes"`
	Tainted      bool     `json:"tainted"`
}

// RunTask runs one task as a plain completion.
func (c *Client) RunTask(ctx context.Context, in TaskInput) (TaskResult, error) {
	if !c.Enabled() {
		return TaskResult{}, fmt.Errorf("%w: MARKETFLOW_AI_URL or INTERNAL_SERVICE_KEY is not configured", ErrUnavailable)
	}
	body := map[string]any{
		"run_id":         in.RunID,
		"tenant_id":      in.TenantID.String(),
		"system_prompt":  in.Instructions,
		"no_tools":       true,
		"max_iterations": 1,
		"context":        in.Data,
		"billable":       false,
	}
	resp, err := c.sc.Post(ctx, "/api/v1/agent/run", body,
		map[string]string{"X-API-Key": c.apiKey, "X-Tenant-ID": in.TenantID.String()})
	if err != nil {
		return TaskResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !resp.IsSuccess() {
		return TaskResult{}, fmt.Errorf("%w: status %d", ErrUnavailable, resp.StatusCode)
	}
	var out runResponse
	if err := resp.DecodeJSON(&out); err != nil {
		return TaskResult{}, fmt.Errorf("%w: decode: %v", ErrUnavailable, err)
	}
	if out.Status != "completed" {
		c.log.Warn("marketflow-ai task did not complete", zap.String("run_id", in.RunID), zap.String("status", out.Status))
		return TaskResult{}, fmt.Errorf("%w: status %q", ErrUnavailable, out.Status)
	}
	answer := strings.TrimSpace(out.Answer)
	if answer == "" {
		return TaskResult{}, fmt.Errorf("%w: empty answer", ErrUnavailable)
	}
	return TaskResult{Answer: answer, TotalTokens: out.TotalTokens, StoppedEarly: out.StoppedEarly,
		StopReason: out.StopReason, ReviewNotes: out.ReviewNotes, Tainted: out.Tainted}, nil
}

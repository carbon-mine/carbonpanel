// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"text/template"
	"time"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/egress"
	"github.com/google/uuid"
)

// Builds, signs, and delivers HTTP webhooks for server events
// NOTE: Concurrency is a scheduler concern, this is sync!

// Controls a single webhook delivery - built from json config blob on webhook task
type Config struct {
	URL             string            `json:"url"`
	Secret          string            `json:"secret"`
	PayloadTemplate string            `json:"payload_template"`
	Headers         map[string]string `json:"headers"`
	MaxRetries      int               `json:"max_retries"`
	RetryDelayMs    int               `json:"retry_delay_ms"`
	TimeoutMs       int               `json:"timeout_ms"`
}

// A single delivery attempt outcome
type Result struct {
	Success      bool
	ResponseCode int
	ResponseBody string
	ErrorMessage string
	DurationMs   int64
	Attempts     int
}

// Canonical event data fed into payload templates
type Payload struct {
	Event     string         `json:"event"`
	Timestamp time.Time      `json:"timestamp"`
	Server    *ServerPayload `json:"server,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Server snapshot embedded in a webhook payload
type ServerPayload struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	MCVersion  string `json:"mc_version"`
	ModLoader  string `json:"mod_loader"`
	Players    int    `json:"players_online"`
	MaxPlayers int    `json:"max_players"`
	Port       int    `json:"port"`
}

const (
	// MaxRetryAttempts is the ceiling on delivery attempts (initial try plus
	// retries) enforced both at configuration time and at delivery time.
	MaxRetryAttempts = maxRetryAttempts
	// maxRetryAttempts is the ceiling on delivery attempts (initial try plus
	// retries). cfg.MaxRetries is user-supplied and was previously unbounded.
	//
	// The ceiling matters because the backoff delay below is exponential in
	// the attempt number: `1 << (attempt-1)` overflows int64 once the shift
	// reaches 63, producing a NEGATIVE duration. time.After with a negative
	// duration fires immediately, so an unbounded MaxRetries silently turns
	// the backoff into a tight retry loop against the target endpoint.
	maxRetryAttempts = 6

	// maxBackoff caps any single backoff delay, independently of the attempt
	// number, so a large configured base delay or attempt count can never
	// produce an unbounded or negative wait.
	maxBackoff = 30 * time.Second

	// defaultRetryBaseMs is used when cfg.RetryDelayMs is unset.
	defaultRetryBaseMs = 1000
)

// computeBackoff returns the delay before the given retry attempt.
//
// attempt is 1-based (the delay before the 2nd delivery). The result is
// always finite, non-negative and <= maxBackoff, so the retry loop cannot
// degenerate into a storm or hang.
func computeBackoff(attempt int, baseMs int) time.Duration {
	if baseMs <= 0 {
		baseMs = defaultRetryBaseMs
	}
	delay := time.Duration(baseMs) * time.Millisecond
	// Grow exponentially while the shift stays inside int64. Guarding the
	// shift itself is what prevents the overflow, rather than hoping the
	// attempt count is small.
	for i := 1; i < attempt; i++ {
		if delay >= maxBackoff/2 {
			return maxBackoff
		}
		delay *= 2
	}
	if delay > maxBackoff {
		return maxBackoff
	}
	return delay
}

// backoffJitter spreads retries so concurrent deliveries to the same target do
// not synchronise into a thundering herd. Returns a fraction in [0,1).
//
// math/rand/v2 is used because its global source is safe for concurrent use
// and does not require seeding; seeding a package-level rand from a fixed
// value (the classic `rand.Seed(1)`) would make the jitter deterministic and
// defeat the purpose entirely.
func backoffJitter() float64 {
	return rand.Float64()
}

// Renders the payload, signs it, POSTs it, and retries on failure - returned res reflects final attempt made
func Deliver(ctx context.Context, cfg Config, payload *Payload) Result {
	start := time.Now()
	// Clamp the retry count BEFORE incrementing. cfg.MaxRetries is user-supplied
	// and unbounded, so `MaxRetries + 1` overflows int64 for values near
	// MaxInt64 and yields a negative attempt count - which made the delivery
	// loop below never execute and reported zero attempts with no error.
	retries := cfg.MaxRetries
	if retries < 0 {
		retries = 0
	}
	if retries > MaxRetryAttempts-1 {
		retries = MaxRetryAttempts - 1
	}
	maxAttempts := retries + 1
	retryBaseMs := cfg.RetryDelayMs
	if retryBaseMs <= 0 {
		retryBaseMs = defaultRetryBaseMs
	}

	// The receiver is the operator-configured webhook URL, which is also the
	// explicit grant. Bind it once so every attempt uses the same policy.
	receiverPolicy := egress.WebhookEgressPolicy(cfg.URL)

	var last Result
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		last = deliverOnce(ctx, cfg, payload, receiverPolicy)
		last.Attempts = attempt
		if last.Success {
			break
		}
		if attempt == maxAttempts {
			break
		}
		// Exponential backoff with jitter, bounded by computeBackoff.
		delay := computeBackoff(attempt, retryBaseMs)
		// Apply up to +25% jitter so simultaneous deliveries to the same
		// target do not retry in lockstep. The jitter is proportional, so it
		// can never exceed the cap by more than a quarter.
		jittered := time.Duration(float64(delay) * (1 + 0.25*backoffJitter()))
		if jittered > maxBackoff {
			jittered = maxBackoff
		}
		select {
		case <-ctx.Done():
			last.ErrorMessage = ctx.Err().Error()
			last.DurationMs = time.Since(start).Milliseconds()
			return last
		case <-time.After(jittered):
		}
	}
	last.DurationMs = time.Since(start).Milliseconds()
	return last
}

func deliverOnce(ctx context.Context, cfg Config, payload *Payload, receiverPolicy egress.EgressPolicy) Result {
	start := time.Now()
	result := Result{}

	body, err := renderBody(cfg, payload)
	if err != nil {
		result.ErrorMessage = err.Error()
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}

	timeout := time.Duration(cfg.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	// Reject a receiver outside the explicit grant before building a request.
	// The failure is counted as a normal attempt, preserving retry semantics.
	if _, err := egress.ValidateURLForEgress(cfg.URL, receiverPolicy); err != nil {
		result.ErrorMessage = fmt.Sprintf("webhook egress policy blocked receiver %s: %v",
			egress.RedactURL(cfg.URL), err)
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "POST", cfg.URL, bytes.NewReader(body))
	if err != nil {
		result.ErrorMessage = fmt.Sprintf("request error: %v", err)
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "CarbonPanel-Webhook/1.0")
	req.Header.Set("X-CARBONPANEL-Event", payload.Event)
	req.Header.Set("X-CARBONPANEL-Delivery", uuid.New().String())

	if cfg.Secret != "" {
		req.Header.Set("X-CARBONPANEL-Signature", "sha256="+sign(body, cfg.Secret))
	}
	for k, v := range cfg.Headers {
		req.Header.Set(k, v)
	}

	// The receiver URL comes from the operator-configured webhook task, so it
	// is the explicit receiver grant. Loopback, link-local (cloud metadata) and
	// unspecified targets are always refused; RFC1918 LAN receivers stay usable
	// for homelab devices like Home Assistant. The class policy also pins every
	// redirect to the same origin, so a receiver cannot bounce the request into
	// panel-internal or metadata endpoints.
	client := egress.NewSafeHTTPClientForEgress(timeout, receiverPolicy)
	resp, err := client.Do(req)
	result.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		// url.Error embeds the raw request URL, which may carry webhook
		// credentials or tokens. Keep only the underlying cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		result.ErrorMessage = err.Error()
		return result
	}
	defer func() { _ = resp.Body.Close() }()

	result.ResponseCode = resp.StatusCode
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	result.ResponseBody = string(bodyBytes)
	result.Success = resp.StatusCode >= 200 && resp.StatusCode < 300
	if !result.Success {
		result.ErrorMessage = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, result.ResponseBody)
	}
	return result
}

func renderBody(cfg Config, payload *Payload) ([]byte, error) {
	if cfg.PayloadTemplate != "" {
		return renderTemplate(cfg.PayloadTemplate, payload)
	}
	return json.Marshal(payload)
}

func sign(body []byte, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Builds a flat map of variables available to payload templates
// MINE-127 wontfix: the internal/alias package resolves {{server.*}} /
// {{modules.*}} placeholders in condition/command strings — it has no
// notion of Discord embed titles/colors, so there is nothing to reuse here.
// This static event-metadata map is the correct home for that data.
func templateData(p *Payload) map[string]any {
	titles := map[string]string{
		"test":           "Webhook Test",
		"server_start":   "Server Started",
		"server_stop":    "Server Stopped",
		"server_restart": "Server Restarted",
	}
	colors := map[string]int{
		"test":           0x5865F2,
		"server_start":   0x57F287,
		"server_stop":    0xED4245,
		"server_restart": 0xFEE75C,
	}

	title := titles[p.Event]
	if title == "" {
		title = p.Event
	}
	color := colors[p.Event]
	if color == 0 {
		color = 0x5865F2
	}

	data := map[string]any{
		"event":     p.Event,
		"timestamp": p.Timestamp.Format(time.RFC3339),
		"title":     title,
		"color":     color,
		"player":    "",
	}
	if p.Server != nil {
		data["server_id"] = p.Server.ID
		data["server_name"] = p.Server.Name
		data["server_status"] = p.Server.Status
		data["server_mc_version"] = p.Server.MCVersion
		data["server_mod_loader"] = p.Server.ModLoader
		data["server_players"] = p.Server.Players
		data["server_max_players"] = p.Server.MaxPlayers
		data["server_port"] = p.Server.Port
	} else {
		data["server_id"] = ""
		data["server_name"] = ""
		data["server_status"] = ""
		data["server_mc_version"] = ""
		data["server_mod_loader"] = ""
		data["server_players"] = 0
		data["server_max_players"] = 0
		data["server_port"] = 0
	}
	for k, v := range p.Data {
		data[k] = v
	}
	return data
}

func renderTemplate(tmplStr string, p *Payload) ([]byte, error) {
	tmpl, err := template.New("payload").Parse(tmplStr)
	if err != nil {
		return nil, fmt.Errorf("invalid template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, templateData(p)); err != nil {
		return nil, fmt.Errorf("template execution failed: %w", err)
	}
	out := buf.Bytes()
	if !json.Valid(out) {
		return nil, fmt.Errorf("template produced invalid JSON")
	}
	return out, nil
}

// Verifies a template string parses and produces valid JSON when rendered with sample data
func ValidateTemplate(tmplStr string) error {
	if strings.TrimSpace(tmplStr) == "" {
		return nil
	}
	sample := &Payload{
		Event:     "test",
		Timestamp: time.Now().UTC(),
		Server: &ServerPayload{
			ID: "test-id", Name: "Test Server", Status: "running",
			MCVersion: "1.21", ModLoader: "vanilla",
			Players: 0, MaxPlayers: 20, Port: 25565,
		},
	}
	_, err := renderTemplate(tmplStr, sample)
	return err
}

// Assembles a Payload for the given event and server
func BuildPayload(event string, server *storage.Server, data map[string]any) *Payload {
	var sp *ServerPayload
	if server != nil {
		sp = &ServerPayload{
			ID:         server.ID,
			Name:       server.Name,
			Status:     string(server.Status),
			MCVersion:  server.MCVersion,
			ModLoader:  string(server.ModLoader),
			Players:    server.PlayersOnline,
			MaxPlayers: server.MaxPlayers,
			Port:       server.Port,
		}
	}
	return &Payload{
		Event:     event,
		Timestamp: time.Now().UTC(),
		Server:    sp,
		Data:      data,
	}
}

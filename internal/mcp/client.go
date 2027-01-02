// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"connectrpc.com/connect"
)

const (
	// TokenEnv is the primary API-token environment variable. It mirrors the
	// existing cmd/status CLI convention.
	TokenEnv = "CARBONPANEL_API_TOKEN"
	// TokenEnvAlt is an accepted alias for client configurations that use the
	// generic Carbon Panel token name.
	TokenEnvAlt = "CARBONPANEL_TOKEN"
	// URLEnv is the controller base URL for generated Connect clients.
	URLEnv = "CARBONPANEL_URL"
)

// TokenFromEnv reads the API token and fails closed when it is absent or does
// not look like an API token. Session cookies, anonymous access and the
// no-auth admin bypass are never accepted.
func TokenFromEnv() (string, error) {
	token := strings.TrimSpace(os.Getenv(TokenEnv))
	if token == "" {
		token = strings.TrimSpace(os.Getenv(TokenEnvAlt))
	}
	if token == "" {
		return "", fmt.Errorf("%s is required (an API token beginning with dp_)", TokenEnv)
	}
	if !strings.HasPrefix(token, "dp_") || len(token) <= len("dp_") {
		return "", fmt.Errorf("%s must be an API token beginning with dp_", TokenEnv)
	}
	return token, nil
}

// ControllerURLFromEnv reads the controller base URL and fails closed when it
// is missing, so the MCP server never guesses an endpoint.
func ControllerURLFromEnv() (string, error) {
	url := strings.TrimSpace(os.Getenv(URLEnv))
	if url == "" {
		return "", fmt.Errorf("%s is required", URLEnv)
	}
	return strings.TrimRight(url, "/"), nil
}

// DefaultRequestTimeout bounds every controller call so a hung or disconnected
// backend fails instead of holding an MCP request open indefinitely.
const DefaultRequestTimeout = 30 * time.Second

func newHTTPClient() *http.Client {
	return &http.Client{Timeout: DefaultRequestTimeout}
}

// Clients owns the typed generated Connect clients used by the tools. There
// is exactly one client instance per service; no hand-rolled HTTP is used.
type Clients struct {
	Auth      carbonpanelv1connect.AuthServiceClient
	Server    carbonpanelv1connect.ServerServiceClient
	Player    carbonpanelv1connect.PlayerServiceClient
	World     carbonpanelv1connect.WorldServiceClient
	WorldView carbonpanelv1connect.WorldViewServiceClient
	Backup    carbonpanelv1connect.BackupServiceClient
	File      carbonpanelv1connect.FileServiceClient
	Upload    carbonpanelv1connect.UploadServiceClient

	StagedConfig carbonpanelv1connect.StagedConfigServiceClient

	// httpClient, baseURL and token are retained so NewServer can derive the
	// family clients from the exact same authenticated connection. No tool
	// ever sees the token directly and no anonymous fallback is possible.
	httpClient connect.HTTPClient
	baseURL    string
	token      string

	// owner is derived from the authenticated dp_ token, never from a tool
	// argument. transfer is the optional W17 scoped streaming filesystem.
	owner    string
	transfer *StreamTransfer
}

// SetStreamTransfer injects the shared W17 streaming filesystem. Called by
// composition roots that own node storage; MCP-only deployments leave it nil
// and the scoped tools return a structured capability error.
func (c *Clients) SetStreamTransfer(transfer *StreamTransfer) {
	c.transfer = transfer
}

// NewClients constructs typed clients with the bearer Authorization
// interceptor. A missing token is an error: tools must never run anonymous.
func NewClients(httpClient connect.HTTPClient, baseURL, token string) (*Clients, error) {
	if httpClient == nil {
		httpClient = newHTTPClient()
	}
	if token == "" {
		return nil, fmt.Errorf("API token is required")
	}
	opts := []connect.ClientOption{connect.WithInterceptors(bearerInterceptor(token))}
	fileClient := carbonpanelv1connect.NewFileServiceClient(httpClient, baseURL, opts...)
	// OSS-387: the production constructor always builds the controller-owned
	// stream session registry from the authenticated FileService client. No
	// fixture-only injection and no gateway-side storage handle exists.
	transfer, err := NewStreamTransfer(fileClient, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	return &Clients{
		Auth:      carbonpanelv1connect.NewAuthServiceClient(httpClient, baseURL, opts...),
		Server:    carbonpanelv1connect.NewServerServiceClient(httpClient, baseURL, opts...),
		Player:    carbonpanelv1connect.NewPlayerServiceClient(httpClient, baseURL, opts...),
		World:     carbonpanelv1connect.NewWorldServiceClient(httpClient, baseURL, opts...),
		WorldView: carbonpanelv1connect.NewWorldViewServiceClient(httpClient, baseURL, opts...),
		Backup:    carbonpanelv1connect.NewBackupServiceClient(httpClient, baseURL, opts...),
		File:      fileClient,
		Upload:    carbonpanelv1connect.NewUploadServiceClient(httpClient, baseURL, opts...),

		StagedConfig: carbonpanelv1connect.NewStagedConfigServiceClient(httpClient, baseURL, append(opts, connect.WithReadMaxBytes(stagedConfigResponseLimit))...),

		httpClient: httpClient,
		baseURL:    baseURL,
		token:      token,
		owner:      tokenOwner(token),
		transfer:   transfer,
	}, nil
}

// familyClients derives the four family hand-off client sets from the same
// authenticated connection. It is used only by NewServer when mounting the
// combined catalog; each family keeps its own typed client constructors.
func (c *Clients) familyClients() (*FamilyServerClients, *ContentClients, *FamilyAdminClients, error) {
	server, err := NewFamilyServerClients(c.httpClient, c.baseURL, c.token)
	if err != nil {
		return nil, nil, nil, err
	}
	content, err := NewContentClients(c.httpClient, c.baseURL, c.token)
	if err != nil {
		return nil, nil, nil, err
	}
	admin, err := NewFamilyAdminClients(c.httpClient, c.baseURL, c.token)
	if err != nil {
		return nil, nil, nil, err
	}
	return server, content, admin, nil
}

// streamClients derives the typed streaming client set for the composed
// upload/download workflows. It is used by the executable streaming evidence
// harness, not by tool registration: raw byte channels stay out of the tool
// set, and their bytes are carried by the typed RPC equivalents.
func (c *Clients) streamClients() (*FamilyStreamClients, error) {
	return NewFamilyStreamClients(c.httpClient, c.baseURL, c.token)
}

// Verify proves that the controller has a real authentication provider and
// that the bearer token resolves to a concrete active user before any tool is
// exposed. A well-formed token against a no-auth installation is refused.
func (c *Clients) Verify(ctx context.Context) error {
	status, err := c.Auth.GetAuthStatus(ctx, connect.NewRequest(&v1.GetAuthStatusRequest{}))
	if err != nil {
		return fmt.Errorf("auth status check failed: %w", err)
	}
	s := status.Msg
	if !s.GetLocalAuthEnabled() && !s.GetOidcEnabled() {
		return fmt.Errorf("controller has no authentication provider enabled; refusing a no-auth installation")
	}

	current, err := c.Auth.GetCurrentUser(ctx, connect.NewRequest(&v1.GetCurrentUserRequest{}))
	if err != nil {
		return fmt.Errorf("current user check failed: %w", err)
	}
	user := current.Msg.GetUser()
	if user == nil || user.GetId() == "" || user.GetUsername() == "" {
		return fmt.Errorf("controller did not return a concrete authenticated user identity")
	}
	if !user.GetIsActive() || strings.EqualFold(user.GetUsername(), "anonymous") {
		return fmt.Errorf("API token does not identify an active non-anonymous user")
	}
	return nil
}

// tokenOwner derives a stable principal identifier from the authenticated
// credential itself. It is the only identity source for scoped stream
// sessions: no tool argument can supply or override it.
func tokenOwner(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func bearerInterceptor(token string) connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("Authorization", "Bearer "+token)
			return next(ctx, req)
		}
	}
}

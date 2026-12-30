// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/athNdev/carbon-panel/internal/config"
	"github.com/athNdev/carbon-panel/internal/db"
	"github.com/athNdev/carbon-panel/pkg/logger"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

var ErrLinkRequired = errors.New("oidc identity requires explicit local admin linking")

const (
	oidcStateCookie    = "oidc_state"
	oidcBrowserCookie  = "oidc_browser"
	oidcAPIPath        = "/api/v1/auth/oidc"
	oidcSource         = "oidc"
	oidcLinkQuery      = "link_token"
	maxExtraClaimsBody = 1 << 20 // 1 MiB; bounded even if the operator URL misbehaves
)

// privilegedRoleNames are never granted from a raw claim value. Only an
// explicit reviewed role_mapping entry (operator configuration) may name them.
var privilegedRoleNames = map[string]struct{}{
	"admin": {}, "owner": {}, "root": {}, "superadmin": {}, "system": {},
}

type OIDCHandler struct {
	manager      *Manager
	store        *db.Store
	config       *config.OIDCConfig
	provider     *oidc.Provider
	verifier     *oidc.IDTokenVerifier
	oauth2Config *oauth2.Config
	httpClient   *http.Client
	log          *logger.Logger

	storesOnce       sync.Once
	txStore          *oidcTxStore
	exchangeStore    *oidcExchangeStore
	linkStore        *oidcLinkStore
	loginThrottle    *LoginThrottle
	callbackThrottle *LoginThrottle
}

// oidcTransaction holds every parameter that must be consumed atomically
// before the authorization code is exchanged. It lives only in process memory.
type oidcTransaction struct {
	State        string
	Nonce        string
	CodeVerifier string
	Browser      string
	CreatedAt    time.Time
	Issuer       string
	RedirectURL  string
	Link         *oidcLinkIntent
}

// oidcTxStore is a bounded, TTL'd, single-use transaction store. consume is a
// single locked compare-and-delete, so a state can be redeemed exactly once.
type oidcTxStore struct {
	mu      sync.Mutex
	entries map[string]*oidcTransaction
	max     int
	ttl     time.Duration
	now     func() time.Time
}

func newOIDCTxStore() *oidcTxStore {
	return &oidcTxStore{entries: make(map[string]*oidcTransaction), max: 10000, ttl: 5 * time.Minute, now: time.Now}
}

func (s *oidcTxStore) pruneLocked() {
	now := s.now()
	for key, tx := range s.entries {
		if now.Sub(tx.CreatedAt) > s.ttl {
			delete(s.entries, key)
		}
	}
}

func (s *oidcTxStore) create(tx *oidcTransaction) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	if len(s.entries) >= s.max {
		return errors.New("oidc transaction store at capacity")
	}
	s.entries[tx.State] = tx
	return nil
}

// consume atomically looks up, constant-time compares, and deletes the
// transaction. A second call with the same state always fails.
func (s *oidcTxStore) consume(state string) (*oidcTransaction, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, ok := s.entries[state]
	if !ok {
		return nil, false
	}
	delete(s.entries, state)
	if subtle.ConstantTimeCompare([]byte(tx.State), []byte(state)) != 1 {
		return nil, false
	}
	if s.now().Sub(tx.CreatedAt) > s.ttl {
		return nil, false
	}
	return tx, true
}

// oidcExchange is a one-time code that hands the SPA its session token without
// ever placing that token in a URL, Referer, history entry or access log. It is
// bound to the browser-held secret created at login rather than a transport IP,
// which changes when redemption passes through the frontend dev proxy.
type oidcExchange struct {
	Token     string
	Browser   string
	CreatedAt time.Time
}

type oidcExchangeStore struct {
	mu      sync.Mutex
	entries map[string]*oidcExchange
	max     int
	ttl     time.Duration
	now     func() time.Time
}

func newOIDCExchangeStore() *oidcExchangeStore {
	return &oidcExchangeStore{entries: make(map[string]*oidcExchange), max: 1000, ttl: time.Minute, now: time.Now}
}

func (s *oidcExchangeStore) create(token, browser string) (string, error) {
	if browser == "" {
		return "", errors.New("oidc exchange browser binding is required")
	}
	code, err := generateState()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, entry := range s.entries {
		if now.Sub(entry.CreatedAt) > s.ttl {
			delete(s.entries, key)
		}
	}
	if len(s.entries) >= s.max {
		return "", errors.New("oidc exchange store at capacity")
	}
	s.entries[code] = &oidcExchange{Token: token, Browser: browser, CreatedAt: now}
	return code, nil
}

// consume redeems the code once and only for the browser that started the
// callback. A mismatched browser consumes the code without receiving a token.
func (s *oidcExchangeStore) consume(code, browser string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[code]
	if !ok {
		return "", false
	}
	delete(s.entries, code)
	if s.now().Sub(entry.CreatedAt) > s.ttl || !sameOIDCSecret(entry.Browser, browser) {
		return "", false
	}
	return entry.Token, true
}

// oidcInsecureSkipVerify reports whether config skip_tls_verify may disable
// IdP certificate checks. The config flag alone never does (MINE-197).
func oidcInsecureSkipVerify(requested bool) bool {
	return requested && os.Getenv("CARBON_ALLOW_INSECURE_OIDC_TLS") == "1"
}

func NewOIDCHandler(manager *Manager, store *db.Store, cfg *config.OIDCConfig, log *logger.Logger) (*OIDCHandler, error) {
	h := &OIDCHandler{manager: manager, store: store, config: cfg, log: log}
	h.ensureStores()
	if !cfg.Enabled {
		return h, nil
	}
	if _, err := config.NormalizeOIDCFrontendURL(cfg.FrontendURL); err != nil {
		return nil, fmt.Errorf("invalid oidc frontend_url: %w", err)
	}

	var httpClient *http.Client
	if oidcInsecureSkipVerify(cfg.SkipTLSVerify) {
		httpClient = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		}
		log.Warn("OIDC: TLS verification disabled because CARBON_ALLOW_INSECURE_OIDC_TLS=1")
	} else if cfg.SkipTLSVerify && log != nil {
		log.Warn("OIDC skip_tls_verify is set but ignored; set CARBON_ALLOW_INSECURE_OIDC_TLS=1 to honor it")
	}

	ctx := context.Background()
	if httpClient != nil {
		ctx = oidc.ClientContext(ctx, httpClient)
	}
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURI)
	if err != nil {
		return nil, fmt.Errorf("failed to create OIDC provider: %w", err)
	}

	algs := cfg.AllowedSigningAlgs
	if len(algs) == 0 {
		algs = []string{"RS256", "ES256"}
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: cfg.ClientID, SupportedSigningAlgs: algs})

	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}

	h.provider = provider
	h.verifier = verifier
	h.httpClient = httpClient
	h.oauth2Config = &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		RedirectURL:  cfg.RedirectURL,
		Endpoint:     provider.Endpoint(),
		Scopes:       scopes,
	}
	return h, nil
}

func (h *OIDCHandler) ensureStores() {
	h.storesOnce.Do(func() {
		if h.txStore == nil {
			h.txStore = newOIDCTxStore()
		}
		if h.exchangeStore == nil {
			h.exchangeStore = newOIDCExchangeStore()
		}
		if h.linkStore == nil {
			h.linkStore = newOIDCLinkStore()
		}
		if h.loginThrottle == nil {
			h.loginThrottle = NewLoginThrottle()
		}
		if h.callbackThrottle == nil {
			h.callbackThrottle = NewLoginThrottle()
		}
	})
}

func (h *OIDCHandler) IsEnabled() bool {
	return h.config != nil && h.config.Enabled && h.provider != nil
}

// ProviderName returns the display label for the configured OIDC provider.
// It is presentation only; identity remains bound to the exact issuer URI.
func (h *OIDCHandler) ProviderName() string {
	if h == nil || h.config == nil {
		return ""
	}
	return OIDCProviderDisplayName(h.config.IssuerURI)
}

// OIDCProviderDisplayName maps well-known issuer hosts to the provider name
// shown on the sign-in button. Unknown or malformed issuers keep the generic
// SSO label rather than guessing from arbitrary configuration text.
func OIDCProviderDisplayName(issuerURI string) string {
	u, err := url.Parse(strings.TrimSpace(issuerURI))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "discord.com", "discordapp.com":
		return "Discord"
	default:
		return ""
	}
}

func (h *OIDCHandler) sessionTimeout() int {
	if h.manager != nil && h.manager.config != nil && h.manager.config.SessionTimeout > 0 {
		return h.manager.config.SessionTimeout
	}
	return 3600
}

func (h *OIDCHandler) browserBindingCookie(value string, maxAge int, tls bool) *http.Cookie {
	return &http.Cookie{
		Name:     oidcBrowserCookie,
		Value:    value,
		Path:     oidcAPIPath,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   tls || h.config.CookieSecure,
	}
}

func browserBinding(r *http.Request) string {
	cookie, err := r.Cookie(oidcBrowserCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

// frontendRedirect returns pathAndQuery prefixed with the configured frontend
// base when the UI is served from another origin (for example the Vite dev
// server). With no FrontendURL it keeps the historical same-origin redirect.
func (h *OIDCHandler) frontendRedirect(pathAndQuery string) string {
	if h == nil || h.config == nil {
		return pathAndQuery
	}
	base, err := config.NormalizeOIDCFrontendURL(h.config.FrontendURL)
	if err != nil || base == "" {
		return pathAndQuery
	}
	return base + pathAndQuery
}

func (h *OIDCHandler) writeCanonicalError(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, h.frontendRedirect("/login?error="+code), http.StatusFound)
}

// emitAudit writes a redacted, allowlisted security event. Values such as
// state, nonce, authorization code, code verifier, tokens and raw claims are
// deliberately never included.
func (h *OIDCHandler) emitAudit(kind, outcome, issuer, subjectHash, userID, detail string) {
	if h == nil || h.log == nil {
		return
	}
	h.log.Info("security_audit event=%s outcome=%s issuer=%s subject_hash=%s user_id=%s detail=%s",
		kind, outcome, issuer, subjectHash, userID, detail)
}

func subjectHash(subject string) string {
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

func (h *OIDCHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	h.ensureStores()
	if !h.IsEnabled() {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if ok, wait := h.loginThrottle.Allow("start:" + ip); !ok {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(wait.Seconds())+1))
		h.writeCanonicalError(w, r, "locked_out")
		return
	}

	var link *oidcLinkIntent
	if r.URL.Query().Has(oidcLinkQuery) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		link = h.linkStore.consume(r.URL.Query().Get(oidcLinkQuery), linkBrowser(r))
		if !h.liveLink(r.Context(), link) {
			h.emitAudit("oidc.link.started", "rejected", h.config.IssuerURI, "", "", "invalid_or_ineligible_intent")
			h.writeCanonicalError(w, r, "link_invalid")
			return
		}
	} else if linkBrowser(r) != "" {
		http.SetCookie(w, h.ClearLinkCookie())
	}

	state, err := generateState()
	if err != nil {
		http.Error(w, "Failed to generate state", http.StatusInternalServerError)
		return
	}
	nonce, err := generateState()
	if err != nil {
		http.Error(w, "Failed to generate nonce", http.StatusInternalServerError)
		return
	}
	verifierRaw := make([]byte, 32)
	if _, err := rand.Read(verifierRaw); err != nil {
		http.Error(w, "Failed to generate PKCE verifier", http.StatusInternalServerError)
		return
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierRaw)
	browserValue, err := generateState()
	if err != nil {
		http.Error(w, "Failed to generate browser binding", http.StatusInternalServerError)
		return
	}

	tx := &oidcTransaction{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: verifier,
		Browser:      browserValue,
		CreatedAt:    time.Now(),
		Issuer:       h.config.IssuerURI,
		RedirectURL:  h.config.RedirectURL,
		Link:         link,
	}
	if err := h.txStore.create(tx); err != nil {
		h.emitAudit("oidc.login.started", "rejected", h.config.IssuerURI, "", "", "transaction_store_full")
		http.Error(w, "Too many sign-in attempts", http.StatusServiceUnavailable)
		return
	}

	cookie := &http.Cookie{
		Name:     oidcStateCookie,
		Value:    state,
		Path:     "/",
		MaxAge:   300,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || h.config.CookieSecure,
	}
	http.SetCookie(w, cookie)
	http.SetCookie(w, h.browserBindingCookie(browserValue, 300, r.TLS != nil))

	options := []oauth2.AuthCodeOption{oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)}
	if link != nil {
		options = append(options, oauth2.SetAuthURLParam("prompt", "login"))
	}
	authURL := h.oauth2Config.AuthCodeURL(state, options...)
	h.emitAudit("oidc.login.started", "ok", h.config.IssuerURI, "", "", "")
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (h *OIDCHandler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	h.ensureStores()
	if !h.IsEnabled() {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if ok, wait := h.callbackThrottle.Allow("callback:" + ip); !ok {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(wait.Seconds())+1))
		h.writeCanonicalError(w, r, "locked_out")
		return
	}

	stateCookie, err := r.Cookie(oidcStateCookie)
	queryState := r.URL.Query().Get("state")
	if err != nil || !sameOIDCSecret(stateCookie.Value, queryState) {
		// Best-effort consume so a mismatched callback cannot leave a live tx.
		h.txStore.consume(queryState)
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "invalid_state")
		h.writeCanonicalError(w, r, "invalid_state")
		return
	}

	// Single atomic compare-and-delete: all transaction parameters are spent
	// before any code exchange. Replay and concurrent callbacks get nothing.
	tx, ok := h.txStore.consume(queryState)
	if !ok || tx.Issuer != h.config.IssuerURI {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "invalid_or_replayed_state")
		h.writeCanonicalError(w, r, "invalid_state")
		return
	}

	// Clear the state cookie. The cookie is not the security boundary; the
	// atomic transaction consume above is.
	http.SetCookie(w, &http.Cookie{Name: oidcStateCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil || h.config.CookieSecure})

	// The browser-binding cookie is set for the host at login, survives the
	// callback redirect to the frontend origin on the same host (ports are not
	// part of cookie scope), and must match the transaction before any IdP work.
	if !sameOIDCSecret(tx.Browser, browserBinding(r)) {
		if tx.Link != nil {
			h.emitAudit("oidc.link.completed", "rejected", h.config.IssuerURI, "", tx.Link.userID, "invalid_browser_binding")
			h.writeCanonicalError(w, r, "link_invalid")
			return
		}
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "invalid_browser_binding")
		h.writeCanonicalError(w, r, "invalid_state")
		return
	}

	reject := func(code string) {
		if tx.Link != nil {
			h.writeLinkResult(w, r, code)
			return
		}
		h.writeCanonicalError(w, r, code)
	}
	if tx.Link != nil {
		if !sameOIDCSecret(tx.Link.browser, linkBrowser(r)) || !h.liveLink(r.Context(), tx.Link) {
			h.emitAudit("oidc.link.completed", "rejected", h.config.IssuerURI, "", tx.Link.userID, "invalid_or_ineligible_intent")
			h.writeCanonicalError(w, r, "link_invalid")
			return
		}
		http.SetCookie(w, h.linkCookie("", -1, r.TLS != nil))
	}

	if idpErr := r.URL.Query().Get("error"); idpErr != "" {
		code := "access_denied"
		if idpErr == "temporarily_unavailable" {
			code = "oidc_degraded"
		}
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "idp_error")
		reject(code)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "missing_code")
		reject("invalid_state")
		return
	}

	ctx := r.Context()
	if h.httpClient != nil {
		ctx = oidc.ClientContext(ctx, h.httpClient)
	}

	oauth2Token, err := h.oauth2Config.Exchange(ctx, code, oauth2.VerifierOption(tx.CodeVerifier))
	if err != nil {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "code_exchange_failed")
		reject("oidc_degraded")
		return
	}

	rawIDToken, ok := oauth2Token.Extra("id_token").(string)
	if !ok {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "missing_id_token")
		reject("oidc_degraded")
		return
	}

	idToken, err := h.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "id_token_verification_failed")
		reject("access_denied")
		return
	}
	// go-oidc's Verify does not check nonce (oidc/verify.go:183); the RP must.
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(tx.Nonce)) != 1 {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "nonce_mismatch")
		reject("access_denied")
		return
	}
	if idToken.Issuer != h.config.IssuerURI {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "issuer_mismatch")
		reject("invalid_issuer")
		return
	}

	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "claims_parse_failed")
		reject("access_denied")
		return
	}

	tokenSource := h.oauth2Config.TokenSource(ctx, oauth2Token)
	if userInfo, err := h.provider.UserInfo(ctx, tokenSource); err == nil && userInfo.Subject == idToken.Subject {
		var uiClaims map[string]any
		if err := userInfo.Claims(&uiClaims); err == nil {
			for k, v := range uiClaims {
				if _, exists := claims[k]; !exists {
					claims[k] = v
				}
			}
		}
	}

	if h.config.ExtraClaimsURL != "" {
		extra, err := h.fetchExtraClaims(ctx, oauth2Token.AccessToken)
		if err != nil {
			h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "extra_claims_failed")
			reject("membership_check_failed")
			return
		}
		mergeExtraClaims(claims, extra, h.config.RoleClaim)
	}

	if h.config.RequiredClaim != "" && len(h.config.RequiredValues) > 0 && !h.checkRequiredClaim(claims) {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "required_claim_unsatisfied")
		reject("access_denied")
		return
	}

	sub := idToken.Subject
	if sub == "" {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, "", "", "missing_subject")
		reject("access_denied")
		return
	}
	hash := subjectHash(sub)
	email, _ := claims["email"].(string)
	username, _ := claims["preferred_username"].(string)
	if username == "" {
		username, _ = claims["name"].(string)
	}
	if username == "" {
		username = email
	}
	if username == "" {
		username = sub
	}

	desired := h.resolveClaimRoles(claims)
	if len(desired) == 0 && h.config.RejectUnmapped {
		if tx.Link == nil {
			if err := h.revokeUnmappedAccess(ctx, idToken.Issuer, sub); err != nil {
				h.emitAudit("oidc.roles.reconciled", "failed", idToken.Issuer, hash, "", "unmapped_revocation_failed")
				reject("oidc_degraded")
				return
			}
		}
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, hash, "", "no_mapped_roles")
		reject("no_mapped_roles")
		return
	}
	if len(desired) == 0 {
		switch h.config.AbsentClaimPolicy {
		case "defaults_only":
			desired = append([]string(nil), h.config.DefaultRoles...)
		default:
			// deny is the fail-closed default: revoke every OIDC-sourced role.
			desired = nil
		}
	}

	privileged := make([]string, 0, len(desired))
	for _, role := range desired {
		if isPrivilegedRole(role) {
			privileged = append(privileged, role)
		}
	}

	if tx.Link != nil {
		// Recheck expiry here because IdP calls can take time. The write also
		// checks the live session and local grant inside the transaction.
		if !h.liveLink(ctx, tx.Link) {
			h.writeCanonicalError(w, r, "link_invalid")
			return
		}
		linked, added, removed, err := h.store.LinkOIDCIdentity(ctx, tx.Link.userID, idToken.Issuer, sub, tx.Link.sessionID, desired, privileged)
		if err != nil {
			h.emitAudit("oidc.link.completed", "rejected", idToken.Issuer, hash, tx.Link.userID, "link_transaction_failed")
			switch {
			case errors.Is(err, db.ErrOIDCLinkRequired):
				reject("link_required")
			case errors.Is(err, db.ErrOIDCLinkIneligible):
				h.writeCanonicalError(w, r, "link_invalid")
			case errors.Is(err, db.ErrOIDCRoleConflict):
				reject("role_conflict")
			default:
				reject("oidc_degraded")
			}
			return
		}
		h.emitAudit("oidc.link.completed", "ok", idToken.Issuer, hash, linked.ID,
			fmt.Sprintf("added=%d removed=%d", len(added), len(removed)))
		h.writeLinkResult(w, r, "success")
		return
	}

	user, err := h.findOrCreateOIDCUser(ctx, idToken.Issuer, sub, username, email)
	if err != nil {
		if errors.Is(err, ErrLinkRequired) {
			h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, hash, "", "link_required")
			reject("link_required")
			return
		}
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, hash, "", "user_resolution_failed")
		reject("account_disabled")
		return
	}

	added, removed, err := h.store.ReconcileOIDCUserRoles(ctx, user.ID, idToken.Issuer, sub, email, desired, privileged)
	if errors.Is(err, db.ErrOIDCRoleConflict) {
		h.emitAudit("oidc.login.callback", "rejected", h.config.IssuerURI, hash, user.ID, "privileged_role_conflict")
		reject("role_conflict")
		return
	}
	if err != nil {
		h.emitAudit("oidc.roles.reconciled", "failed", h.config.IssuerURI, hash, user.ID, "transaction_failed")
		reject("oidc_degraded")
		return
	}

	// Rotate sessions on sign-in: any prior credential for this user stops
	// working before the new one is issued.
	if err := h.manager.InvalidateUserSessions(ctx, user.ID, ""); err != nil {
		h.emitAudit("oidc.session.rotated", "failed", h.config.IssuerURI, hash, user.ID, "")
		reject("oidc_degraded")
		return
	}

	roleNames, err := h.manager.roleNamesForCredential(ctx, user, oidcSource)
	if err != nil {
		reject("oidc_degraded")
		return
	}
	expiresAt := time.Now().Add(time.Duration(h.sessionTimeout()) * time.Second)
	token, err := h.manager.generateJWT(user.ID, user.Username, roleNames, expiresAt)
	if err != nil {
		h.emitAudit("oidc.session.issued", "failed", h.config.IssuerURI, hash, user.ID, "")
		reject("oidc_degraded")
		return
	}
	session := &db.Session{ID: uuid.New().String(), UserID: user.ID, Token: token, ExpiresAt: expiresAt, AuthProvider: oidcSource}
	if err := h.store.CreateSession(ctx, session); err != nil {
		h.emitAudit("oidc.session.issued", "failed", h.config.IssuerURI, hash, user.ID, "")
		reject("oidc_degraded")
		return
	}

	exchangeCode, err := h.exchangeStore.create(token, tx.Browser)
	if err != nil {
		_ = h.store.DeleteSession(ctx, token)
		h.emitAudit("oidc.session.issued", "failed", h.config.IssuerURI, hash, user.ID, "exchange_store_full")
		reject("oidc_degraded")
		return
	}

	h.emitAudit("oidc.login.succeeded", "ok", h.config.IssuerURI, hash, user.ID,
		fmt.Sprintf("added=%d removed=%d", len(added), len(removed)))
	http.Redirect(w, r, h.frontendRedirect("/login?code="+exchangeCode), http.StatusFound)
}

func (h *OIDCHandler) revokeUnmappedAccess(ctx context.Context, issuer, sub string) error {
	user, err := h.store.GetUserByOIDCIssuerAndSubject(ctx, issuer, sub)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil || !user.IsActive {
		return err
	}
	if _, _, err := h.store.SetUserRolesBySource(ctx, user.ID, oidcSource, nil); err != nil {
		return err
	}
	if isLinkedLocalAccount(user) {
		return h.store.DeleteUserSessionsByProvider(ctx, user.ID, oidcSource)
	}
	return h.manager.InvalidateUserSessions(ctx, user.ID, "")
}

// HandleExchange redeems a one-time OIDC exchange code for the session token.
// The token itself never appears in a URL, Referer, history entry or access log.
func (h *OIDCHandler) HandleExchange(w http.ResponseWriter, r *http.Request) {
	h.ensureStores()
	w.Header().Set("Cache-Control", "no-store")
	if !h.IsEnabled() {
		http.Error(w, "OIDC is not enabled", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	token, ok := h.exchangeStore.consume(req.Code, browserBinding(r))
	if !ok {
		h.emitAudit("oidc.exchange", "rejected", "", "", "", "invalid_or_replayed_code")
		http.Error(w, "invalid exchange code", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}

// findOrCreateOIDCUser resolves a verified (issuer, subject) pair. It never
// links by email/display name and never auto-binds an issuer-less legacy row.
func (h *OIDCHandler) findOrCreateOIDCUser(ctx context.Context, issuer, sub, username, email string) (*db.User, error) {
	user, err := h.store.GetUserByOIDCIssuerAndSubject(ctx, issuer, sub)
	if err == nil {
		if !user.IsActive {
			return nil, ErrUserNotActive
		}

		return user, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	// A subject is unique only within an issuer. Any pre-existing row with the
	// same subject but a different or unknown issuer cannot prove ownership of
	// this (issuer, subject) pair: refuse and require explicit admin linking.
	if _, lerr := h.store.GetUserByOIDCSubject(ctx, sub); lerr == nil {
		return nil, ErrLinkRequired
	} else if !errors.Is(lerr, gorm.ErrRecordNotFound) {
		return nil, lerr
	}

	var emailPtr *string
	if email != "" {
		emailPtr = &email
	}
	user = &db.User{
		ID:           uuid.New().String(),
		Username:     username,
		Email:        emailPtr,
		AuthProvider: oidcSource,
		OIDCSubject:  sub,
		OIDCIssuer:   issuer,
		IsActive:     true,
	}
	if err := h.store.CreateUser(ctx, user); err != nil {
		return nil, fmt.Errorf("failed to create OIDC user: %w", err)
	}
	// No implicit admin. New OIDC identities receive only configured defaults,
	// already applied through source-scoped reconciliation by the caller.
	return user, nil
}

func isPrivilegedRole(role string) bool {
	_, ok := privilegedRoleNames[strings.ToLower(role)]
	return ok
}

// Resolve OIDC claim values to local roles.
func (h *OIDCHandler) resolveClaimRoles(claims map[string]any) []string {
	if h.config.RoleClaim == "" {
		return nil
	}

	var claimValues []string
	claimValue, ok := claims[h.config.RoleClaim]
	if !ok {
		return nil
	}
	switch v := claimValue.(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				claimValues = append(claimValues, s)
			}
		}
	case []string:
		claimValues = append(claimValues, v...)
	case string:
		var arr []string
		if err := json.Unmarshal([]byte(v), &arr); err == nil {
			claimValues = arr
		} else {
			claimValues = []string{v}
		}
	}

	var resolved []string
	if len(h.config.RoleMapping) > 0 {
		for _, claimVal := range claimValues {
			for mapKey, localRole := range h.config.RoleMapping {
				if strings.EqualFold(claimVal, mapKey) {
					resolved = append(resolved, localRole)
					break
				}
			}
		}
		return dedupeRoles(resolved)
	}
	// Claim values are used directly only with an explicit opt-in. Even then,
	// privileged role names from a raw claim are never granted.
	if h.config.AllowRawClaimRoles && !h.config.RejectUnmapped {
		for _, role := range claimValues {
			if isPrivilegedRole(role) {
				continue
			}
			resolved = append(resolved, role)
		}
	}
	return dedupeRoles(resolved)
}

func dedupeRoles(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, role := range in {
		if role == "" {
			continue
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	return out
}

// Calls the configured extra claims URL with the access token.
func (h *OIDCHandler) fetchExtraClaims(ctx context.Context, accessToken string) (map[string]any, error) {
	client := http.DefaultClient
	if h.httpClient != nil {
		client = h.httpClient
	}

	req, err := http.NewRequestWithContext(ctx, "GET", h.config.ExtraClaimsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxExtraClaimsBody))
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if len(body) >= maxExtraClaimsBody {
		return nil, fmt.Errorf("response exceeds %d bytes", maxExtraClaimsBody)
	}

	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("response is not valid JSON")
	}

	name := h.config.ExtraClaimsName
	if name == "" {
		name = "extra"
	}

	if h.config.ExtraClaimsKey == "" {
		var parsed any
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, fmt.Errorf("failed to parse response: %w", err)
		}
		return map[string]any{name: parsed}, nil
	}

	result := gjson.GetBytes(body, h.config.ExtraClaimsKey)
	if !result.Exists() {
		return nil, fmt.Errorf("key %q not found in response", h.config.ExtraClaimsKey)
	}
	return map[string]any{name: gjsonToAny(result)}, nil
}

func gjsonToAny(r gjson.Result) any {
	if r.IsArray() {
		var out []any
		r.ForEach(func(_, v gjson.Result) bool {
			out = append(out, gjsonToAny(v))
			return true
		})
		return out
	}
	if r.IsObject() {
		out := map[string]any{}
		r.ForEach(func(k, v gjson.Result) bool {
			out[k.String()] = gjsonToAny(v)
			return true
		})
		return out
	}
	return r.Value()
}

// mergeExtraClaims enriches claims without ever overwriting a verified value.
// Identity claims and the configured role-claim key are protected outright, so
// a configured extra_claims_url cannot impersonate a subject or elevate roles
// even when the IdP omitted the role claim. The source map is never mutated.
func mergeExtraClaims(claims, extra map[string]any, roleClaim string) {
	protected := map[string]struct{}{
		"sub": {}, "iss": {}, "aud": {}, "exp": {}, "iat": {}, "nbf": {},
		"nonce": {}, "jti": {}, "email": {}, "preferred_username": {}, "name": {},
	}
	if roleClaim != "" {
		protected[roleClaim] = struct{}{}
	}
	for key, value := range extra {
		if _, blocked := protected[key]; blocked {
			continue
		}
		if _, exists := claims[key]; exists {
			continue
		}
		claims[key] = value
	}
}

func (h *OIDCHandler) checkRequiredClaim(claims map[string]any) bool {
	value, ok := claims[h.config.RequiredClaim]
	if !ok {
		return false
	}
	required := make(map[string]bool, len(h.config.RequiredValues))
	for _, v := range h.config.RequiredValues {
		required[v] = true
	}
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if required[fmt.Sprint(item)] {
				return true
			}
		}
	case []string:
		for _, item := range v {
			if required[item] {
				return true
			}
		}
	case string:
		return required[v]
	default:
		return required[fmt.Sprint(v)]
	}
	return false
}

func generateState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

func sameOIDCSecret(a, b string) bool {
	if a == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

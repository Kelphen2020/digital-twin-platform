package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// OAuth2 scopes for the open API (P63.0).
const (
	oauthScopeEventsRead  = "events:read"
	oauthScopeCamerasRead = "cameras:read"
	oauthScopeStatsRead   = "stats:read"
	oauthScopeIngestWrite = "ingest:write"
)

var oauthScopeCatalog = []map[string]string{
	{"value": oauthScopeEventsRead, "label": "读取事件列表 / 事件详情", "description": "GET /api/open/v1/events, GET /api/open/v1/events/{id}"},
	{"value": oauthScopeCamerasRead, "label": "读取相机列表", "description": "GET /api/open/v1/cameras"},
	{"value": oauthScopeStatsRead, "label": "读取统计摘要", "description": "GET /api/open/v1/stats/summary"},
	{"value": oauthScopeIngestWrite, "label": "写入检测结果（ingest）", "description": "POST /api/open/v1/detections"},
}

var oauthDefaultScopes = []string{oauthScopeEventsRead, oauthScopeCamerasRead, oauthScopeStatsRead}

func oauthScopeAllowed(scope string) bool {
	for _, item := range oauthScopeCatalog {
		if item["value"] == scope {
			return true
		}
	}
	return false
}

// normalizeOAuthScopes trims, de-duplicates and validates scopes. Empty input
// falls back to oauthDefaultScopes.
func normalizeOAuthScopes(input []string) ([]string, string) {
	seen := map[string]bool{}
	out := make([]string, 0, len(input))
	for _, raw := range input {
		scope := strings.TrimSpace(raw)
		if scope == "" || seen[scope] {
			continue
		}
		if !oauthScopeAllowed(scope) {
			return nil, "unknown scope " + scope
		}
		seen[scope] = true
		out = append(out, scope)
	}
	if len(out) == 0 {
		out = append(out, oauthDefaultScopes...)
	}
	return out, ""
}

type oauthPrincipal struct {
	ClientID  string
	ClientRef string
	TenantID  string
	Scopes    []string
	TokenHash string
}

func (p *oauthPrincipal) hasScope(scope string) bool {
	for _, item := range p.Scopes {
		if item == scope {
			return true
		}
	}
	return false
}

type oauthPrincipalKey struct{}

func oauthOf(r *http.Request) (*oauthPrincipal, bool) {
	principal, ok := r.Context().Value(oauthPrincipalKey{}).(*oauthPrincipal)
	return principal, ok
}

// requireOAuth enforces a valid OAuth principal with the given scope.
func (s *Server) requireOAuth(w http.ResponseWriter, r *http.Request, scope string) (*oauthPrincipal, bool) {
	principal, ok := oauthOf(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, "invalid_token", "a valid OAuth2 access token is required")
		return nil, false
	}
	if scope != "" && !principal.hasScope(scope) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+scope+`"`)
		writeError(w, http.StatusForbidden, "insufficient_scope", "token lacks the "+scope+" scope")
		return nil, false
	}
	return principal, true
}

func hashOAuthSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomToken(bytesCount int) string {
	buf := make([]byte, bytesCount)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failing is catastrophic; fall back to a time-derived value
		// so the caller never issues an empty token.
		return base64.RawURLEncoding.EncodeToString([]byte(time.Now().UTC().Format("20060102150405.000000000")))
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func newOAuthClientSecret() string { return "dtp_cs_" + randomToken(24) }

// secretHint shows a short, non-reversible prefix for display in lists.
func secretHint(secret string) string {
	runes := []rune(secret)
	if len(runes) <= 10 {
		return string(runes) + "…"
	}
	return string(runes[:10]) + "…"
}

// findOAuthClientByClientID searches every tenant (client_id is globally unique
// and /oauth/token has no tenant context yet).
func (s *Server) findOAuthClientByClientID(ctx context.Context, clientID string) (model.OAuthClient, bool, error) {
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return model.OAuthClient{}, false, err
	}
	for _, tenant := range tenants {
		tctx := store.WithTenant(ctx, tenant.ID)
		client, ok, getErr := s.store.GetOAuthClientByClientID(tctx, clientID)
		if getErr != nil {
			return model.OAuthClient{}, false, getErr
		}
		if ok {
			return client, true, nil
		}
	}
	return model.OAuthClient{}, false, nil
}

// authenticateOAuthRequest resolves an OAuth2 bearer token to a principal.
func (s *Server) authenticateOAuthRequest(r *http.Request) (*oauthPrincipal, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header, "Bearer ") {
		return nil, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if raw == "" {
		return nil, false
	}
	token, ok, err := s.store.GetOAuthAccessTokenByHash(r.Context(), hashOAuthSecret(raw))
	if err != nil || !ok {
		return nil, false
	}
	now := time.Now().UTC()
	if token.RevokedAt != nil || !token.ExpiresAt.After(now) {
		return nil, false
	}
	tctx := store.WithTenant(r.Context(), token.TenantID)
	client, ok, err := s.store.GetOAuthClient(tctx, token.ClientRef)
	if err != nil || !ok || !client.Enabled {
		return nil, false
	}
	return &oauthPrincipal{
		ClientID: token.ClientID, ClientRef: token.ClientRef, TenantID: token.TenantID,
		Scopes: token.Scopes, TokenHash: token.TokenHash,
	}, true
}

// SetOAuthTokenTTL configures the access-token lifetime (default 1 hour).
func (s *Server) SetOAuthTokenTTL(ttl time.Duration) { s.oauthTokenTTL = ttl }

func (s *Server) oauthTTL() time.Duration {
	if s.oauthTokenTTL <= 0 {
		return time.Hour
	}
	return s.oauthTokenTTL
}

// ---- OAuth2 token endpoint -------------------------------------------------

// handleOAuthToken is POST /oauth/token (client_credentials grant).
func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	// P64: bound the form body before ParseForm (mitigates multipart/form memory abuse).
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		oauthTokenError(w, http.StatusBadRequest, "invalid_request", "cannot parse form body")
		return
	}
	grantType := strings.TrimSpace(r.FormValue("grant_type"))
	if grantType != "client_credentials" {
		oauthTokenError(w, http.StatusBadRequest, "unsupported_grant_type", "only client_credentials is supported")
		return
	}
	clientID := strings.TrimSpace(r.FormValue("client_id"))
	clientSecret := r.FormValue("client_secret")
	if clientID == "" || clientSecret == "" {
		if basicID, basicSecret, ok := r.BasicAuth(); ok {
			if clientID == "" {
				clientID = basicID
			}
			if clientSecret == "" {
				clientSecret = basicSecret
			}
		}
	}
	if clientID == "" || clientSecret == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth2"`)
		oauthTokenError(w, http.StatusUnauthorized, "invalid_client", "client_id and client_secret are required")
		return
	}
	client, found, err := s.findOAuthClientByClientID(r.Context(), clientID)
	if err != nil {
		oauthTokenError(w, http.StatusInternalServerError, "server_error", "cannot look up client")
		return
	}
	if !found || subtle.ConstantTimeCompare([]byte(hashOAuthSecret(clientSecret)), []byte(client.SecretHash)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth2"`)
		oauthTokenError(w, http.StatusUnauthorized, "invalid_client", "invalid client credentials")
		return
	}
	if !client.Enabled {
		oauthTokenError(w, http.StatusUnauthorized, "invalid_client", "client is disabled")
		return
	}
	requestedScopes := strings.Fields(r.FormValue("scope"))
	if len(requestedScopes) == 0 {
		requestedScopes = append([]string(nil), client.Scopes...)
	}
	scopes, errMsg := normalizeOAuthScopes(requestedScopes)
	if errMsg != "" {
		oauthTokenError(w, http.StatusBadRequest, "invalid_scope", errMsg)
		return
	}
	for _, scope := range scopes {
		allowed := false
		for _, clientScope := range client.Scopes {
			if clientScope == scope {
				allowed = true
				break
			}
		}
		if !allowed {
			oauthTokenError(w, http.StatusBadRequest, "invalid_scope", "client is not allowed scope "+scope)
			return
		}
	}
	now := time.Now().UTC()
	ttl := s.oauthTTL()
	rawToken := "dtp_oa_" + randomToken(32)
	access := model.OAuthAccessToken{
		TokenHash: hashOAuthSecret(rawToken), ClientID: client.ClientID, ClientRef: client.ID,
		Scopes: scopes, CreatedAt: now, ExpiresAt: now.Add(ttl),
	}
	tctx := store.WithTenant(r.Context(), client.TenantID)
	if err := s.store.CreateOAuthAccessToken(tctx, access); err != nil {
		oauthTokenError(w, http.StatusInternalServerError, "server_error", "cannot store access token")
		return
	}
	client.LastUsedAt = &now
	client.UpdatedAt = now
	_, _ = s.store.UpdateOAuthClient(tctx, client)
	s.auditSystem(tctx, "oauth.token.issue", client.ClientID, map[string]any{
		"scopes": scopes, "expires_in": int(ttl.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": rawToken,
		"token_type":   "Bearer",
		"expires_in":   int(ttl.Seconds()),
		"scope":        strings.Join(scopes, " "),
	})
}

func oauthTokenError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]any{"error": code, "error_description": description})
}

// ---- OAuth client management (admin) --------------------------------------

// handleListOAuthClients is GET /api/oauth/clients (admin).
func (s *Server) handleListOAuthClients(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	clients, err := s.store.ListOAuthClients(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if clients == nil {
		clients = []model.OAuthClient{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": clients, "scopes": oauthScopeCatalog, "default_scopes": oauthDefaultScopes,
		"token_endpoint": "/oauth/token", "grant_types": []string{"client_credentials"},
	})
}

// handleCreateOAuthClient is POST /api/oauth/clients (admin). The raw secret is
// returned exactly once in the response.
func (s *Server) handleCreateOAuthClient(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Scopes      []string `json:"scopes"`
		Enabled     *bool    `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	if len([]rune(name)) > 80 || len([]rune(body.Description)) > 300 {
		writeError(w, http.StatusBadRequest, "bad_request", "name must be ≤80 and description ≤300 characters")
		return
	}
	scopes, errMsg := normalizeOAuthScopes(body.Scopes)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsg)
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	now := time.Now().UTC()
	secret := newOAuthClientSecret()
	client := model.OAuthClient{
		ID: newID("oauth_cli"), ClientID: "dtp_cli_" + randomToken(9), Name: name,
		Description: strings.TrimSpace(body.Description), Scopes: scopes, Enabled: enabled,
		SecretHash: hashOAuthSecret(secret), SecretPrefix: secretHint(secret),
		CreatedBy: userOf(r).Username, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateOAuthClient(r.Context(), client); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "oauth.client.create", client.ID, map[string]any{
		"client_id": client.ClientID, "scopes": client.Scopes, "enabled": client.Enabled,
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"item": client, "client_id": client.ClientID, "client_secret": secret, "secret_shown_once": true,
	})
}

// handleUpdateOAuthClient is PATCH /api/oauth/clients/{id} (admin).
func (s *Server) handleUpdateOAuthClient(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	client, found, err := s.store.GetOAuthClient(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	var body struct {
		Name        *string   `json:"name"`
		Description *string   `json:"description"`
		Scopes      *[]string `json:"scopes"`
		Enabled     *bool     `json:"enabled"`
	}
	if decodeErr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); decodeErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || len([]rune(name)) > 80 {
			writeError(w, http.StatusBadRequest, "bad_request", "name must be 1–80 characters")
			return
		}
		client.Name = name
	}
	if body.Description != nil {
		if len([]rune(*body.Description)) > 300 {
			writeError(w, http.StatusBadRequest, "bad_request", "description must be at most 300 characters")
			return
		}
		client.Description = strings.TrimSpace(*body.Description)
	}
	if body.Scopes != nil {
		scopes, errMsg := normalizeOAuthScopes(*body.Scopes)
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", errMsg)
			return
		}
		client.Scopes = scopes
	}
	if body.Enabled != nil {
		client.Enabled = *body.Enabled
		if !client.Enabled {
			_, _ = s.store.RevokeOAuthClientTokens(r.Context(), client.ID)
		}
	}
	client.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdateOAuthClient(r.Context(), client)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	s.audit(r, "oauth.client.update", client.ID, map[string]any{
		"client_id": client.ClientID, "scopes": client.Scopes, "enabled": client.Enabled,
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": client})
}

// handleDeleteOAuthClient is DELETE /api/oauth/clients/{id} (admin).
func (s *Server) handleDeleteOAuthClient(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	client, found, err := s.store.GetOAuthClient(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	deleted, err := s.store.DeleteOAuthClient(r.Context(), client.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	s.audit(r, "oauth.client.delete", client.ID, map[string]any{"client_id": client.ClientID})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRotateOAuthClientSecret is POST /api/oauth/clients/{id}/rotate-secret
// (admin): issues a new secret and revokes all existing tokens of the client.
func (s *Server) handleRotateOAuthClientSecret(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	client, found, err := s.store.GetOAuthClient(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	secret := newOAuthClientSecret()
	now := time.Now().UTC()
	updated, err := s.store.UpdateOAuthClientSecret(r.Context(), client.ID, hashOAuthSecret(secret), secretHint(secret), now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	revoked, _ := s.store.RevokeOAuthClientTokens(r.Context(), client.ID)
	client.SecretPrefix = secretHint(secret)
	client.UpdatedAt = now
	s.audit(r, "oauth.client.rotate_secret", client.ID, map[string]any{"client_id": client.ClientID, "revoked_tokens": revoked})
	writeJSON(w, http.StatusOK, map[string]any{
		"item": client, "client_id": client.ClientID, "client_secret": secret, "secret_shown_once": true, "revoked_tokens": revoked,
	})
}

// handleRevokeOAuthClientTokens is POST /api/oauth/clients/{id}/revoke-tokens.
func (s *Server) handleRevokeOAuthClientTokens(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	client, found, err := s.store.GetOAuthClient(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "oauth client not found")
		return
	}
	revoked, err := s.store.RevokeOAuthClientTokens(r.Context(), client.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "oauth.client.revoke_tokens", client.ID, map[string]any{"revoked": revoked})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": revoked})
}

// ---- open API (/api/open/v1) -----------------------------------------------

func openAPILimit(r *http.Request, fallback, max int) (int, string) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return fallback, ""
	}
	parsed, err := parseIntBound(raw, 1, max)
	if err != nil {
		return 0, "limit must be between 1 and " + itoaInt(max)
	}
	return parsed, ""
}

func itoaInt(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

// handleOpenAPIInfo is GET /api/open/v1 — endpoint discovery for any valid token.
func (s *Server) handleOpenAPIInfo(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOAuth(w, r, ""); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "digital-twin-open-api", "version": "v1", "auth": "OAuth2 client_credentials (Authorization: Bearer <access_token>)",
		"token_endpoint": "/oauth/token",
		"endpoints": []map[string]string{
			{"method": "GET", "path": "/api/open/v1/events", "scope": oauthScopeEventsRead, "description": "事件列表（type/severity/status/camera_id/from/to/q/attr.<key>/limit/offset）"},
			{"method": "GET", "path": "/api/open/v1/events/{id}", "scope": oauthScopeEventsRead, "description": "事件详情"},
			{"method": "GET", "path": "/api/open/v1/cameras", "scope": oauthScopeCamerasRead, "description": "相机列表（不含凭据/来源 URL）"},
			{"method": "GET", "path": "/api/open/v1/stats/summary", "scope": oauthScopeStatsRead, "description": "统计摘要（?days=7）"},
			{"method": "POST", "path": "/api/open/v1/detections", "scope": oauthScopeIngestWrite, "description": "写入检测结果（与 ingest 契约一致）"},
		},
	})
}

// handleOpenAPIEvents is GET /api/open/v1/events (scope events:read). It uses
// the same filters as /api/search/events but is tenant-wide (no area scoping).
func (s *Server) handleOpenAPIEvents(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.requireOAuth(w, r, oauthScopeEventsRead)
	if !ok {
		return
	}
	query := r.URL.Query()
	filter := store.EventSearchFilter{
		Type:     strings.TrimSpace(query.Get("type")),
		Severity: strings.TrimSpace(query.Get("severity")),
		Status:   strings.TrimSpace(query.Get("status")),
		CameraID: strings.TrimSpace(query.Get("camera_id")),
		Query:    strings.TrimSpace(query.Get("q")),
		Sort:     strings.TrimSpace(query.Get("sort")),
		Attrs:    map[string]string{},
	}
	if filter.Type != "" && !validSearchEventType(filter.Type) {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown event type")
		return
	}
	if filter.Severity != "" && !validSearchSeverity(filter.Severity) {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown severity")
		return
	}
	from, fromErr := parseSearchTime(query.Get("from"), false)
	if fromErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "from must be RFC3339 or YYYY-MM-DD")
		return
	}
	to, toErr := parseSearchTime(query.Get("to"), true)
	if toErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "to must be RFC3339 or YYYY-MM-DD")
		return
	}
	if from != nil && to != nil && from.After(*to) {
		writeError(w, http.StatusBadRequest, "bad_request", "from must not be after to")
		return
	}
	filter.From, filter.To = from, to
	for key, values := range query {
		if !strings.HasPrefix(key, "attr.") {
			continue
		}
		attrKey := strings.TrimSpace(strings.TrimPrefix(key, "attr."))
		if attrKey == "" || len(values) == 0 || strings.TrimSpace(values[0]) == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "attr.<key> requires a value")
			return
		}
		filter.Attrs[attrKey] = strings.TrimSpace(values[0])
	}
	limit, limitMsg := openAPILimit(r, 50, 200)
	if limitMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", limitMsg)
		return
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		parsed, err := parseIntBound(raw, 0, 100000)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must be between 0 and 100000")
			return
		}
		offset = parsed
	}
	filter.Limit = limit
	filter.Offset = offset
	items, total, err := s.store.SearchEvents(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.Event{}
	}
	items = s.maskEventsForRequest(r, items)
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "limit": limit, "offset": offset, "client_id": principal.ClientID,
	})
}

// handleOpenAPIEvent is GET /api/open/v1/events/{id} (scope events:read).
func (s *Server) handleOpenAPIEvent(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOAuth(w, r, oauthScopeEventsRead); !ok {
		return
	}
	event, err := s.store.GetEvent(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeEventError(w, err)
		return
	}
	masked := s.maskEventsForRequest(r, []model.Event{event})
	writeJSON(w, http.StatusOK, map[string]any{"item": masked[0]})
}

// handleOpenAPICameras is GET /api/open/v1/cameras (scope cameras:read). Source
// URLs (which may embed RTSP credentials) are excluded from the response.
func (s *Server) handleOpenAPICameras(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOAuth(w, r, oauthScopeCamerasRead); !ok {
		return
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	areas, _ := s.store.ListAreas(r.Context())
	areaNames := make(map[string]string, len(areas))
	for _, area := range areas {
		areaNames[area.ID] = area.Name
	}
	items := make([]map[string]any, 0, len(cameras))
	for _, camera := range cameras {
		items = append(items, map[string]any{
			"id": camera.ID, "code": camera.Code, "name": camera.Name, "area_id": camera.AreaID,
			"area_name": areaNames[camera.AreaID], "status": camera.Status,
			"x": camera.X, "y": camera.Y, "z": camera.Z, "heading": camera.Heading,
			"fov_h": camera.FovH, "fov_v": camera.FovV, "range_m": camera.RangeM,
			"record_enabled": camera.RecordEnabled, "stream_url": camera.StreamURL,
			"source_protocol": camera.SourceProtocol, "updated_at": camera.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleOpenAPIStatsSummary is GET /api/open/v1/stats/summary?days=7.
func (s *Server) handleOpenAPIStatsSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireOAuth(w, r, oauthScopeStatsRead); !ok {
		return
	}
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 90)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "days must be between 1 and 90")
			return
		}
		days = parsed
	}
	to := time.Now().UTC()
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	summary, err := s.store.Stats(r.Context(), from, to, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "from": from, "to": to, "summary": summary})
}

// handleOpenAPIIngest is POST /api/open/v1/detections (scope ingest:write): the
// same detection contract as /api/ingest/detections, authenticated by OAuth.
func (s *Server) handleOpenAPIIngest(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.requireOAuth(w, r, oauthScopeIngestWrite)
	if !ok {
		return
	}
	limit := s.maxBodyBytes
	if limit <= 0 {
		limit = maxIngestBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds the configured limit")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	ctx := store.WithTenant(r.Context(), principal.TenantID)
	s.acceptIngest(w, r.WithContext(ctx), body)
}

// serveOAuthOpenAPI authenticates an OAuth2 bearer token and dispatches an
// /api/open/ request with the principal + token tenant in the context. Non-JWT
// credentials on the open API are rejected (JWT sessions cannot call it).
func (s *Server) serveOAuthOpenAPI(next http.Handler, w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticateOAuthRequest(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, "invalid_token", "a valid OAuth2 access token is required")
		return
	}
	ctx, tenantID, resolved := s.resolveTenant(w, r, principal.TenantID)
	if !resolved {
		return
	}
	s.metrics.RecordTenantRequest(tenantID)
	setRequestLogActor(r, "oauth:"+principal.ClientID)
	ctx = context.WithValue(ctx, oauthPrincipalKey{}, principal)
	next.ServeHTTP(w, r.WithContext(ctx))
}

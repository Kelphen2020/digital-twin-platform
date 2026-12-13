package api

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// downloadToken grants a single download of one export artifact (P47.0). The
// presigned object-storage URL is intentionally short-lived but replayable
// within its window; a one-shot token removes that window entirely.
type downloadToken struct {
	tenantID  string
	jobID     string
	issuedBy  string
	expiresAt time.Time
}

// downloadTokenStore keeps one-shot tokens in memory with opportunistic
// eviction. Tokens are process-local: the API instance that issues the redirect
// is the one that must serve it (clients follow the redirect immediately).
type downloadTokenStore struct {
	mu     sync.Mutex
	ttl    time.Duration
	tokens map[string]downloadToken
	// burnt keeps recently consumed tokens for a short while so a replay can be
	// attributed in the audit log (P48.0).
	burnt map[string]downloadToken
}

// newDownloadTokenStore builds a store with the given lifetime (0 disables it).
func newDownloadTokenStore(ttl time.Duration) *downloadTokenStore {
	return &downloadTokenStore{ttl: ttl, tokens: make(map[string]downloadToken), burnt: make(map[string]downloadToken)}
}

// issue creates a fresh token for (tenant, job) and returns it with its expiry.
func (s *downloadTokenStore) issue(tenantID, jobID, issuedBy string) (string, time.Time) {
	if s.ttl <= 0 {
		return "", time.Time{}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := time.Now().Add(s.ttl)
	s.mu.Lock()
	if len(s.tokens) > 512 {
		now := time.Now()
		for existing, entry := range s.tokens {
			if now.After(entry.expiresAt) {
				delete(s.tokens, existing)
			}
		}
	}
	s.tokens[token] = downloadToken{tenantID: tenantID, jobID: jobID, issuedBy: issuedBy, expiresAt: expires}
	s.mu.Unlock()
	return token, expires
}

// consume validates and burns a token, returning the issuer on success. A
// second use always fails.
func (s *downloadTokenStore) consume(token, tenantID, jobID string) (string, bool) {
	if s.ttl <= 0 || token == "" {
		return "", false
	}
	s.mu.Lock()
	entry, ok := s.tokens[token]
	if ok {
		delete(s.tokens, token) // burn on first use, even if the match fails below
		if len(s.burnt) > 512 {
			now := time.Now()
			for existing, burnt := range s.burnt {
				if now.After(burnt.expiresAt) {
					delete(s.burnt, existing)
				}
			}
		}
		s.burnt[token] = entry
	}
	s.mu.Unlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return "", false
	}
	if entry.tenantID != tenantID || entry.jobID != jobID {
		return "", false
	}
	return entry.issuedBy, true
}

// issuerOf returns the issuer of an already-consumed (burnt) token so replays can
// be attributed in the audit trail.
func (s *downloadTokenStore) issuerOf(token string) string {
	if s == nil || token == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.burnt[token].issuedBy
}

// active reports whether token issuing is enabled.
func (s *downloadTokenStore) active() bool { return s != nil && s.ttl > 0 }

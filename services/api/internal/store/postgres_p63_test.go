package store_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresOAuthAndIntegrations covers P63 persistence: OAuth clients +
// access tokens (hash lookup/revocation) and outbound integration adapters +
// delivery history, including tenant isolation.
func TestPostgresOAuthAndIntegrations(t *testing.T) {
	url := os.Getenv("PG_TEST_URL")
	if url == "" {
		t.Skip("PG_TEST_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	pg, err := store.NewPostgres(ctx, url)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer pg.Close()
	now := time.Now().UTC()
	suffix := now.Format("150405.000000")
	other := store.WithTenant(ctx, "tenant_p63_other")

	// ---- OAuth clients ----
	client := model.OAuthClient{
		ID: "oauth_cli_pg_" + suffix, ClientID: "dtp_cli_pg_" + suffix,
		Name: "PG 集成客户端", Description: "p63 test", Scopes: []string{"events:read", "cameras:read"},
		Enabled: true, SecretHash: "hash-" + suffix, SecretPrefix: "dtp_cs_pg…", CreatedBy: "admin",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := pg.CreateOAuthClient(ctx, client); err != nil {
		t.Fatalf("create oauth client: %v", err)
	}
	got, found, err := pg.GetOAuthClient(ctx, client.ID)
	if err != nil || !found {
		t.Fatalf("get oauth client: found=%v err=%v", found, err)
	}
	if got.ClientID != client.ClientID || got.Name != client.Name || got.SecretHash != client.SecretHash ||
		got.SecretPrefix != client.SecretPrefix || !got.Enabled || len(got.Scopes) != 2 || got.Scopes[1] != "cameras:read" {
		t.Fatalf("oauth client round-trip wrong: %+v", got)
	}
	byClientID, found, err := pg.GetOAuthClientByClientID(ctx, client.ClientID)
	if err != nil || !found || byClientID.ID != client.ID {
		t.Fatalf("get oauth client by client_id: found=%v err=%v", found, err)
	}
	// List contains ours; tenant isolation.
	list, err := pg.ListOAuthClients(ctx)
	if err != nil {
		t.Fatalf("list oauth clients: %v", err)
	}
	foundInList := false
	for _, item := range list {
		if item.ID == client.ID {
			foundInList = true
		}
	}
	if !foundInList {
		t.Fatalf("oauth client missing from list: %+v", list)
	}
	if _, otherFound, _ := pg.GetOAuthClient(other, client.ID); otherFound {
		t.Fatal("oauth client leaked to another tenant")
	}
	if otherList, _ := pg.ListOAuthClients(other); len(otherList) != 0 {
		t.Fatalf("oauth clients leaked to other tenant: %+v", otherList)
	}
	// Update mutable fields.
	client.Name = "PG 集成客户端 v2"
	client.Enabled = false
	client.Scopes = []string{"events:read"}
	client.UpdatedAt = now.Add(time.Minute)
	used := now.Add(30 * time.Second)
	client.LastUsedAt = &used
	if updated, err := pg.UpdateOAuthClient(ctx, client); err != nil || !updated {
		t.Fatalf("update oauth client: updated=%v err=%v", updated, err)
	}
	got, _, _ = pg.GetOAuthClient(ctx, client.ID)
	if got.Name != "PG 集成客户端 v2" || got.Enabled || len(got.Scopes) != 1 || got.LastUsedAt == nil || !got.LastUsedAt.Equal(used) {
		t.Fatalf("oauth client update wrong: %+v", got)
	}
	if got.SecretHash != client.SecretHash {
		t.Fatalf("update must not change secret hash: %+v", got)
	}
	// Update secret.
	if updated, err := pg.UpdateOAuthClientSecret(ctx, client.ID, "new-hash-"+suffix, "dtp_cs_new…", now.Add(2*time.Minute)); err != nil || !updated {
		t.Fatalf("update oauth secret: updated=%v err=%v", updated, err)
	}
	got, _, _ = pg.GetOAuthClient(ctx, client.ID)
	if got.SecretHash != "new-hash-"+suffix || got.SecretPrefix != "dtp_cs_new…" {
		t.Fatalf("oauth secret update wrong: %+v", got)
	}

	// ---- OAuth access tokens ----
	tokenA := model.OAuthAccessToken{
		TokenHash: "th_pg_a_" + suffix, ClientID: client.ClientID, ClientRef: client.ID,
		Scopes: []string{"events:read"}, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	tokenB := model.OAuthAccessToken{
		TokenHash: "th_pg_b_" + suffix, ClientID: client.ClientID, ClientRef: client.ID,
		Scopes: []string{"events:read", "cameras:read"}, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := pg.CreateOAuthAccessToken(ctx, tokenA); err != nil {
		t.Fatalf("create token A: %v", err)
	}
	if err := pg.CreateOAuthAccessToken(ctx, tokenB); err != nil {
		t.Fatalf("create token B: %v", err)
	}
	// Lookup by hash ignores tenant context (token hash is a global primary key).
	gotToken, found, err := pg.GetOAuthAccessTokenByHash(ctx, tokenA.TokenHash)
	if err != nil || !found {
		t.Fatalf("get token by hash: found=%v err=%v", found, err)
	}
	if gotToken.ClientID != client.ClientID || gotToken.ClientRef != client.ID || gotToken.TenantID == "" ||
		len(gotToken.Scopes) != 1 || gotToken.Scopes[0] != "events:read" || gotToken.RevokedAt != nil || !gotToken.ExpiresAt.After(now) {
		t.Fatalf("token round-trip wrong: %+v", gotToken)
	}
	if _, otherFound, _ := pg.GetOAuthAccessTokenByHash(other, tokenA.TokenHash); !otherFound {
		t.Fatal("token hash lookup should be global (middleware has no tenant)")
	}
	if _, found, _ := pg.GetOAuthAccessTokenByHash(ctx, "th_pg_missing_"+suffix); found {
		t.Fatal("missing token should not be found")
	}
	// Revoke all tokens of the client.
	revoked, err := pg.RevokeOAuthClientTokens(ctx, client.ID)
	if err != nil || revoked != 2 {
		t.Fatalf("revoke tokens: count=%d err=%v", revoked, err)
	}
	gotToken, _, _ = pg.GetOAuthAccessTokenByHash(ctx, tokenA.TokenHash)
	if gotToken.RevokedAt == nil {
		t.Fatalf("token A should be revoked: %+v", gotToken)
	}
	gotToken, _, _ = pg.GetOAuthAccessTokenByHash(ctx, tokenB.TokenHash)
	if gotToken.RevokedAt == nil {
		t.Fatalf("token B should be revoked: %+v", gotToken)
	}
	// Revoking again affects nothing.
	if again, _ := pg.RevokeOAuthClientTokens(ctx, client.ID); again != 0 {
		t.Fatalf("second revoke should be 0, got %d", again)
	}
	// Delete client → tokens removed too.
	if deleted, err := pg.DeleteOAuthClient(ctx, client.ID); err != nil || !deleted {
		t.Fatalf("delete oauth client: deleted=%v err=%v", deleted, err)
	}
	if _, found, _ := pg.GetOAuthClient(ctx, client.ID); found {
		t.Fatal("oauth client still found after delete")
	}
	if _, found, _ := pg.GetOAuthAccessTokenByHash(ctx, tokenA.TokenHash); found {
		t.Fatal("tokens should be deleted with the client")
	}
	if deleted, _ := pg.DeleteOAuthClient(other, client.ID); deleted {
		t.Fatal("other tenant must not delete")
	}

	// ---- integration adapters ----
	adapter := model.IntegrationAdapter{
		ID: "int_pg_" + suffix, Name: "PG 消防适配器", Kind: "fire", Description: "p63",
		WebhookURL: "http://127.0.0.1:9/fire", Secret: "secret-pg-" + suffix, SecretHint: "secret-pg…",
		Enabled: true, EventTypes: []string{"smoke", "intrusion"}, Severities: []string{"critical"},
		TimeoutSeconds: 4, MaxAttempts: 3, BackoffSeconds: 1, SignatureHeader: "X-DTP-Signature",
		CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}
	if err := pg.CreateIntegrationAdapter(ctx, adapter); err != nil {
		t.Fatalf("create integration adapter: %v", err)
	}
	gotAdapter, found, err := pg.GetIntegrationAdapter(ctx, adapter.ID)
	if err != nil || !found {
		t.Fatalf("get integration adapter: found=%v err=%v", found, err)
	}
	if gotAdapter.Name != adapter.Name || gotAdapter.Kind != "fire" || gotAdapter.WebhookURL != adapter.WebhookURL ||
		gotAdapter.Secret != adapter.Secret || gotAdapter.SecretHint != adapter.SecretHint || !gotAdapter.Enabled ||
		len(gotAdapter.EventTypes) != 2 || gotAdapter.EventTypes[0] != "smoke" || len(gotAdapter.Severities) != 1 ||
		gotAdapter.TimeoutSeconds != 4 || gotAdapter.MaxAttempts != 3 || gotAdapter.BackoffSeconds != 1 ||
		gotAdapter.SignatureHeader != "X-DTP-Signature" {
		t.Fatalf("integration adapter round-trip wrong: %+v", gotAdapter)
	}
	if list, _ := pg.ListIntegrationAdapters(ctx); len(list) == 0 {
		t.Fatal("adapter list should not be empty")
	}
	if _, otherFound, _ := pg.GetIntegrationAdapter(other, adapter.ID); otherFound {
		t.Fatal("integration adapter leaked to another tenant")
	}
	if otherList, _ := pg.ListIntegrationAdapters(other); len(otherList) != 0 {
		t.Fatalf("adapters leaked to other tenant: %+v", otherList)
	}
	// Update: change name/attempts and keep the secret (empty secret → COALESCE keeps it).
	adapter.Name = "PG 消防适配器 v2"
	adapter.MaxAttempts = 2
	adapter.Secret = ""
	adapter.Enabled = false
	adapter.UpdatedAt = now.Add(time.Minute)
	if updated, err := pg.UpdateIntegrationAdapter(ctx, adapter); err != nil || !updated {
		t.Fatalf("update integration adapter: updated=%v err=%v", updated, err)
	}
	gotAdapter, _, _ = pg.GetIntegrationAdapter(ctx, adapter.ID)
	if gotAdapter.Name != "PG 消防适配器 v2" || gotAdapter.MaxAttempts != 2 || gotAdapter.Enabled ||
		gotAdapter.Secret != "secret-pg-"+suffix || gotAdapter.SecretHint != "secret-pg…" {
		t.Fatalf("adapter update wrong: %+v", gotAdapter)
	}
	// Update with a new secret.
	adapter.Secret = "new-secret-" + suffix
	adapter.SecretHint = "new-secret…"
	adapter.UpdatedAt = now.Add(2 * time.Minute)
	if _, err := pg.UpdateIntegrationAdapter(ctx, adapter); err != nil {
		t.Fatalf("update adapter secret: %v", err)
	}
	gotAdapter, _, _ = pg.GetIntegrationAdapter(ctx, adapter.ID)
	if gotAdapter.Secret != "new-secret-"+suffix || gotAdapter.SecretHint != "new-secret…" {
		t.Fatalf("adapter secret update wrong: %+v", gotAdapter)
	}

	// ---- integration deliveries ----
	deliveryA := model.IntegrationDelivery{
		ID: "dlv_pg_a_" + suffix, AdapterID: adapter.ID, AdapterName: adapter.Name, Kind: "fire",
		EventID: "evt_pg_a_" + suffix, EventType: "smoke", Severity: "critical", CameraID: "cam_006", CameraCode: "CAM-006",
		Status: "success", Attempts: 1, HTTPStatus: 200, DurationMS: 12, RequestSHA256: "abc", ResponseSnippet: "{\"ok\":true}",
		TriggeredBy: "auto", CreatedAt: now,
	}
	deliveryB := model.IntegrationDelivery{
		ID: "dlv_pg_b_" + suffix, AdapterID: adapter.ID, AdapterName: adapter.Name, Kind: "fire",
		EventID: "evt_pg_b_" + suffix, EventType: "smoke", Severity: "critical", CameraID: "cam_006", CameraCode: "CAM-006",
		Status: "failed", Attempts: 2, HTTPStatus: 500, DurationMS: 30, Error: "webhook returned HTTP 500",
		TriggeredBy: "manual", CreatedAt: now.Add(time.Second),
	}
	if err := pg.CreateIntegrationDelivery(ctx, deliveryA); err != nil {
		t.Fatalf("create delivery A: %v", err)
	}
	if err := pg.CreateIntegrationDelivery(ctx, deliveryB); err != nil {
		t.Fatalf("create delivery B: %v", err)
	}
	byAdapter, err := pg.ListIntegrationDeliveries(ctx, store.IntegrationDeliveryFilter{AdapterID: adapter.ID, Limit: 50})
	if err != nil {
		t.Fatalf("list deliveries: %v", err)
	}
	foundA, foundB := false, false
	firstIndex := -1
	for i, item := range byAdapter {
		switch item.ID {
		case deliveryA.ID:
			foundA = true
			if item.Status != "success" || item.HTTPStatus != 200 || item.TriggeredBy != "auto" || item.RequestSHA256 != "abc" {
				t.Fatalf("delivery A wrong: %+v", item)
			}
		case deliveryB.ID:
			foundB = true
			if item.Status != "failed" || item.Attempts != 2 || item.Error == "" || item.TriggeredBy != "manual" {
				t.Fatalf("delivery B wrong: %+v", item)
			}
		}
		if i == 0 {
			firstIndex = 0
		}
	}
	_ = firstIndex
	if !foundA || !foundB {
		t.Fatalf("deliveries missing from list: A=%v B=%v", foundA, foundB)
	}
	// Newest first: B (created one second later) should appear before A.
	indexOf := func(id string) int {
		for i, item := range byAdapter {
			if item.ID == id {
				return i
			}
		}
		return -1
	}
	if indexOf(deliveryB.ID) > indexOf(deliveryA.ID) {
		t.Fatalf("deliveries should be newest first: B=%d A=%d", indexOf(deliveryB.ID), indexOf(deliveryA.ID))
	}
	byEvent, _ := pg.ListIntegrationDeliveries(ctx, store.IntegrationDeliveryFilter{EventID: deliveryA.EventID, Limit: 50})
	if len(byEvent) != 1 || byEvent[0].ID != deliveryA.ID {
		t.Fatalf("delivery event filter wrong: %+v", byEvent)
	}
	if limited, _ := pg.ListIntegrationDeliveries(ctx, store.IntegrationDeliveryFilter{AdapterID: adapter.ID, Limit: 1}); len(limited) != 1 {
		t.Fatalf("delivery limit not applied: %d", len(limited))
	}
	if otherDeliveries, _ := pg.ListIntegrationDeliveries(other, store.IntegrationDeliveryFilter{AdapterID: adapter.ID}); len(otherDeliveries) != 0 {
		t.Fatalf("deliveries leaked to another tenant: %+v", otherDeliveries)
	}
	// Delete adapter; deliveries kept.
	if deleted, err := pg.DeleteIntegrationAdapter(ctx, adapter.ID); err != nil || !deleted {
		t.Fatalf("delete adapter: deleted=%v err=%v", deleted, err)
	}
	if _, found, _ := pg.GetIntegrationAdapter(ctx, adapter.ID); found {
		t.Fatal("adapter still found after delete")
	}
	if kept, _ := pg.ListIntegrationDeliveries(ctx, store.IntegrationDeliveryFilter{AdapterID: adapter.ID, Limit: 50}); len(kept) < 2 {
		t.Fatalf("deliveries should survive adapter deletion: %d", len(kept))
	}
	if deleted, _ := pg.DeleteIntegrationAdapter(other, adapter.ID); deleted {
		t.Fatal("other tenant must not delete adapter")
	}
	// Sanity: ids contain the suffix.
	if !strings.Contains(adapter.ID, suffix) || !strings.Contains(deliveryA.ID, suffix) {
		t.Fatalf("unexpected ids: %s %s", adapter.ID, deliveryA.ID)
	}
}

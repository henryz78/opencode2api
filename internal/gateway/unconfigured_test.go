package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"opencode2api/internal/config"
	"opencode2api/internal/telemetry"
)

func TestUnconfiguredGatewayHealthInferenceAndHotReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	res, err := config.EnsureConfig(path, func(key string) string {
		if key == "WEBUI_PASSWORD" {
			return "bootstrap-password-123"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("EnsureConfig failed: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	level := new(slog.LevelVar)
	hub := telemetry.LogHub(200)
	redactor := config.SecretRedactor()
	redactor.Replace(cfg)
	logger := telemetry.StructuredLogger(level, hub, redactor)
	monitor := telemetry.Monitor()

	manager, err := RuntimeManager(ctx, path, cfg, logger, monitor, hub, redactor, level)
	if err != nil {
		t.Fatalf("RuntimeManager failed in unconfigured mode: %v", err)
	}
	defer manager.Shutdown()

	// Plaintext bootstrap password must be migrated to Argon2id and backup deleted.
	persisted, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load after migration failed: %v", err)
	}
	if persisted.WebUI.Password != "" || !config.VerifyPassword(persisted.WebUI.PasswordHash, "bootstrap-password-123") {
		t.Fatalf("expected bootstrap password to be hashed on disk")
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("expected plaintext backup %s.bak to be removed", path)
	}

	handler := manager.Handler()

	// /healthz must return HTTP 200 in setup_required state so Railway does not restart the container.
	healthRec := httptest.NewRecorder()
	handler.ServeHTTP(healthRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected /healthz 200, got %d: %s", healthRec.Code, healthRec.Body.String())
	}
	var health healthResponse
	if err := json.Unmarshal(healthRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if health.Status != "setup_required" || health.Ready || health.Models.Status != "unconfigured" || !slices.Contains(health.Issues, "no_upstream_keys") {
		t.Fatalf("unexpected unconfigured health payload: %+v", health)
	}

	// /v1/models returns 200 with empty model list when authenticated.
	modelsReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	modelsReq.Header.Set("Authorization", "Bearer "+res.GeneratedServerKey)
	modelsRec := httptest.NewRecorder()
	handler.ServeHTTP(modelsRec, modelsReq)
	if modelsRec.Code != http.StatusOK {
		t.Fatalf("expected /v1/models 200, got %d: %s", modelsRec.Code, modelsRec.Body.String())
	}

	// Unauthenticated inference still gets 401.
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"gpt-5","messages":[]}`)))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without server key, got %d", unauthRec.Code)
	}

	// Authenticated inference routes return clear 503 without panicking.
	for _, endpoint := range []string{"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/systemone"} {
		req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(`{"model":"gpt-5"}`))
		req.Header.Set("Authorization", "Bearer "+res.GeneratedServerKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: expected 503 when unconfigured, got %d: %s", endpoint, rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("upstream_unconfigured")) {
			t.Fatalf("%s: expected upstream_unconfigured error body, got %s", endpoint, rec.Body.String())
		}
	}

	// Hot reload via manager.Update (same path WebUI uses) immediately enables upstream credentials.
	if _, err := manager.Update(func(c *config.Config) error {
		c.ZenKeys = []string{"sk-zen-live-test-key"}
		return nil
	}); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !manager.Config().HasUpstreamCredentials() {
		t.Fatalf("expected HasUpstreamCredentials=true after hot reload")
	}
}

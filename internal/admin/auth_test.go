package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"opencode2api/internal/config"
	"opencode2api/internal/gateway"
	"opencode2api/internal/telemetry"
)

func TestAdminLoginAndCSRFBehindHTTPSProxy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if _, err := config.EnsureConfig(path, func(key string) string {
		if key == "WEBUI_PASSWORD" {
			return "railway-admin-pass-123"
		}
		return ""
	}); err != nil {
		t.Fatalf("EnsureConfig: %v", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	level := new(slog.LevelVar)
	hub := telemetry.LogHub(200)
	redactor := config.SecretRedactor()
	redactor.Replace(cfg)
	logger := telemetry.StructuredLogger(level, hub, redactor)
	monitor := telemetry.Monitor()
	manager, err := gateway.RuntimeManager(ctx, path, cfg, logger, monitor, hub, redactor, level)
	if err != nil {
		t.Fatalf("RuntimeManager: %v", err)
	}
	defer manager.Shutdown()

	handler := New(manager, monitor, hub, logger).Handler()

	// Login behind Railway HTTPS proxy (including multi-hop X-Forwarded-Proto).
	loginReq := httptest.NewRequest(http.MethodPost, "http://demo.up.railway.app/api/auth/login", bytes.NewBufferString(`{"username":"admin","password":"railway-admin-pass-123"}`))
	loginReq.Host = "demo.up.railway.app"
	loginReq.Header.Set("X-Forwarded-Proto", "https, http")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != adminCookieName || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected session cookie attributes: %+v", cookies)
	}
	var loginBody struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginBody); err != nil || loginBody.CSRFToken == "" {
		t.Fatalf("missing csrf_token in login response: %s", loginRec.Body.String())
	}

	// Mutating request with matching https Origin and default :443 on Host must pass.
	createReq := httptest.NewRequest(http.MethodPost, "http://demo.up.railway.app:443/api/api-keys", bytes.NewBufferString(`{"name":"railway-client"}`))
	createReq.Host = "demo.up.railway.app:443"
	createReq.Header.Set("X-Forwarded-Proto", "https, http")
	createReq.Header.Set("Origin", "https://demo.up.railway.app")
	createReq.Header.Set("X-CSRF-Token", loginBody.CSRFToken)
	createReq.AddCookie(cookies[0])
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 behind HTTPS proxy, got %d: %s", createRec.Code, createRec.Body.String())
	}

	// Downgraded http Origin must be rejected.
	badOriginReq := httptest.NewRequest(http.MethodPost, "http://demo.up.railway.app/api/api-keys", bytes.NewBufferString(`{"name":"bad"}`))
	badOriginReq.Host = "demo.up.railway.app"
	badOriginReq.Header.Set("X-Forwarded-Proto", "https")
	badOriginReq.Header.Set("Origin", "http://demo.up.railway.app")
	badOriginReq.Header.Set("X-CSRF-Token", loginBody.CSRFToken)
	badOriginReq.AddCookie(cookies[0])
	badOriginRec := httptest.NewRecorder()
	handler.ServeHTTP(badOriginRec, badOriginReq)
	if badOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for downgraded origin, got %d", badOriginRec.Code)
	}
}

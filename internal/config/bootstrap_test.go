package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mapGetenv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestEnsureConfigDefaultsAndRandomSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "config.json")
	res, err := EnsureConfig(path, mapGetenv(nil))
	if err != nil {
		t.Fatalf("EnsureConfig failed: %v", err)
	}
	if !res.Created {
		t.Fatalf("expected Created=true")
	}
	if res.WebUIUsername != "admin" {
		t.Fatalf("expected default username admin, got %q", res.WebUIUsername)
	}
	if len(res.GeneratedWebUIPassword) < 10 {
		t.Fatalf("expected generated password >= 10 chars, got %d", len(res.GeneratedWebUIPassword))
	}
	if !strings.HasPrefix(res.GeneratedServerKey, "sk-local-") || len(res.GeneratedServerKey) < 16 {
		t.Fatalf("unexpected generated server key format: %q", res.GeneratedServerKey)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load bootstrapped config failed: %v", err)
	}
	if !cfg.WebUI.Enabled || cfg.WebUI.Username != "admin" || cfg.WebUI.Password != res.GeneratedWebUIPassword {
		t.Fatalf("unexpected webui config: %+v", cfg.WebUI)
	}
	if !slices.Equal(cfg.ServerKeys, []string{res.GeneratedServerKey}) {
		t.Fatalf("unexpected server keys: %v", cfg.ServerKeys)
	}
	if cfg.HasUpstreamCredentials() {
		t.Fatalf("expected unconfigured upstream credentials by default")
	}
}

func TestEnsureConfigEnvVars(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	env := map[string]string{
		"WEBUI_USERNAME":  "ops",
		"WEBUI_PASSWORD":  "super-secret-pass-123",
		"SERVER_API_KEY":  "sk-key-one, sk-key-two , sk-key-one",
		"ZEN_API_KEYS":    "zen-a, zen-b",
		"GO_API_KEYS":     "go-a",
		"ALLOW_ANONYMOUS": "true",
	}
	res, err := EnsureConfig(path, mapGetenv(env))
	if err != nil {
		t.Fatalf("EnsureConfig failed: %v", err)
	}
	if !res.Created || res.GeneratedWebUIPassword != "" || res.GeneratedServerKey != "" {
		t.Fatalf("unexpected bootstrap result: %+v", res)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.WebUI.Username != "ops" || cfg.WebUI.Password != "super-secret-pass-123" {
		t.Fatalf("unexpected webui account: %+v", cfg.WebUI)
	}
	if !slices.Equal(cfg.ServerKeys, []string{"sk-key-one", "sk-key-two"}) {
		t.Fatalf("unexpected server keys: %v", cfg.ServerKeys)
	}
	if !slices.Equal(cfg.ZenKeys, []string{"zen-a", "zen-b"}) || !slices.Equal(cfg.GoKeys, []string{"go-a"}) || !cfg.Anonymous {
		t.Fatalf("unexpected upstream config: zen=%v go=%v anon=%v", cfg.ZenKeys, cfg.GoKeys, cfg.Anonymous)
	}
}

func TestEnsureConfigDoesNotOverwriteExisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	original := []byte(`{"sentinel":"keep"}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := EnsureConfig(path, mapGetenv(map[string]string{
		"WEBUI_PASSWORD": "another-password-123",
		"SERVER_API_KEY": "sk-other-key-123456",
	}))
	if err != nil {
		t.Fatalf("EnsureConfig failed on existing file: %v", err)
	}
	if res.Created {
		t.Fatalf("expected Created=false for existing file")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("existing config was modified: %s", string(got))
	}
}

func TestEnsureConfigRejectsShortPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if _, err := EnsureConfig(path, mapGetenv(map[string]string{"WEBUI_PASSWORD": "short"})); err == nil {
		t.Fatalf("expected error for short WEBUI_PASSWORD")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config file should not be created when validation fails")
	}
}

func TestNormalizeEmptyUpstreamRequiresWebUI(t *testing.T) {
	cfg := defaultConfig()
	cfg.ServerKeys = []string{"sk-local-test-key-012345"}
	cfg.WebUI.Enabled = false
	if _, err := Normalize("config.json", cfg); err == nil {
		t.Fatalf("expected error when WebUI is disabled and no upstream credentials exist")
	}

	cfg.WebUI.Enabled = true
	cfg.WebUI.Username = "admin"
	cfg.WebUI.Password = "valid-password-123"
	if _, err := Normalize("config.json", cfg); err != nil {
		t.Fatalf("expected WebUI-enabled unconfigured config to pass Normalize: %v", err)
	}
}

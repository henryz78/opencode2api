package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// BootstrapResult summarizes a first-run configuration generated from
// environment variables. Generated secrets are populated only when the
// corresponding environment variable was not supplied, so callers can print
// them once at startup without echoing user-provided credentials.
type BootstrapResult struct {
	Created                bool
	WebUIUsername          string
	GeneratedWebUIPassword string
	GeneratedServerKey     string
}

// EnsureConfig creates an initial config.json at path from environment
// variables when path does not exist. If path already exists, it is left
// untouched so persisted WebUI edits, keys, and OAuth credentials are never
// overwritten.
func EnsureConfig(path string, getenv func(string) string) (BootstrapResult, error) {
	if _, err := os.Stat(path); err == nil {
		return BootstrapResult{}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return BootstrapResult{}, fmt.Errorf("stat %s: %w", path, err)
	}
	if getenv == nil {
		getenv = os.Getenv
	}

	username := strings.TrimSpace(getenv("WEBUI_USERNAME"))
	if username == "" {
		username = "admin"
	}

	var result BootstrapResult
	password := getenv("WEBUI_PASSWORD")
	if password == "" {
		generated, err := randomSecret(18)
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("generate initial webui password: %w", err)
		}
		password = generated
		result.GeneratedWebUIPassword = generated
	}

	serverKeys := parseCSVEnv(getenv("SERVER_API_KEY"))
	if len(serverKeys) == 0 {
		generated, err := randomServerKey()
		if err != nil {
			return BootstrapResult{}, fmt.Errorf("generate initial server API key: %w", err)
		}
		serverKeys = []string{generated}
		result.GeneratedServerKey = generated
	}

	anonymous := false
	if raw := strings.TrimSpace(getenv("ALLOW_ANONYMOUS")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return BootstrapResult{}, errors.New("ALLOW_ANONYMOUS must be a boolean (true or false)")
		}
		anonymous = parsed
	}

	cfg := defaultConfig()
	cfg.Listen = "0.0.0.0:8080"
	cfg.ServerKeys = serverKeys
	cfg.ZenKeys = parseCSVEnv(getenv("ZEN_API_KEYS"))
	cfg.GoKeys = parseCSVEnv(getenv("GO_API_KEYS"))
	cfg.Anonymous = anonymous
	cfg.Proxies = []string{"direct"}
	cfg.WebUI.Enabled = true
	cfg.WebUI.Username = username
	cfg.WebUI.Password = password

	normalized, err := Normalize(path, cfg)
	if err != nil {
		return BootstrapResult{}, err
	}
	if normalized.ZenKeys == nil {
		normalized.ZenKeys = []string{}
	}
	if normalized.GoKeys == nil {
		normalized.GoKeys = []string{}
	}

	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return BootstrapResult{}, fmt.Errorf("create config directory %s: %w", dir, err)
		}
	}
	if err := SaveAtomic(path, normalized); err != nil {
		return BootstrapResult{}, err
	}

	result.Created = true
	result.WebUIUsername = normalized.WebUI.Username
	return result, nil
}

func parseCSVEnv(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		value := strings.TrimSpace(part)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func randomSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomServerKey() (string, error) {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return "sk-local-" + hex.EncodeToString(buf[:]), nil
}

// Command opencode2api starts the API gateway and its management interface.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	adminui "opencode2api/internal/admin"
	"opencode2api/internal/buildinfo"
	"opencode2api/internal/config"
	"opencode2api/internal/gateway"
	"opencode2api/internal/telemetry"
)

// version remains the linker injection point used by release builds.
var version = "dev"

type listenMode struct {
	apiAddr    string
	webAddr    string
	singlePort bool
}

// main loads or bootstraps the configuration, starts the gateway runtime and
// its HTTP server(s), and shuts them down on SIGINT or SIGTERM.
func main() {
	buildinfo.Version = version
	defaultConfigPath := strings.TrimSpace(os.Getenv("CONFIG_PATH"))
	if defaultConfigPath == "" {
		defaultConfigPath = "config.json"
	}
	configPath := flag.String("config", defaultConfigPath, "path to config.json")
	listen := flag.String("listen", "", "override the configured API listen address")
	webListen := flag.String("web-listen", "", "override the configured WebUI listen address")
	flag.Parse()

	bootstrap, err := config.EnsureConfig(*configPath, os.Getenv)
	if err != nil {
		slog.Error("configuration bootstrap failed", "error", err)
		os.Exit(1)
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		// No validated configuration exists to seed the redactor yet. Parse
		// errors can quote credential-bearing input, so keep this log generic.
		slog.Error("configuration could not be loaded; check JSON, required fields, and file permissions")
		os.Exit(1)
	}

	listenOverride := *listen
	if listenOverride == "" {
		listenOverride = os.Getenv("LISTEN_ADDRESS")
	}
	webListenOverride := *webListen
	if webListenOverride == "" {
		webListenOverride = os.Getenv("WEBUI_LISTEN_ADDRESS")
	}
	mode, err := resolveListenMode(
		cfg.Listen,
		cfg.WebUI.Listen,
		cfg.WebUI.Enabled,
		listenOverride,
		webListenOverride,
		os.Getenv("PORT"),
		os.Getenv("SINGLE_PORT"),
	)
	if err != nil {
		slog.Error("invalid listen configuration", "error", err)
		os.Exit(1)
	}
	cfg.Listen = mode.apiAddr
	if cfg.WebUI.Enabled || strings.TrimSpace(webListenOverride) != "" {
		cfg.WebUI.Listen = mode.webAddr
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	level := new(slog.LevelVar)
	telemetry.SetLogLevel(level, cfg.Logging.Level)
	hub := telemetry.LogHub(cfg.Logging.RingSize)
	redactor := config.SecretRedactor()
	redactor.Replace(cfg)
	logger := telemetry.StructuredLogger(level, hub, redactor)
	monitor := telemetry.Monitor()
	manager, err := gateway.RuntimeManager(ctx, *configPath, cfg, logger, monitor, hub, redactor, level)
	if err != nil {
		logger.Error("failed to initialize runtime", "component", "runtime", "event", "runtime_initialization_failed", "error", err)
		os.Exit(1)
	}
	defer manager.Shutdown()

	// Write one-time generated bootstrap secrets directly to stdout so they are
	// neither redacted by the structured logger nor retained in the WebUI log ring.
	if bootstrap.Created {
		fmt.Fprintf(os.Stdout, "[bootstrap] Initialized %s from environment variables (webui user: %s).\n", *configPath, bootstrap.WebUIUsername)
		if bootstrap.GeneratedWebUIPassword != "" {
			fmt.Fprintf(os.Stdout, "[bootstrap] Generated initial WebUI password (shown once): %s\n", bootstrap.GeneratedWebUIPassword)
		}
		if bootstrap.GeneratedServerKey != "" {
			fmt.Fprintf(os.Stdout, "[bootstrap] Generated initial local API key (shown once): %s\n", bootstrap.GeneratedServerKey)
		}
		if !cfg.HasUpstreamCredentials() {
			fmt.Fprintln(os.Stdout, "[bootstrap] No upstream credentials configured yet; open the WebUI to add Zen/Go API keys, connect OAuth, or enable anonymous access.")
		}
	}

	var servers []*http.Server
	if mode.singlePort {
		handler := manager.Handler()
		component := "api"
		if cfg.WebUI.Enabled {
			admin := adminui.New(manager, monitor, hub, logger)
			handler = combinedHandler(handler, admin.Handler())
			component = "server"
		}
		server := &http.Server{
			Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second,
		}
		servers = append(servers, server)
		go serveHTTP(cancel, logger, server, component)
	} else {
		apiServer := &http.Server{
			Addr: cfg.Listen, Handler: manager.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second,
		}
		servers = append(servers, apiServer)
		go serveHTTP(cancel, logger, apiServer, "api")

		if cfg.WebUI.Enabled {
			admin := adminui.New(manager, monitor, hub, logger)
			webServer := &http.Server{
				Addr: cfg.WebUI.Listen, Handler: admin.Handler(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second,
			}
			servers = append(servers, webServer)
			go serveHTTP(cancel, logger, webServer, "webui")
		}
	}

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	for _, server := range servers {
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "component", "server", "event", "shutdown_failed", "address", server.Addr, "error", err)
		}
	}
}

func resolveListenMode(cfgListen, cfgWebListen string, webEnabled bool, listenOverride, webListenOverride, portEnv, singlePortEnv string) (listenMode, error) {
	apiAddr := strings.TrimSpace(cfgListen)
	webAddr := strings.TrimSpace(cfgWebListen)
	listenOverride = strings.TrimSpace(listenOverride)
	webListenOverride = strings.TrimSpace(webListenOverride)
	portEnv = strings.TrimSpace(portEnv)
	singlePortEnv = strings.TrimSpace(singlePortEnv)

	var explicitSingle, hasSingleEnv bool
	if singlePortEnv != "" {
		parsed, err := strconv.ParseBool(singlePortEnv)
		if err != nil {
			return listenMode{}, fmt.Errorf("invalid SINGLE_PORT value %q", singlePortEnv)
		}
		explicitSingle = parsed
		hasSingleEnv = true
	}

	if listenOverride != "" {
		apiAddr = listenOverride
	} else if portEnv != "" {
		apiAddr = formatPortAddress(portEnv)
	}
	if webListenOverride != "" {
		webAddr = webListenOverride
	}

	single := false
	switch {
	case hasSingleEnv:
		single = explicitSingle
	case portEnv != "":
		single = webListenOverride == "" || webAddr == apiAddr
	case webEnabled && apiAddr == webAddr:
		single = true
	}

	if single {
		webAddr = apiAddr
	}
	return listenMode{apiAddr: apiAddr, webAddr: webAddr, singlePort: single}, nil
}

func formatPortAddress(port string) string {
	port = strings.TrimSpace(port)
	if strings.Contains(port, ":") {
		if strings.HasPrefix(port, ":") {
			return "0.0.0.0" + port
		}
		return port
	}
	return "0.0.0.0:" + port
}

func combinedHandler(apiHandler, webHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
			apiHandler.ServeHTTP(w, r)
			return
		}
		webHandler.ServeHTTP(w, r)
	})
}

// serveHTTP serves server until it is shut down. An unexpected stop is logged
// and cancels the root context, which begins the shutdown of every server.
func serveHTTP(cancel context.CancelFunc, logger *slog.Logger, server *http.Server, component string) {
	logger.Info("server listening", "component", component, "event", "server_started", "address", server.Addr, "version", buildinfo.Version)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("server stopped unexpectedly", "component", component, "event", "server_failed", "address", server.Addr, "error", err)
		cancel()
	}
}

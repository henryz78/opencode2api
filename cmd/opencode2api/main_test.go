package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveListenMode(t *testing.T) {
	tests := []struct {
		name              string
		cfgListen         string
		cfgWebListen      string
		webEnabled        bool
		listenOverride    string
		webListenOverride string
		portEnv           string
		singlePortEnv     string
		want              listenMode
		wantErr           bool
	}{
		{
			name:         "railway PORT enables single port",
			cfgListen:    "0.0.0.0:8080",
			cfgWebListen: "0.0.0.0:8081",
			webEnabled:   true,
			portEnv:      "3000",
			want:         listenMode{apiAddr: "0.0.0.0:3000", webAddr: "0.0.0.0:3000", singlePort: true},
		},
		{
			name:          "explicit SINGLE_PORT=true without PORT uses configured api address",
			cfgListen:     "0.0.0.0:8080",
			cfgWebListen:  "0.0.0.0:8081",
			webEnabled:    true,
			singlePortEnv: "true",
			want:          listenMode{apiAddr: "0.0.0.0:8080", webAddr: "0.0.0.0:8080", singlePort: true},
		},
		{
			name:              "PORT with distinct WEBUI_LISTEN_ADDRESS keeps dual port",
			cfgListen:         "0.0.0.0:8080",
			cfgWebListen:      "0.0.0.0:8081",
			webEnabled:        true,
			webListenOverride: "0.0.0.0:9091",
			portEnv:           "9090",
			want:              listenMode{apiAddr: "0.0.0.0:9090", webAddr: "0.0.0.0:9091", singlePort: false},
		},
		{
			name:          "PORT with SINGLE_PORT=false keeps dual port",
			cfgListen:     "0.0.0.0:8080",
			cfgWebListen:  "0.0.0.0:8081",
			webEnabled:    true,
			portEnv:       "9090",
			singlePortEnv: "false",
			want:          listenMode{apiAddr: "0.0.0.0:9090", webAddr: "0.0.0.0:8081", singlePort: false},
		},
		{
			name:         "classic dual port without PORT or SINGLE_PORT",
			cfgListen:    "127.0.0.1:8080",
			cfgWebListen: "0.0.0.0:8081",
			webEnabled:   true,
			want:         listenMode{apiAddr: "127.0.0.1:8080", webAddr: "0.0.0.0:8081", singlePort: false},
		},
		{
			name:          "invalid SINGLE_PORT rejected",
			cfgListen:     "0.0.0.0:8080",
			cfgWebListen:  "0.0.0.0:8081",
			webEnabled:    true,
			singlePortEnv: "maybe",
			wantErr:       true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveListenMode(tc.cfgListen, tc.cfgWebListen, tc.webEnabled, tc.listenOverride, tc.webListenOverride, tc.portEnv, tc.singlePortEnv)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCombinedHandlerDispatch(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("api"))
	})
	web := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("web"))
	})
	handler := combinedHandler(api, web)

	cases := map[string]string{
		"/healthz":             "api",
		"/v1":                  "api",
		"/v1/models":           "api",
		"/v1/chat/completions": "api",
		"/v1/messages":         "api",
		"/":                    "web",
		"/api/auth/session":    "web",
		"/css/base.css":        "web",
	}
	for path, want := range cases {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if got := rec.Body.String(); got != want {
			t.Fatalf("path %s: routed to %q, want %q", path, got, want)
		}
	}
}

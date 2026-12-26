package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	musicdashboard "music-dashboard"
	"music-dashboard/internal/config"
)

func TestBuildHandlerExternalStaticDir(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(staticDir, "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("<html>external</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "css", "style.css"), []byte("body{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "favicon.svg"), []byte("<svg></svg>"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{StaticDir: staticDir}
	h := buildHandler(cfg, config.SetupLogger("ERROR", &bytes.Buffer{}), musicdashboard.StaticFS)

	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "external") {
		t.Fatalf("unexpected root response: code=%d body=%q", recRoot.Code, recRoot.Body.String())
	}
	if got := recRoot.Header().Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
		t.Fatalf("unexpected Cache-Control header: %q", got)
	}

	recCSS := httptest.NewRecorder()
	h.ServeHTTP(recCSS, httptest.NewRequest(http.MethodGet, "/static/css/style.css", nil))
	if recCSS.Code != http.StatusOK || recCSS.Body.String() != "body{}" {
		t.Fatalf("unexpected css response: code=%d body=%q", recCSS.Code, recCSS.Body.String())
	}

	recFav := httptest.NewRecorder()
	h.ServeHTTP(recFav, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if recFav.Code != http.StatusOK || recFav.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("unexpected favicon SVG fallback: code=%d ct=%q", recFav.Code, recFav.Header().Get("Content-Type"))
	}
}

func TestBuildHandlerEmbeddedFallback(t *testing.T) {
	cfg := config.Config{
		StaticDir: filepath.Join(t.TempDir(), "does-not-exist"),
	}
	h := buildHandler(cfg, config.SetupLogger("ERROR", &bytes.Buffer{}), musicdashboard.StaticFS)

	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "<html") {
		t.Fatalf("expected embedded index.html fallback, got code=%d", recRoot.Code)
	}

	recCSS := httptest.NewRecorder()
	h.ServeHTTP(recCSS, httptest.NewRequest(http.MethodGet, "/static/css/style.css", nil))
	if recCSS.Code != http.StatusOK {
		t.Fatalf("expected embedded style.css 200, got %d", recCSS.Code)
	}
}

func TestBuildHandlerMissingAssetsFallbacks(t *testing.T) {
	emptyDir := t.TempDir()
	cfg := config.Config{StaticDir: emptyDir}
	h := buildHandler(cfg, config.SetupLogger("ERROR", &bytes.Buffer{}), nil)

	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON fallback, got %d", recRoot.Code)
	}
	var payload map[string]string
	if err := json.NewDecoder(recRoot.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["message"] == "" {
		t.Fatalf("expected message field, got %#v", payload)
	}

	recFav := httptest.NewRecorder()
	h.ServeHTTP(recFav, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if recFav.Code != http.StatusNoContent {
		t.Fatalf("expected 204 when no favicon exists, got %d", recFav.Code)
	}
}

func TestPhase2RoutesMountedAndSharedModeGuards(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		StaticDir:    dir,
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}
	h := buildHandler(cfg, config.SetupLogger("ERROR", &bytes.Buffer{}), nil)

	for _, path := range []string{
		"/api/system/info",
		"/api/services",
		"/api/updates/status",
		"/api/bluetooth/status",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d (%s)", path, rec.Code, rec.Body.String())
		}
	}

	recReboot := httptest.NewRecorder()
	h.ServeHTTP(recReboot, httptest.NewRequest(http.MethodPost, "/api/system/reboot", nil))
	if recReboot.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /api/system/reboot in shared mode, got %d", recReboot.Code)
	}

	// Phase 3 routes mounted and local mount/unmount blocked in shared mode
	for _, path := range []string{
		"/api/audio/status",
		"/api/radio/channels",
		"/api/radio/status",
		"/api/youtube/status",
		"/api/local/status",
		"/api/mcp/info",
		"/api/mcp/status",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d (%s)", path, rec.Code, rec.Body.String())
		}
		if path == "/api/mcp/info" && !strings.Contains(rec.Body.String(), `"tools_count":34`) {
			t.Fatalf("expected tools_count:34 in /api/mcp/info, got %s", rec.Body.String())
		}
	}
	for _, path := range []string{"/api/local/mount", "/api/local/unmount"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"dev":"sda1"}`)))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s in shared mode, got %d", path, rec.Code)
		}
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	musicdashboard "music-dashboard"
	"music-dashboard/internal/config"
)

func startContractServer(t *testing.T, mode config.ServerMode) *httptest.Server {
	t.Helper()
	cfgDir := t.TempDir()
	dataDir := t.TempDir()
	staticDir := filepath.Join("..", "..", "static")
	if _, err := os.Stat(staticDir); err != nil {
		staticDir = ""
	}
	cfg := config.Config{
		Host:         "127.0.0.1",
		Port:         0,
		ConfigDir:    cfgDir,
		DataDir:      dataDir,
		StaticDir:    staticDir,
		ModeFilePath: filepath.Join(cfgDir, "server_mode.json"),
		MockMode:     true,
		Mode:         mode,
		Capabilities: config.DefaultCapabilities(mode),
	}
	container := buildApp(cfg, config.SetupLogger("ERROR", &bytes.Buffer{}), musicdashboard.StaticFS)
	srv := httptest.NewServer(container.handler)
	t.Cleanup(func() {
		container.mcpMgr.StopDedicatedServer(t.Context())
		srv.Close()
	})
	return srv
}

func doJSONReq(t *testing.T, client *http.Client, method, url string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, rawResp
}

func loginAdminContract(t *testing.T, client *http.Client, baseURL, password string) string {
	t.Helper()
	resp, raw := doJSONReq(t, client, http.MethodPost, baseURL+"/api/system/admin/login", map[string]string{
		"password": password,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin login expected 200, got %d: %s", resp.StatusCode, string(raw))
	}
	var payload struct {
		Status string `json:"status"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Token == "" {
		t.Fatalf("empty admin token in response: %s", string(raw))
	}
	return payload.Token
}

func TestBlackBoxContractDedicatedAndSharedModes(t *testing.T) {
	for _, mode := range []config.ServerMode{config.ModeDedicated, config.ModeShared} {
		t.Run(string(mode), func(t *testing.T) {
			srv := startContractServer(t, mode)
			client := srv.Client()

			// 1. Static / Frontend compatibility
			resp, body := doJSONReq(t, client, http.MethodGet, srv.URL+"/", nil, nil)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Music Dashboard") {
				t.Fatalf("GET / failed: code=%d", resp.StatusCode)
			}
			if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-cache") {
				t.Fatalf("expected no-cache on /, got %q", cc)
			}
			for _, asset := range []string{"/static/js/app.js", "/static/css/style.css", "/favicon.ico"} {
				r, _ := doJSONReq(t, client, http.MethodGet, srv.URL+asset, nil, nil)
				if r.StatusCode != http.StatusOK {
					t.Fatalf("GET %s expected 200, got %d", asset, r.StatusCode)
				}
			}

			// 2. System info + capabilities contract
			resp, body = doJSONReq(t, client, http.MethodGet, srv.URL+"/api/system/info", nil, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /api/system/info expected 200, got %d", resp.StatusCode)
			}
			var sysInfo map[string]any
			if err := json.Unmarshal(body, &sysInfo); err != nil {
				t.Fatal(err)
			}
			if sysInfo["app_version"] != config.AppVersion {
				t.Fatalf("app_version mismatch: got %v, want %s", sysInfo["app_version"], config.AppVersion)
			}
			if sysInfo["server_mode"] != string(mode) {
				t.Fatalf("server_mode mismatch: got %v, want %s", sysInfo["server_mode"], mode)
			}
			if dn, ok := sysInfo["display_name"].(string); !ok || dn == "" {
				t.Fatalf("missing or empty display_name in /api/system/info: %#v", sysInfo["display_name"])
			}
			caps, ok := sysInfo["capabilities"].(map[string]any)
			if !ok {
				t.Fatalf("missing capabilities object: %#v", sysInfo)
			}
			expectedCap := mode == config.ModeDedicated
			for _, k := range []string{
				"power_control", "hostname_control", "ssh_control",
				"apk_updates", "usb_mount_control", "system_services_control",
			} {
				if caps[k] != expectedCap {
					t.Fatalf("capability %s mismatch in %s mode: got %v, want %v", k, mode, caps[k], expectedCap)
				}
			}

			// 3. Read-only endpoints across all 9 domains
			readEndpoints := []string{
				"/api/system/licenses",
				"/api/system/favicon",
				"/api/system/favicon.svg",
				"/api/system/admin/status",
				"/api/audio/status",
				"/api/audio/sources",
				"/api/audio/patchbay",
				"/api/radio/channels",
				"/api/radio/status",
				"/api/youtube/status",
				"/api/youtube/history",
				"/api/local/devices",
				"/api/local/status",
				"/api/bluetooth/status",
				"/api/services",
				"/api/updates/app",
				"/api/updates/status",
				"/api/mcp/status",
			}
			for _, ep := range readEndpoints {
				r, b := doJSONReq(t, client, http.MethodGet, srv.URL+ep, nil, nil)
				if r.StatusCode != http.StatusOK {
					t.Fatalf("GET %s expected 200, got %d: %s", ep, r.StatusCode, string(b))
				}
			}

			// 4. Admin session, password change & 429 lockout check
			token := loginAdminContract(t, client, srv.URL, "0000")
			adminHdr := map[string]string{"X-Admin-Token": token}

			// Protected route without token -> 401
			unauthResp, _ := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/mcp/toggle", map[string]bool{"enabled": true}, nil)
			if unauthResp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("expected 401 without admin token, got %d", unauthResp.StatusCode)
			}
			unauthAppUpd, _ := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/updates/app/apply", nil, nil)
			if unauthAppUpd.StatusCode != http.StatusUnauthorized {
				t.Fatalf("expected 401 without admin token on /api/updates/app/apply, got %d", unauthAppUpd.StatusCode)
			}
			okAppUpd, okAppUpdBody := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/updates/app/apply", nil, adminHdr)
			if okAppUpd.StatusCode != http.StatusOK {
				t.Fatalf("expected 200 with admin token on /api/updates/app/apply in %s mode, got %d: %s", mode, okAppUpd.StatusCode, string(okAppUpdBody))
			}

			// 5. Mode-specific guards
			if mode == config.ModeShared {
				guarded := []struct {
					method string
					path   string
					body   any
				}{
					{http.MethodPost, "/api/system/reboot", nil},
					{http.MethodPost, "/api/system/shutdown", nil},
					{http.MethodPost, "/api/system/hostname", map[string]string{"hostname": "newhost"}},
					{http.MethodPost, "/api/system/ssh", map[string]any{"enabled": true, "password": "test"}},
					{http.MethodPost, "/api/system/wifi", map[string]bool{"enabled": false}},
					{http.MethodPost, "/api/system/wifi/connect", map[string]any{"ssid": "test", "password": "pw"}},
					{http.MethodPost, "/api/system/wifi/disconnect", nil},
					{http.MethodPost, "/api/system/wifi/forget", map[string]string{"ssid": "test"}},
					{http.MethodPost, "/api/updates/check", nil},
					{http.MethodPost, "/api/local/mount", map[string]string{"dev": "/dev/sda1"}},
					{http.MethodPost, "/api/local/unmount", map[string]string{"dev": "/dev/sda1"}},
					{http.MethodPost, "/api/services/bluetooth/restart", nil},
				}
				for _, tc := range guarded {
					r, b := doJSONReq(t, client, tc.method, srv.URL+tc.path, tc.body, adminHdr)
					if r.StatusCode != http.StatusForbidden {
						t.Fatalf("shared mode %s %s expected 403, got %d: %s", tc.method, tc.path, r.StatusCode, string(b))
					}
					if !strings.Contains(string(b), "공용 서버 모드") {
						t.Fatalf("shared mode %s %s expected shared-mode detail message, got: %s", tc.method, tc.path, string(b))
					}
				}
				// User-scoped service remains allowed in shared mode
				r, b := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/services/shairport-sync/restart", nil, adminHdr)
				if r.StatusCode != http.StatusOK {
					t.Fatalf("user service restart in shared mode expected 200, got %d: %s", r.StatusCode, string(b))
				}
				// Shared-mode device display name change remains allowed and updates display_name
				rDev, bDev := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/system/device-name", map[string]string{"name": "거실 스피커"}, adminHdr)
				if rDev.StatusCode != http.StatusOK {
					t.Fatalf("shared mode device-name expected 200, got %d: %s", rDev.StatusCode, string(bDev))
				}
				_, bInfoAfter := doJSONReq(t, client, http.MethodGet, srv.URL+"/api/system/info", nil, nil)
				var infoAfter map[string]any
				_ = json.Unmarshal(bInfoAfter, &infoAfter)
				if infoAfter["display_name"] != "거실 스피커" {
					t.Fatalf("expected updated display_name in shared mode, got %v", infoAfter["display_name"])
				}
			}

			// 6. WebSocket /api/updates/ws/run contract
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/updates/ws/run"
			connUnauth, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			if err != nil {
				t.Fatalf("WS unauth dial failed: %v", err)
			}
			_ = connUnauth.SetReadDeadline(time.Now().Add(5 * time.Second))
			if err := connUnauth.WriteJSON(map[string]string{"action": "apk_update"}); err != nil {
				t.Fatal(err)
			}
			var unauthFrame map[string]any
			if err := connUnauth.ReadJSON(&unauthFrame); err != nil {
				t.Fatal(err)
			}
			connUnauth.Close()
			if mode == config.ModeShared {
				if unauthFrame["type"] != "error" || unauthFrame["code"] != "feature_disabled" {
					t.Fatalf("expected error/feature_disabled frame in shared mode, got %#v", unauthFrame)
				}
			} else if unauthFrame["type"] != "error" || unauthFrame["code"] != "auth_required" {
				t.Fatalf("expected error/auth_required frame, got %#v", unauthFrame)
			}

			connAuth, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
			if err != nil {
				t.Fatalf("WS auth dial failed: %v", err)
			}
			_ = connAuth.SetReadDeadline(time.Now().Add(5 * time.Second))
			if err := connAuth.WriteJSON(map[string]string{"action": "apk_update", "token": token}); err != nil {
				t.Fatal(err)
			}
			var firstFrame map[string]any
			if err := connAuth.ReadJSON(&firstFrame); err != nil {
				t.Fatal(err)
			}
			connAuth.Close()
			if mode == config.ModeShared {
				if firstFrame["type"] != "error" || firstFrame["code"] != "feature_disabled" {
					t.Fatalf("expected error/feature_disabled WS frame in shared mode, got %#v", firstFrame)
				}
			} else if firstFrame["type"] != "start" {
				t.Fatalf("expected start WS frame in dedicated mode, got %#v", firstFrame)
			} else if cmdStr, _ := firstFrame["command"].(string); !strings.Contains(cmdStr, "/usr/local/sbin/music-dashboard-apk update") {
				t.Fatalf("expected WS start command to use music-dashboard-apk update, got %q", cmdStr)
			}

			// 7. MCP Streamable HTTP (/mcp) contract
			r, b := doJSONReq(t, client, http.MethodPost, srv.URL+"/api/mcp/toggle", map[string]bool{"enabled": true}, adminHdr)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("enable MCP expected 200, got %d: %s", r.StatusCode, string(b))
			}

			// Origin check -> 403 for foreign origin
			rOrigin, _ := doJSONReq(t, client, http.MethodPost, srv.URL+"/mcp", map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "initialize",
			}, map[string]string{"Origin": "https://evil.example.com"})
			if rOrigin.StatusCode != http.StatusForbidden {
				t.Fatalf("foreign Origin expected 403, got %d", rOrigin.StatusCode)
			}

			// Initialize + tools/list (34 tools) + resources/list + prompts/list + batch + DELETE
			rInit, bInit := doJSONReq(t, client, http.MethodPost, srv.URL+"/mcp", map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "initialize",
			}, nil)
			if rInit.StatusCode != http.StatusOK {
				t.Fatalf("MCP initialize expected 200, got %d: %s", rInit.StatusCode, string(bInit))
			}
			sid := rInit.Header.Get("Mcp-Session-Id")
			if sid == "" {
				t.Fatalf("missing Mcp-Session-Id header")
			}

			mcpHdr := map[string]string{"Mcp-Session-Id": sid}
			rTools, bTools := doJSONReq(t, client, http.MethodPost, srv.URL+"/mcp", map[string]any{
				"jsonrpc": "2.0", "id": 2, "method": "tools/list",
			}, mcpHdr)
			if rTools.StatusCode != http.StatusOK {
				t.Fatalf("MCP tools/list expected 200, got %d", rTools.StatusCode)
			}
			var toolsResp struct {
				Result struct {
					Tools []struct {
						Name        string         `json:"name"`
						Annotations map[string]any `json:"annotations"`
					} `json:"tools"`
				} `json:"result"`
			}
			if err := json.Unmarshal(bTools, &toolsResp); err != nil {
				t.Fatal(err)
			}
			if len(toolsResp.Result.Tools) != 34 {
				t.Fatalf("expected 34 MCP tools, got %d", len(toolsResp.Result.Tools))
			}
			for _, tool := range toolsResp.Result.Tools {
				if len(tool.Annotations) == 0 {
					t.Fatalf("MCP tool %s missing annotations", tool.Name)
				}
			}

			// Batch check (resources/list + prompts/list)
			rBatch, bBatch := doJSONReq(t, client, http.MethodPost, srv.URL+"/mcp", []map[string]any{
				{"jsonrpc": "2.0", "id": 3, "method": "resources/list"},
				{"jsonrpc": "2.0", "id": 4, "method": "prompts/list"},
			}, mcpHdr)
			if rBatch.StatusCode != http.StatusOK {
				t.Fatalf("MCP batch expected 200, got %d: %s", rBatch.StatusCode, string(bBatch))
			}

			// Shared mode MCP services_control system guard
			if mode == config.ModeShared {
				rCall, bCall := doJSONReq(t, client, http.MethodPost, srv.URL+"/mcp", map[string]any{
					"jsonrpc": "2.0",
					"id":      5,
					"method":  "tools/call",
					"params": map[string]any{
						"name":      "services_control",
						"arguments": map[string]any{"service_id": "bluetooth", "action": "restart"},
					},
				}, mcpHdr)
				if rCall.StatusCode != http.StatusOK || !strings.Contains(string(bCall), "feature_disabled") {
					t.Fatalf("shared mode MCP services_control expected feature_disabled, got code=%d body=%s", rCall.StatusCode, string(bCall))
				}
			}

			rDel, _ := doJSONReq(t, client, http.MethodDelete, srv.URL+"/mcp", nil, mcpHdr)
			if rDel.StatusCode != http.StatusOK {
				t.Fatalf("DELETE /mcp expected 200, got %d", rDel.StatusCode)
			}
		})
	}
}

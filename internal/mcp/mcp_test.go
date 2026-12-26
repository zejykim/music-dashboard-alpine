package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"music-dashboard/internal/audio"
	"music-dashboard/internal/bluetooth"
	"music-dashboard/internal/config"
	"music-dashboard/internal/local"
	"music-dashboard/internal/platform"
	"music-dashboard/internal/radio"
	"music-dashboard/internal/services"
	"music-dashboard/internal/system"
	"music-dashboard/internal/youtube"
)

func newTestMCPServer(t *testing.T, mode config.ServerMode) (*Manager, *http.ServeMux, *platform.AuthManager) {
	t.Helper()
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		DataDir:      dir,
		MockMode:     true,
		Mode:         mode,
		Capabilities: config.DefaultCapabilities(mode),
	}
	runner := platform.NewExecRunner()
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})

	audioEng := audio.NewEngine(cfg, runner, logger)
	radioMgr := radio.NewManager(cfg, runner, logger)
	ytMgr := youtube.NewManager(cfg, runner, logger)
	localMgr := local.NewManager(cfg, runner, logger)
	audioEng.SetPlayers(ytMgr, radioMgr, localMgr)
	radioMgr.SetAudioCoordinator(audioEng)
	ytMgr.SetAudioCoordinator(audioEng)
	localMgr.SetAudioCoordinator(audioEng)

	btMgr := bluetooth.NewManager(cfg, runner, logger)
	svcMgr := services.NewManager(cfg, auth, runner, audioEng)
	sysMgr := system.NewManager(cfg, auth, runner, nil, "# licenses", logger)

	mgr := NewManager(cfg, auth, Deps{
		Audio:     audioEng,
		YouTube:   ytMgr,
		Radio:     radioMgr,
		Local:     localMgr,
		Bluetooth: btMgr,
		Services:  svcMgr,
		System:    sysMgr,
	}, logger)
	sysMgr.SetMCPProvider(mgr)

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)
	return mgr, mux, auth
}

func doJSONRPC(t *testing.T, h http.Handler, payload any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMCPAuthOriginAndTokenRotation(t *testing.T) {
	mgr, mux, auth := newTestMCPServer(t, config.ModeDedicated)
	if mgr.IsEnabled() || mgr.Port() != DefaultMCPPort || mgr.IsAuthEnabled() {
		t.Fatalf("unexpected defaults: enabled=%v port=%d auth=%v", mgr.IsEnabled(), mgr.Port(), mgr.IsAuthEnabled())
	}

	// Disabled -> 503
	initPayload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": ProtocolVersion},
	}
	if rec := doJSONRPC(t, mux, initPayload, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when disabled, got %d", rec.Code)
	}

	_ = mgr.setEnabled(true)

	// Origin check
	if rec := doJSONRPC(t, mux, initPayload, map[string]string{"Origin": "https://evil.example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin, got %d", rec.Code)
	}
	if rec := doJSONRPC(t, mux, initPayload, map[string]string{"Origin": "http://localhost:8000"}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for localhost Origin, got %d", rec.Code)
	}

	// Management endpoints require X-Admin-Token
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/mcp/auth", strings.NewReader(`{"enabled":true}`)))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin token, got %d", recUnauth.Code)
	}

	tok, _ := auth.CreateSession()
	reqAuthOn := httptest.NewRequest(http.MethodPost, "/api/mcp/auth", strings.NewReader(`{"enabled":true}`))
	reqAuthOn.Header.Set("X-Admin-Token", tok)
	recAuthOn := httptest.NewRecorder()
	mux.ServeHTTP(recAuthOn, reqAuthOn)
	if recAuthOn.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling MCP auth, got %d", recAuthOn.Code)
	}
	var authResp map[string]any
	_ = json.NewDecoder(recAuthOn.Body).Decode(&authResp)
	bearer := authResp["auth_token"].(string)
	if bearer == "" {
		t.Fatal("expected generated bearer token")
	}

	// Missing/invalid bearer -> 401; valid -> 200
	if rec := doJSONRPC(t, mux, initPayload, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer, got %d", rec.Code)
	}
	if rec := doJSONRPC(t, mux, initPayload, map[string]string{"Authorization": "Bearer " + bearer}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid bearer, got %d", rec.Code)
	}

	// Regenerate invalidates old token
	reqRegen := httptest.NewRequest(http.MethodPost, "/api/mcp/token/regenerate", nil)
	reqRegen.Header.Set("X-Admin-Token", tok)
	recRegen := httptest.NewRecorder()
	mux.ServeHTTP(recRegen, reqRegen)
	var regenResp map[string]any
	_ = json.NewDecoder(recRegen.Body).Decode(&regenResp)
	newBearer := regenResp["auth_token"].(string)
	if rec := doJSONRPC(t, mux, initPayload, map[string]string{"Authorization": "Bearer " + bearer}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected old bearer 401, got %d", rec.Code)
	}
	if rec := doJSONRPC(t, mux, initPayload, map[string]string{"Authorization": "Bearer " + newBearer}); rec.Code != http.StatusOK {
		t.Fatalf("expected new bearer 200, got %d", rec.Code)
	}
}

func TestMCPToolsResourcesPromptsAndSharedModeGuard(t *testing.T) {
	mgr, mux, _ := newTestMCPServer(t, config.ModeShared)
	_ = mgr.setEnabled(true)

	// tools/list -> 34 tools with annotations
	recList := doJSONRPC(t, mux, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 tools/list, got %d", recList.Code)
	}
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	_ = json.NewDecoder(recList.Body).Decode(&listResp)
	if len(listResp.Result.Tools) != 34 {
		t.Fatalf("expected 34 MCP tools, got %d", len(listResp.Result.Tools))
	}
	for _, tl := range listResp.Result.Tools {
		if tl["annotations"] == nil {
			t.Fatalf("tool %v missing annotations", tl["name"])
		}
	}

	// Batch request + notification 202
	recNotif := doJSONRPC(t, mux, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, nil)
	if recNotif.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", recNotif.Code)
	}
	recBatch := doJSONRPC(t, mux, []any{
		map[string]any{"jsonrpc": "2.0", "id": 10, "method": "ping"},
		map[string]any{"jsonrpc": "2.0", "id": 11, "method": "resources/list"},
		map[string]any{"jsonrpc": "2.0", "id": 12, "method": "prompts/list"},
	}, nil)
	if recBatch.Code != http.StatusOK || !strings.Contains(recBatch.Body.String(), "musicbox://status/overview") {
		t.Fatalf("unexpected batch response: %d %s", recBatch.Code, recBatch.Body.String())
	}

	// Missing required parameter -> isError=true, missing_parameter
	recMissing := doJSONRPC(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      20,
		"method":  "tools/call",
		"params":  map[string]any{"name": "radio_play", "arguments": map[string]any{}},
	}, nil)
	if !strings.Contains(recMissing.Body.String(), `"isError":true`) || !strings.Contains(recMissing.Body.String(), "missing_parameter") {
		t.Fatalf("expected missing_parameter isError, got %s", recMissing.Body.String())
	}

	// Shared mode blocks system service control via MCP with feature_disabled
	recSysSvc := doJSONRPC(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      21,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "services_control",
			"arguments": map[string]any{"service_id": "bluetooth", "action": "restart"},
		},
	}, nil)
	if !strings.Contains(recSysSvc.Body.String(), `"isError":true`) || !strings.Contains(recSysSvc.Body.String(), "feature_disabled") {
		t.Fatalf("expected feature_disabled for system service in shared mode, got %s", recSysSvc.Body.String())
	}

	// Shared mode allows user service control via MCP
	recUserSvc := doJSONRPC(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      22,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "services_control",
			"arguments": map[string]any{"service_id": "shairport-sync", "action": "restart"},
		},
	}, nil)
	if !strings.Contains(recUserSvc.Body.String(), `"isError":false`) {
		t.Fatalf("expected user service allowed in shared mode, got %s", recUserSvc.Body.String())
	}

	// Read resource & get prompt
	recRes := doJSONRPC(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      23,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "musicbox://status/overview"},
	}, nil)
	if recRes.Code != http.StatusOK || !strings.Contains(recRes.Body.String(), "server_mode") {
		t.Fatalf("unexpected resources/read response: %s", recRes.Body.String())
	}

	recPrompt := doJSONRPC(t, mux, map[string]any{
		"jsonrpc": "2.0",
		"id":      24,
		"method":  "prompts/get",
		"params":  map[string]any{"name": "dj_assistant", "arguments": map[string]any{"mood": "재즈"}},
	}, nil)
	if recPrompt.Code != http.StatusOK || !strings.Contains(recPrompt.Body.String(), "재즈") {
		t.Fatalf("unexpected prompts/get response: %s", recPrompt.Body.String())
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestDedicatedMCPServerLifecycleAndSSE(t *testing.T) {
	mgr, mux, auth := newTestMCPServer(t, config.ModeDedicated)
	mgr.pingInterval = 50 * time.Millisecond
	port := freeTCPPort(t)
	_ = mgr.setPort(port)

	tok, _ := auth.CreateSession()
	reqToggle := httptest.NewRequest(http.MethodPost, "/api/mcp/toggle", strings.NewReader(`{"enabled":true}`))
	reqToggle.Header.Set("X-Admin-Token", tok)
	recToggle := httptest.NewRecorder()
	mux.ServeHTTP(recToggle, reqToggle)
	if recToggle.Code != http.StatusOK {
		t.Fatalf("expected 200 toggle on, got %d (%s)", recToggle.Code, recToggle.Body.String())
	}
	defer mgr.StopDedicatedServer(context.Background())

	// Query dedicated port directly via HTTP POST
	postURL := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	resp, err := http.Post(postURL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatalf("dedicated port POST failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Mcp-Session-Id") == "" {
		t.Fatalf("unexpected dedicated POST response: status=%d sid=%q", resp.StatusCode, resp.Header.Get("Mcp-Session-Id"))
	}

	// Query SSE on GET /mcp and receive ping
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, postURL, nil)
	sseReq.Header.Set("Accept", "text/event-stream")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("dedicated SSE GET failed: %v", err)
	}
	defer sseResp.Body.Close()
	sid := sseResp.Header.Get("Mcp-Session-Id")
	if sseResp.StatusCode != http.StatusOK || sid == "" {
		t.Fatalf("unexpected SSE status=%d sid=%q", sseResp.StatusCode, sid)
	}
	line, err := bufio.NewReader(sseResp.Body).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": ping") {
		t.Fatalf("expected SSE ping, got line=%q err=%v", line, err)
	}

	// DELETE /mcp terminates session
	delReq, _ := http.NewRequest(http.MethodDelete, postURL, nil)
	delReq.Header.Set("Mcp-Session-Id", sid)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /mcp failed: resp=%v err=%v", delResp, err)
	}
	_ = delResp.Body.Close()

	mgr.StopDedicatedServer(context.Background())
	if mgr.getRunningPort() != nil {
		t.Fatal("expected running_port nil after StopDedicatedServer")
	}
}

package services

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeLineInHook struct {
	mu      sync.Mutex
	actions []string
}

func (h *fakeLineInHook) NotifyLineInManualControl(action string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.actions = append(h.actions, action)
}

type fakeServicesRunner struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *fakeServicesRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	f.mu.Unlock()

	joined := strings.Join(args, " ")
	if joined == "rc-update --user show" {
		return platform.CmdResult{
			Code:   0,
			Stdout: "           pipewire | default\n        wireplumber | default\n     shairport-sync | default\n",
		}
	}
	if joined == "rc-update show" {
		return platform.CmdResult{
			Code:   0,
			Stdout: "          bluetooth | default\n",
		}
	}
	if strings.Contains(joined, "bluealsa") || strings.Contains(joined, "bt-agent") || strings.Contains(joined, "upmpdcli") || strings.Contains(joined, "mpd") {
		return platform.CmdResult{
			Code:   1,
			Stderr: "rc-service: service does not exist\n",
		}
	}
	if strings.HasPrefix(joined, "rc-service ") && strings.HasSuffix(joined, " status") {
		return platform.CmdResult{
			Code:   0,
			Stdout: " * status: started\n",
		}
	}
	return platform.CmdResult{Code: 0, Stdout: "ok"}
}

func (f *fakeServicesRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeServicesRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func TestListServicesOpenRCParallelAndOptionalHiding(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	runner := &fakeServicesRunner{}
	mgr := NewManager(cfg, nil, runner, nil)

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/services", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var list []ServiceInfo
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	// 13 total - 5 optional not-found (bluealsa-pipewire, bluealsa, bt-agent, upmpdcli, mpd) = 8
	if len(list) != 8 {
		t.Fatalf("expected 8 services, got %d: %+v", len(list), list)
	}
	byID := map[string]ServiceInfo{}
	for _, s := range list {
		byID[s.ID] = s
		if s.ID == "bluealsa" || s.ID == "bluealsa-pipewire" || s.ID == "bt-agent" || s.ID == "upmpdcli" || s.ID == "mpd" {
			t.Fatalf("expected optional not-found service %s to be hidden", s.ID)
		}
	}
	if byID["shairport-sync"].EnabledState != "enabled" || byID["shairport-sync"].ActiveState != "active" {
		t.Fatalf("unexpected shairport-sync state: %+v", byID["shairport-sync"])
	}
	if byID["pipewire-pulse"].EnabledState != "disabled" {
		t.Fatalf("expected pipewire-pulse disabled in rc-update mock, got %+v", byID["pipewire-pulse"])
	}
}

func TestControlServicesAuthAndSharedModeGuards(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	hook := &fakeLineInHook{}
	mgrDed := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}, auth, platform.NewExecRunner(), hook)
	muxDed := http.NewServeMux()
	mgrDed.RegisterRoutes(muxDed)

	recBadAct := httptest.NewRecorder()
	muxDed.ServeHTTP(recBadAct, httptest.NewRequest(http.MethodPost, "/api/services/bluetooth/explode", nil))
	if recBadAct.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", recBadAct.Code)
	}

	recUnknown := httptest.NewRecorder()
	muxDed.ServeHTTP(recUnknown, httptest.NewRequest(http.MethodPost, "/api/services/nope/restart", nil))
	if recUnknown.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", recUnknown.Code)
	}

	recUnauth := httptest.NewRecorder()
	muxDed.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/services/bluetooth/restart", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	reqSys := httptest.NewRequest(http.MethodPost, "/api/services/bluetooth/restart", nil)
	reqSys.Header.Set("X-Admin-Token", tok)
	recSys := httptest.NewRecorder()
	muxDed.ServeHTTP(recSys, reqSys)
	if recSys.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recSys.Code)
	}

	mgrShared := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, auth, platform.NewExecRunner(), hook)
	muxShared := http.NewServeMux()
	mgrShared.RegisterRoutes(muxShared)

	reqSharedSys := httptest.NewRequest(http.MethodPost, "/api/services/bluetooth/restart", nil)
	reqSharedSys.Header.Set("X-Admin-Token", tok)
	recSharedSys := httptest.NewRecorder()
	muxShared.ServeHTTP(recSharedSys, reqSharedSys)
	if recSharedSys.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for system service in shared mode, got %d", recSharedSys.Code)
	}

	reqSharedUser := httptest.NewRequest(http.MethodPost, "/api/services/pipewire_patchbay/stop", nil)
	reqSharedUser.Header.Set("X-Admin-Token", tok)
	recSharedUser := httptest.NewRecorder()
	muxShared.ServeHTTP(recSharedUser, reqSharedUser)
	if recSharedUser.Code != http.StatusOK {
		t.Fatalf("expected 200 for user service in shared mode, got %d", recSharedUser.Code)
	}

	hook.mu.Lock()
	actions := append([]string(nil), hook.actions...)
	hook.mu.Unlock()
	if len(actions) != 1 || actions[0] != "stop" {
		t.Fatalf("expected LineInHook stop call, got %#v", actions)
	}
}

type dynamicServicesRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(args []string) platform.CmdResult
}

func (d *dynamicServicesRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	d.mu.Lock()
	d.calls = append(d.calls, strings.Join(args, " "))
	d.mu.Unlock()
	if d.handler != nil {
		return d.handler(args)
	}
	return platform.CmdResult{Code: 0}
}

func (d *dynamicServicesRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (d *dynamicServicesRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func (d *dynamicServicesRunner) hasCall(cmd string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if c == cmd {
			return true
		}
	}
	return false
}

func TestUpmpdcliAndMPDScopeResolutionAndSharedGuards(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	runner := &dynamicServicesRunner{
		handler: func(args []string) platform.CmdResult {
			joined := strings.Join(args, " ")
			switch joined {
			case "rc-update --user show", "rc-update show":
				return platform.CmdResult{Code: 0, Stdout: ""}
			case "rc-service --user upmpdcli status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			case "rc-service --user mpd status":
				return platform.CmdResult{Code: 1, Stdout: "rc-service: service `mpd' does not exist\n"}
			case "rc-service mpd status":
				return platform.CmdResult{Code: 3, Stdout: " * status: stopped\n"}
			case "rc-service upmpdcli status":
				return platform.CmdResult{Code: 1, Stdout: "rc-service: service `upmpdcli' does not exist\n"}
			}
			if strings.HasPrefix(joined, "rc-service ") && strings.HasSuffix(joined, " status") {
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			}
			return platform.CmdResult{Code: 0, Stdout: "ok"}
		},
	}

	mgrShared := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, auth, runner, nil)
	muxShared := http.NewServeMux()
	mgrShared.RegisterRoutes(muxShared)

	recList := httptest.NewRecorder()
	muxShared.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/services", nil))
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recList.Code)
	}
	var list []ServiceInfo
	if err := json.NewDecoder(recList.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	scopes := map[string]string{}
	states := map[string]string{}
	for _, s := range list {
		scopes[s.ID] = s.Scope
		states[s.ID] = s.ActiveState
	}
	if scopes["upmpdcli"] != "user" {
		t.Fatalf("expected upmpdcli scope user, got %q", scopes["upmpdcli"])
	}
	if scopes["mpd"] != "system" || states["mpd"] != "inactive" {
		t.Fatalf("expected mpd scope system/inactive, got %q/%q", scopes["mpd"], states["mpd"])
	}

	reqUp := httptest.NewRequest(http.MethodPost, "/api/services/upmpdcli/restart", nil)
	reqUp.Header.Set("X-Admin-Token", tok)
	recUp := httptest.NewRecorder()
	muxShared.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusOK {
		t.Fatalf("expected 200 for user upmpdcli in shared mode, got %d (%s)", recUp.Code, recUp.Body.String())
	}
	if !runner.hasCall("rc-service --user upmpdcli restart") {
		t.Fatalf("expected rc-service --user upmpdcli restart in %v", runner.calls)
	}

	reqMPDShared := httptest.NewRequest(http.MethodPost, "/api/services/mpd/restart", nil)
	reqMPDShared.Header.Set("X-Admin-Token", tok)
	recMPDShared := httptest.NewRecorder()
	muxShared.ServeHTTP(recMPDShared, reqMPDShared)
	if recMPDShared.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for system mpd in shared mode, got %d (%s)", recMPDShared.Code, recMPDShared.Body.String())
	}

	mgrDed := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}, auth, runner, nil)
	muxDed := http.NewServeMux()
	mgrDed.RegisterRoutes(muxDed)

	reqMPDDed := httptest.NewRequest(http.MethodPost, "/api/services/mpd/enable", nil)
	reqMPDDed.Header.Set("X-Admin-Token", tok)
	recMPDDed := httptest.NewRecorder()
	muxDed.ServeHTTP(recMPDDed, reqMPDDed)
	if recMPDDed.Code != http.StatusOK {
		t.Fatalf("expected 200 for system mpd enable in dedicated mode, got %d (%s)", recMPDDed.Code, recMPDDed.Body.String())
	}
	if !runner.hasCall("sudo rc-update add mpd default") {
		t.Fatalf("expected sudo rc-update add mpd default in %v", runner.calls)
	}
}

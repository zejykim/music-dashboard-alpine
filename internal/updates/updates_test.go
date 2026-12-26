package updates

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeUpdatesRunner struct {
	apkListOut    string
	apkSimOut     string
	holdCh        chan struct{}
	mu            sync.Mutex
	lastCheckArgs []string
}

func (f *fakeUpdatesRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "apk list -u") {
		return platform.CmdResult{Code: 0, Stdout: f.apkListOut}
	}
	if strings.Contains(joined, "apk upgrade --simulate") {
		return platform.CmdResult{Code: 0, Stdout: f.apkSimOut}
	}
	if strings.Contains(joined, apkHelperPath+" update") {
		f.mu.Lock()
		f.lastCheckArgs = append([]string(nil), args...)
		f.mu.Unlock()
		if f.holdCh != nil {
			<-f.holdCh
		}
	}
	return platform.CmdResult{Code: 0, Stdout: "done"}
}

func (f *fakeUpdatesRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeUpdatesRunner) Stream(_ context.Context, _ string, _ platform.CmdOptions, onLine func(string) error) (int, error) {
	if onLine != nil {
		_ = onLine("fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz\n")
	}
	return 0, nil
}

func TestParseAPKUpgradableAndRebootRequired(t *testing.T) {
	dir := t.TempDir()
	modulesDir := filepath.Join(dir, "modules")
	if err := os.MkdirAll(filepath.Join(modulesDir, "6.12.12-0-lts"), 0o755); err != nil {
		t.Fatal(err)
	}
	osRelFile := filepath.Join(dir, "osrelease")
	if err := os.WriteFile(osRelFile, []byte("6.12.10-0-lts\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeUpdatesRunner{
		apkListOut: strings.Join([]string{
			"curl-8.11.1-r0 aarch64 {curl} (curl) [upgradable from: curl-8.11.0-r0]",
			"libspa-0.2-bluetooth-1.2.7-r1 aarch64 {pipewire} (MIT) [upgradable from: libspa-0.2-bluetooth-1.2.7-r0]",
			"linux-lts-6.12.12-r0 aarch64 {linux-lts} (GPL-2.0-only) [upgradable from: linux-lts-6.12.10-r0]",
		}, "\n"),
		apkSimOut: strings.Join([]string{
			"(1/2) Upgrading curl (8.11.0-r0 -> 8.11.1-r0)",
			"(2/2) Upgrading libspa-0.2-bluetooth (1.2.7-r0 -> 1.2.7-r1)",
			"OK: 245 MiB in 128 packages",
		}, "\n"),
	}
	cfg := config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	mgr := NewManager(cfg, nil, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.rebootFlagPaths = nil
	mgr.rebootPkgsPaths = nil
	mgr.modulesDir = modulesDir
	mgr.osReleasePath = osRelFile

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/updates/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var resp UpdateStatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.UpgradableCount != 3 || resp.SafeUpgradeCount != 2 || resp.DistUpgradeCount != 1 || len(resp.Packages) != 3 {
		t.Fatalf("expected 3 total (2 safe, 1 dist), got %+v", resp)
	}
	if resp.Packages[1].Name != "libspa-0.2-bluetooth" || resp.Packages[1].CurrentVersion != "1.2.7-r0" || resp.Packages[1].CandidateVersion != "1.2.7-r1" {
		t.Fatalf("unexpected hyphenated package split: %+v", resp.Packages[1])
	}
	if !resp.Packages[2].KeptBack || resp.Packages[0].KeptBack {
		t.Fatalf("unexpected kept_back flags: %+v", resp.Packages)
	}
	if !resp.RebootRequired || len(resp.RebootRequiredPkgs) != 1 || !strings.Contains(resp.RebootRequiredPkgs[0], "6.12.10-0-lts") {
		t.Fatalf("expected kernel reboot_required=true, got %+v", resp)
	}
}

func TestCheckUpdatesConflictAndSharedGuard(t *testing.T) {
	dir := t.TempDir()
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
	})
	tok, _ := auth.CreateSession()

	mgrShared := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, auth, &fakeUpdatesRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	muxShared := http.NewServeMux()
	mgrShared.RegisterRoutes(muxShared)

	reqShared := httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
	reqShared.Header.Set("X-Admin-Token", tok)
	recShared := httptest.NewRecorder()
	muxShared.ServeHTTP(recShared, reqShared)
	if recShared.Code != http.StatusForbidden {
		t.Fatalf("expected 403 in shared mode, got %d", recShared.Code)
	}

	hold := make(chan struct{})
	dedRunner := &fakeUpdatesRunner{holdCh: hold}
	mgrDed := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}, auth, dedRunner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	muxDed := http.NewServeMux()
	mgrDed.RegisterRoutes(muxDed)

	done1 := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
		req.Header.Set("X-Admin-Token", tok)
		rec := httptest.NewRecorder()
		muxDed.ServeHTTP(rec, req)
		done1 <- rec.Code
	}()

	time.Sleep(30 * time.Millisecond)
	req2 := httptest.NewRequest(http.MethodPost, "/api/updates/check", nil)
	req2.Header.Set("X-Admin-Token", tok)
	rec2 := httptest.NewRecorder()
	muxDed.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict while update running, got %d", rec2.Code)
	}
	close(hold)
	if code1 := <-done1; code1 != http.StatusOK {
		t.Fatalf("expected first check to finish 200, got %d", code1)
	}
	wantCheckArgs := []string{"sudo", "/usr/local/sbin/music-dashboard-apk", "update"}
	dedRunner.mu.Lock()
	gotCheckArgs := append([]string(nil), dedRunner.lastCheckArgs...)
	dedRunner.mu.Unlock()
	if !reflect.DeepEqual(gotCheckArgs, wantCheckArgs) {
		t.Fatalf("expected check args %v, got %v", wantCheckArgs, gotCheckArgs)
	}
}

func TestWebSocketUpdateRunnerAuthSharedAndStream(t *testing.T) {
	dir := t.TempDir()
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
	})
	tok, _ := auth.CreateSession()

	mgrDed := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}, auth, &fakeUpdatesRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgrDed.mockStepDelay = 0
	muxDed := http.NewServeMux()
	mgrDed.RegisterRoutes(muxDed)
	srvDed := httptest.NewServer(muxDed)
	defer srvDed.Close()

	wsURL := "ws" + strings.TrimPrefix(srvDed.URL, "http") + "/api/updates/ws/run"

	c1, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = c1.WriteJSON(map[string]string{"action": "apk_update", "token": "bad"})
	var msg1 map[string]any
	if err := c1.ReadJSON(&msg1); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()
	if msg1["type"] != "error" || msg1["code"] != "auth_required" {
		t.Fatalf("expected auth_required, got %+v", msg1)
	}

	c2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.WriteJSON(map[string]string{"action": "apk_update", "token": tok})
	var types []string
	for {
		var m map[string]any
		if err := c2.ReadJSON(&m); err != nil {
			break
		}
		if tp, ok := m["type"].(string); ok {
			types = append(types, tp)
		}
		if m["type"] == "done" {
			break
		}
	}
	_ = c2.Close()
	if len(types) < 3 || types[0] != "start" || types[len(types)-1] != "done" {
		t.Fatalf("unexpected WS frame sequence: %#v", types)
	}

	for _, tc := range []struct {
		action   string
		wantCmd  string
		wantType string
	}{
		{"apk_update", "sudo /usr/local/sbin/music-dashboard-apk update && apk list -u 2>/dev/null", "start"},
		{"apk_upgrade", "sudo /usr/local/sbin/music-dashboard-apk upgrade && sudo /usr/local/sbin/music-dashboard-apk clean", "start"},
		{"apk_dist_upgrade", "sudo /usr/local/sbin/music-dashboard-apk dist-upgrade && sudo /usr/local/sbin/music-dashboard-apk clean", "start"},
		{"apt_update", "", "error"},
	} {
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.WriteJSON(map[string]string{"action": tc.action, "token": tok})
		var frame map[string]any
		if err := conn.ReadJSON(&frame); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		if frame["type"] != tc.wantType {
			t.Fatalf("action %s expected frame type %s, got %+v", tc.action, tc.wantType, frame)
		}
		if tc.wantCmd != "" {
			if cmdStr, _ := frame["command"].(string); cmdStr != tc.wantCmd {
				t.Fatalf("action %s expected command %q, got %q", tc.action, tc.wantCmd, cmdStr)
			}
		}
	}

	mgrShared := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, auth, &fakeUpdatesRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	muxShared := http.NewServeMux()
	mgrShared.RegisterRoutes(muxShared)
	srvShared := httptest.NewServer(muxShared)
	defer srvShared.Close()

	wsSharedURL := "ws" + strings.TrimPrefix(srvShared.URL, "http") + "/api/updates/ws/run"
	c3, _, err := websocket.DefaultDialer.Dial(wsSharedURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = c3.WriteJSON(map[string]string{"action": "apk_update", "token": tok})
	var msg3 map[string]any
	if err := c3.ReadJSON(&msg3); err != nil {
		t.Fatal(err)
	}
	_ = c3.Close()
	if msg3["type"] != "error" || msg3["code"] != "feature_disabled" {
		t.Fatalf("expected feature_disabled in shared mode, got %+v", msg3)
	}
}

package system

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeMCPProvider struct {
	enabled bool
	port    int
	auth    bool
}

func (f fakeMCPProvider) IsEnabled() bool     { return f.enabled }
func (f fakeMCPProvider) Port() int           { return f.port }
func (f fakeMCPProvider) IsAuthEnabled() bool { return f.auth }

func newTestSystemMux(t *testing.T, mode config.ServerMode) (*http.ServeMux, *platform.AuthManager) {
	t.Helper()
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         mode,
		Capabilities: config.DefaultCapabilities(mode),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	mgr := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{enabled: true, port: 8105, auth: true}, "# embedded licenses", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)
	return mux, auth
}

func TestSystemInfoAndLicenses(t *testing.T) {
	mux, _ := newTestSystemMux(t, config.ModeDedicated)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/system/info", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var info SystemInfo
	if err := json.NewDecoder(rec.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.AppPort != 8000 {
		t.Fatalf("expected app_port 8000, got %d", info.AppPort)
	}
	if info.AppVersion != config.AppVersion {
		t.Fatalf("expected app_version %s, got %s", config.AppVersion, info.AppVersion)
	}
	if info.AppVersion != "2.4.1" {
		t.Fatalf("expected app_version 2.4.1, got %s", info.AppVersion)
	}
	if info.AppIcon != DefaultAppIcon {
		t.Fatalf("expected default app_icon %q, got %q", DefaultAppIcon, info.AppIcon)
	}
	if info.ServerMode != config.ModeDedicated || !info.Capabilities.PowerControl {
		t.Fatalf("unexpected server_mode/capabilities: %s %+v", info.ServerMode, info.Capabilities)
	}
	if !info.MCPEnabled || info.MCPPort != 8105 || !info.MCPAuthEnabled {
		t.Fatalf("unexpected mcp fields: %+v", info)
	}
	if info.IPAddresses == nil {
		t.Fatal("expected non-nil ip_addresses map")
	}

	recLic := httptest.NewRecorder()
	mux.ServeHTTP(recLic, httptest.NewRequest(http.MethodGet, "/api/system/licenses", nil))
	if recLic.Code != http.StatusOK {
		t.Fatalf("expected 200 licenses, got %d", recLic.Code)
	}
	var lic LicensesResponse
	if err := json.NewDecoder(recLic.Body).Decode(&lic); err != nil {
		t.Fatal(err)
	}
	if lic.FullText != "# embedded licenses" {
		t.Fatalf("expected embedded license fallback, got %q", lic.FullText)
	}
	if len(lic.Groups) != 3 {
		t.Fatalf("expected 3 license groups, got %d", len(lic.Groups))
	}
}

func TestAdminAuthLoginPasswordAndLockout(t *testing.T) {
	mux, _ := newTestSystemMux(t, config.ModeDedicated)

	// Login with default 0000
	recLogin := httptest.NewRecorder()
	mux.ServeHTTP(recLogin, httptest.NewRequest(http.MethodPost, "/api/system/admin/login", strings.NewReader(`{"password":"0000"}`)))
	if recLogin.Code != http.StatusOK {
		t.Fatalf("expected login 200, got %d (%s)", recLogin.Code, recLogin.Body.String())
	}
	var loginBody map[string]any
	_ = json.NewDecoder(recLogin.Body).Decode(&loginBody)
	tok := loginBody["token"].(string)
	if tok == "" {
		t.Fatal("expected non-empty token")
	}

	// Change password
	reqPwd := httptest.NewRequest(http.MethodPost, "/api/system/admin/password", strings.NewReader(`{"current_password":"0000","new_password":"secret99"}`))
	reqPwd.Header.Set("X-Admin-Token", tok)
	recPwd := httptest.NewRecorder()
	mux.ServeHTTP(recPwd, reqPwd)
	if recPwd.Code != http.StatusOK {
		t.Fatalf("expected password change 200, got %d (%s)", recPwd.Code, recPwd.Body.String())
	}
	var pwdBody map[string]any
	_ = json.NewDecoder(recPwd.Body).Decode(&pwdBody)
	tok2 := pwdBody["token"].(string)
	if tok2 == tok || pwdBody["is_default_password"] != false {
		t.Fatalf("expected rotated token and is_default_password=false, got %+v", pwdBody)
	}

	// 5 failures trigger 429 lockout
	for i := 0; i < 5; i++ {
		reqBad := httptest.NewRequest(http.MethodPost, "/api/system/admin/login", strings.NewReader(`{"password":"bad"}`))
		reqBad.RemoteAddr = "10.0.0.5:1234"
		recBad := httptest.NewRecorder()
		mux.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on attempt %d, got %d", i, recBad.Code)
		}
	}
	reqLocked := httptest.NewRequest(http.MethodPost, "/api/system/admin/login", strings.NewReader(`{"password":"secret99"}`))
	reqLocked.RemoteAddr = "10.0.0.5:1234"
	recLocked := httptest.NewRecorder()
	mux.ServeHTTP(recLocked, reqLocked)
	if recLocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 lockout, got %d", recLocked.Code)
	}
}

func TestHostnameAndSSHInDedicatedVsSharedMode(t *testing.T) {
	// Dedicated mode
	muxDed, authDed := newTestSystemMux(t, config.ModeDedicated)
	tok, err := authDed.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	// Invalid hostname
	reqBadHost := httptest.NewRequest(http.MethodPost, "/api/system/hostname", strings.NewReader(`{"hostname":"-invalid"}`))
	reqBadHost.Header.Set("X-Admin-Token", tok)
	recBadHost := httptest.NewRecorder()
	muxDed.ServeHTTP(recBadHost, reqBadHost)
	if recBadHost.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid hostname, got %d", recBadHost.Code)
	}

	// Valid hostname
	reqHost := httptest.NewRequest(http.MethodPost, "/api/system/hostname", strings.NewReader(`{"hostname":"musicbox-go"}`))
	reqHost.Header.Set("X-Admin-Token", tok)
	recHost := httptest.NewRecorder()
	muxDed.ServeHTTP(recHost, reqHost)
	if recHost.Code != http.StatusOK {
		t.Fatalf("expected 200 on hostname change, got %d (%s)", recHost.Code, recHost.Body.String())
	}

	// SSH uses system password
	t.Setenv("MUSIC_DASHBOARD_MOCK_PASSWORD", "syspass")
	recSSHBad := httptest.NewRecorder()
	muxDed.ServeHTTP(recSSHBad, httptest.NewRequest(http.MethodPost, "/api/system/ssh", strings.NewReader(`{"enabled":false,"password":"wrong"}`)))
	if recSSHBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong ssh password, got %d", recSSHBad.Code)
	}
	recSSHOk := httptest.NewRecorder()
	muxDed.ServeHTTP(recSSHOk, httptest.NewRequest(http.MethodPost, "/api/system/ssh", strings.NewReader(`{"enabled":false,"password":"syspass"}`)))
	if recSSHOk.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid ssh password, got %d", recSSHOk.Code)
	}

	// Shared mode blocks power, hostname, and ssh with 403
	muxShared, authShared := newTestSystemMux(t, config.ModeShared)
	tokShared, _ := authShared.CreateSession()
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/system/reboot", ""},
		{"/api/system/shutdown", ""},
		{"/api/system/hostname", `{"hostname":"newbox"}`},
		{"/api/system/ssh", `{"enabled":false,"password":"syspass"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("X-Admin-Token", tokShared)
		rec := httptest.NewRecorder()
		muxShared.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 in shared mode for %s, got %d (%s)", tc.path, rec.Code, rec.Body.String())
		}
	}
}

type fakeSysRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(cmd string) platform.CmdResult
}

func (f *fakeSysRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	cmd := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(cmd)
	}
	return platform.CmdResult{Code: 0}
}

func (f *fakeSysRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeSysRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func (f *fakeSysRunner) hasCall(cmd string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == cmd {
			return true
		}
	}
	return false
}

func TestAppIconAndFavicon(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	mgr := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// Default favicon uses flat DefaultFaviconBg (no legacy purple gradient)
	recFav := httptest.NewRecorder()
	mux.ServeHTTP(recFav, httptest.NewRequest(http.MethodGet, "/api/system/favicon.svg", nil))
	if recFav.Code != http.StatusOK || !strings.Contains(recFav.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("unexpected favicon response: code=%d ct=%q", recFav.Code, recFav.Header().Get("Content-Type"))
	}
	favBody := recFav.Body.String()
	if !strings.Contains(favBody, "<svg") || !strings.Contains(favBody, `fill="#D92638"`) {
		t.Fatalf("expected SVG body with default flat accent fill, got %q", favBody)
	}
	if strings.Contains(favBody, "#9333ea") || strings.Contains(favBody, "linearGradient") {
		t.Fatalf("expected legacy purple gradient removed from favicon, got %q", favBody)
	}

	// Dynamic bg=#E12D39 on both /api/system/favicon and /api/system/favicon.svg
	for _, path := range []string{"/api/system/favicon?bg=%23E12D39", "/api/system/favicon.svg?bg=%23E12D39"} {
		recBg := httptest.NewRecorder()
		mux.ServeHTTP(recBg, httptest.NewRequest(http.MethodGet, path, nil))
		if recBg.Code != http.StatusOK || !strings.Contains(recBg.Body.String(), `fill="#E12D39"`) {
			t.Fatalf("expected %s to use fill=\"#E12D39\", code=%d body=%q", path, recBg.Code, recBg.Body.String())
		}
	}

	// Invalid/injection bg safely falls back to DefaultFaviconBg
	recBadBg := httptest.NewRecorder()
	mux.ServeHTTP(recBadBg, httptest.NewRequest(http.MethodGet, "/api/system/favicon.svg?bg=red%22%3E%3Cscript%3E", nil))
	if recBadBg.Code != http.StatusOK || !strings.Contains(recBadBg.Body.String(), `fill="#D92638"`) || strings.Contains(recBadBg.Body.String(), "<script>") {
		t.Fatalf("expected invalid bg fallback to default color, code=%d body=%q", recBadBg.Code, recBadBg.Body.String())
	}

	// Unauthenticated POST /api/system/icon -> 401
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"headphones"}`)))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	// Invalid icon -> 400
	reqBad := httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"not-an-icon"}`))
	reqBad.Header.Set("X-Admin-Token", tok)
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid icon, got %d", recBad.Code)
	}

	// Valid icon -> 200 and persisted
	reqOk := httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"headphones"}`))
	reqOk.Header.Set("X-Admin-Token", tok)
	recOk := httptest.NewRecorder()
	mux.ServeHTTP(recOk, reqOk)
	if recOk.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid icon, got %d (%s)", recOk.Code, recOk.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, uiSettingsFilename)); err != nil {
		t.Fatalf("expected ui_settings.json to exist: %v", err)
	}

	// Reload from disk in a fresh Manager
	mgrReloaded := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	if got := mgrReloaded.CurrentAppIcon(); got != "headphones" {
		t.Fatalf("expected persisted app_icon headphones, got %q", got)
	}

	// Allowed in shared mode as well
	muxShared, authShared := newTestSystemMux(t, config.ModeShared)
	tokShared, _ := authShared.CreateSession()
	reqShared := httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"radio"}`))
	reqShared.Header.Set("X-Admin-Token", tokShared)
	recShared := httptest.NewRecorder()
	muxShared.ServeHTTP(recShared, reqShared)
	if recShared.Code != http.StatusOK {
		t.Fatalf("expected 200 for icon change in shared mode, got %d (%s)", recShared.Code, recShared.Body.String())
	}
}

func TestWifiControlMockSharedAndLinux(t *testing.T) {
	// Mock mode
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{ConfigDir: dir, DisableFailureDelay: true, Logger: logger})
	mgr := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// Unauth -> 401
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/system/wifi", strings.NewReader(`{"enabled":false}`)))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	tok, _ := auth.CreateSession()
	reqOff := httptest.NewRequest(http.MethodPost, "/api/system/wifi", strings.NewReader(`{"enabled":false}`))
	reqOff.Header.Set("X-Admin-Token", tok)
	recOff := httptest.NewRecorder()
	mux.ServeHTTP(recOff, reqOff)
	if recOff.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", recOff.Code, recOff.Body.String())
	}
	var offBody map[string]any
	_ = json.NewDecoder(recOff.Body).Decode(&offBody)
	if offBody["wifi_enabled"] != false {
		t.Fatalf("expected wifi_enabled=false, got %+v", offBody)
	}

	// Unavailable hardware -> 400
	mgr.mu.Lock()
	mgr.mockWifiAvailable = false
	mgr.mu.Unlock()
	reqNoHW := httptest.NewRequest(http.MethodPost, "/api/system/wifi", strings.NewReader(`{"enabled":true}`))
	reqNoHW.Header.Set("X-Admin-Token", tok)
	recNoHW := httptest.NewRecorder()
	mux.ServeHTTP(recNoHW, reqNoHW)
	if recNoHW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when wifi unavailable, got %d", recNoHW.Code)
	}

	// Shared mode -> 403
	muxShared, authShared := newTestSystemMux(t, config.ModeShared)
	tokShared, _ := authShared.CreateSession()
	reqShared := httptest.NewRequest(http.MethodPost, "/api/system/wifi", strings.NewReader(`{"enabled":false}`))
	reqShared.Header.Set("X-Admin-Token", tokShared)
	recShared := httptest.NewRecorder()
	muxShared.ServeHTTP(recShared, reqShared)
	if recShared.Code != http.StatusForbidden {
		t.Fatalf("expected 403 in shared mode, got %d", recShared.Code)
	}

	// Linux nmcli path
	wifiState := "enabled"
	runner := &fakeSysRunner{
		handler: func(cmd string) platform.CmdResult {
			switch cmd {
			case "nmcli radio wifi":
				return platform.CmdResult{Code: 0, Stdout: wifiState + "\n"}
			case "sudo -n nmcli radio wifi off":
				wifiState = "disabled"
				return platform.CmdResult{Code: 0}
			default:
				return platform.CmdResult{Code: 1}
			}
		},
	}
	cfgLinux := cfg
	cfgLinux.MockMode = false
	mgrLinux := NewManager(cfgLinux, auth, runner, fakeMCPProvider{}, "# lic", logger)
	mgrLinux.hasCmd = func(name string) bool { return name == "nmcli" }
	mgrLinux.hasWifiHardware = func() bool { return true }
	muxLinux := http.NewServeMux()
	mgrLinux.RegisterRoutes(muxLinux)

	reqLinuxOff := httptest.NewRequest(http.MethodPost, "/api/system/wifi", strings.NewReader(`{"enabled":false}`))
	reqLinuxOff.Header.Set("X-Admin-Token", tok)
	recLinuxOff := httptest.NewRecorder()
	muxLinux.ServeHTTP(recLinuxOff, reqLinuxOff)
	if recLinuxOff.Code != http.StatusOK {
		t.Fatalf("expected 200 on linux nmcli off, got %d (%s)", recLinuxOff.Code, recLinuxOff.Body.String())
	}
	if !runner.hasCall("sudo -n nmcli radio wifi off") {
		t.Fatal("expected sudo -n nmcli radio wifi off call")
	}
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 147, G: 51, B: 234, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeMultipartFileReq(t *testing.T, path, fieldName, fileName string, payload []byte, token string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile(fieldName, fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("X-Admin-Token", token)
	}
	return req
}

func TestCustomIconUploadAndFallback(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{ConfigDir: dir, DisableFailureDelay: true, Logger: logger})
	mgr := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	pngData := makeTestPNG(t)

	// Unauthenticated -> 401
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, makeMultipartFileReq(t, "/api/system/icon/upload", "file", "icon.png", pngData, ""))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	tok, _ := auth.CreateSession()

	// Invalid non-PNG -> 400
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, makeMultipartFileReq(t, "/api/system/icon/upload", "file", "bad.png", []byte("not-a-png"), tok))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-PNG, got %d", recBad.Code)
	}

	// Valid PNG -> 200
	recOk := httptest.NewRecorder()
	mux.ServeHTTP(recOk, makeMultipartFileReq(t, "/api/system/icon/upload", "file", "icon.png", pngData, tok))
	if recOk.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", recOk.Code, recOk.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, customIconFilename)); err != nil {
		t.Fatalf("expected custom_icon.png on disk: %v", err)
	}

	// Serve custom.png & /api/system/favicon as image/png, while /api/system/favicon.svg stays SVG
	recPNG := httptest.NewRecorder()
	mux.ServeHTTP(recPNG, httptest.NewRequest(http.MethodGet, "/api/system/icon/custom.png", nil))
	if recPNG.Code != http.StatusOK || recPNG.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected custom.png: code=%d ct=%q", recPNG.Code, recPNG.Header().Get("Content-Type"))
	}

	recFav := httptest.NewRecorder()
	mux.ServeHTTP(recFav, httptest.NewRequest(http.MethodGet, "/api/system/favicon", nil))
	if recFav.Code != http.StatusOK || recFav.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected /api/system/favicon: code=%d ct=%q", recFav.Code, recFav.Header().Get("Content-Type"))
	}

	recSVG := httptest.NewRecorder()
	mux.ServeHTTP(recSVG, httptest.NewRequest(http.MethodGet, "/api/system/favicon.svg", nil))
	if recSVG.Code != http.StatusOK || !strings.Contains(recSVG.Header().Get("Content-Type"), "image/svg+xml") {
		t.Fatalf("unexpected /api/system/favicon.svg: code=%d ct=%q", recSVG.Code, recSVG.Header().Get("Content-Type"))
	}

	// Reloaded manager keeps custom icon
	mgrReloaded := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	if mgrReloaded.CurrentAppIcon() != CustomAppIcon {
		t.Fatalf("expected persisted custom icon, got %q", mgrReloaded.CurrentAppIcon())
	}

	// Switching back to preset removes custom_icon.png
	reqPreset := httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"star"}`))
	reqPreset.Header.Set("X-Admin-Token", tok)
	recPreset := httptest.NewRecorder()
	mux.ServeHTTP(recPreset, reqPreset)
	if recPreset.Code != http.StatusOK {
		t.Fatalf("expected 200 switching back to preset, got %d", recPreset.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, customIconFilename)); !os.IsNotExist(err) {
		t.Fatalf("expected custom_icon.png to be removed, err=%v", err)
	}

	// Allowed in shared mode
	muxShared, authShared := newTestSystemMux(t, config.ModeShared)
	tokShared, _ := authShared.CreateSession()
	recShared := httptest.NewRecorder()
	muxShared.ServeHTTP(recShared, makeMultipartFileReq(t, "/api/system/icon/upload", "file", "icon.png", pngData, tokShared))
	if recShared.Code != http.StatusOK {
		t.Fatalf("expected 200 in shared mode, got %d (%s)", recShared.Code, recShared.Body.String())
	}
}

func TestWifiNetworksConnectHiddenDisconnectForget(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{ConfigDir: dir, DisableFailureDelay: true, Logger: logger})
	mgr := NewManager(cfg, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	tok, _ := auth.CreateSession()

	// List mock networks
	reqList := httptest.NewRequest(http.MethodGet, "/api/system/wifi/networks?rescan=1", nil)
	reqList.Header.Set("X-Admin-Token", tok)
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recList.Code)
	}
	var listResp WifiNetworksResponse
	_ = json.NewDecoder(recList.Body).Decode(&listResp)
	if len(listResp.Networks) != 3 || listResp.ActiveSSID != "MusicBox-5G" {
		t.Fatalf("unexpected mock wifi networks: %+v", listResp)
	}

	// Connect hidden SSID
	reqHidden := httptest.NewRequest(http.MethodPost, "/api/system/wifi/connect", strings.NewReader(`{"ssid":"HiddenLab","password":"secret","hidden":true}`))
	reqHidden.Header.Set("X-Admin-Token", tok)
	recHidden := httptest.NewRecorder()
	mux.ServeHTTP(recHidden, reqHidden)
	if recHidden.Code != http.StatusOK {
		t.Fatalf("expected 200 on hidden connect, got %d (%s)", recHidden.Code, recHidden.Body.String())
	}

	// Disconnect
	reqDisc := httptest.NewRequest(http.MethodPost, "/api/system/wifi/disconnect", nil)
	reqDisc.Header.Set("X-Admin-Token", tok)
	recDisc := httptest.NewRecorder()
	mux.ServeHTTP(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK {
		t.Fatalf("expected 200 on disconnect, got %d", recDisc.Code)
	}

	// Forget
	reqForget := httptest.NewRequest(http.MethodPost, "/api/system/wifi/forget", strings.NewReader(`{"ssid":"HiddenLab"}`))
	reqForget.Header.Set("X-Admin-Token", tok)
	recForget := httptest.NewRecorder()
	mux.ServeHTTP(recForget, reqForget)
	if recForget.Code != http.StatusOK {
		t.Fatalf("expected 200 on forget, got %d", recForget.Code)
	}

	// Linux helper + escaped colon parsing
	helperFile := filepath.Join(dir, "music-dashboard-wifi")
	if err := os.WriteFile(helperFile, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var lastStdin string
	linuxRunner := &fakeSysRunner{
		handler: func(cmd string) platform.CmdResult {
			switch {
			case cmd == "nmcli radio wifi":
				return platform.CmdResult{Code: 0, Stdout: "enabled\n"}
			case cmd == "nmcli -t -f IN-USE,SSID,SIGNAL device wifi list --rescan no":
				return platform.CmdResult{Code: 0, Stdout: "*:My\\:WiFi:77\n"}
			case cmd == "nmcli -t -f UUID,TYPE connection show":
				return platform.CmdResult{Code: 0, Stdout: "uuid-1:802-11-wireless\n"}
			case cmd == "nmcli -g 802-11-wireless.ssid connection show uuid uuid-1":
				return platform.CmdResult{Code: 0, Stdout: "My:WiFi\n"}
			case cmd == "nmcli -t -f IN-USE,SSID,SIGNAL,SECURITY device wifi list --rescan no":
				return platform.CmdResult{Code: 0, Stdout: "*:My\\:WiFi:77:WPA2\n :GuestNet:45:WPA2\n"}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}
	// Wrap runner to capture stdin on connect/forget
	stdinCapture := &stdinCapturingRunner{inner: linuxRunner, onInput: func(in string) { lastStdin = in }}
	cfgLinux := cfg
	cfgLinux.MockMode = false
	mgrLinux := NewManager(cfgLinux, auth, stdinCapture, fakeMCPProvider{}, "# lic", logger)
	mgrLinux.hasCmd = func(name string) bool { return name == "nmcli" }
	mgrLinux.hasWifiHardware = func() bool { return true }
	mgrLinux.wifiHelperPath = helperFile
	muxLinux := http.NewServeMux()
	mgrLinux.RegisterRoutes(muxLinux)

	reqLinuxList := httptest.NewRequest(http.MethodGet, "/api/system/wifi/networks?rescan=1", nil)
	reqLinuxList.Header.Set("X-Admin-Token", tok)
	recLinuxList := httptest.NewRecorder()
	muxLinux.ServeHTTP(recLinuxList, reqLinuxList)
	if recLinuxList.Code != http.StatusOK {
		t.Fatalf("expected 200 on linux wifi list, got %d (%s)", recLinuxList.Code, recLinuxList.Body.String())
	}
	var linuxList WifiNetworksResponse
	_ = json.NewDecoder(recLinuxList.Body).Decode(&linuxList)
	if linuxList.ActiveSSID != "My:WiFi" || len(linuxList.Networks) != 2 || !linuxList.Networks[0].Saved {
		t.Fatalf("unexpected parsed linux wifi list: %+v", linuxList)
	}

	reqLinuxConn := httptest.NewRequest(http.MethodPost, "/api/system/wifi/connect", strings.NewReader(`{"ssid":"HiddenLab","password":"pw123","hidden":true}`))
	reqLinuxConn.Header.Set("X-Admin-Token", tok)
	recLinuxConn := httptest.NewRecorder()
	muxLinux.ServeHTTP(recLinuxConn, reqLinuxConn)
	if recLinuxConn.Code != http.StatusOK {
		t.Fatalf("expected 200 on linux connect, got %d (%s)", recLinuxConn.Code, recLinuxConn.Body.String())
	}
	expectedStdin := base64.StdEncoding.EncodeToString([]byte("HiddenLab")) + "\n" + base64.StdEncoding.EncodeToString([]byte("pw123")) + "\nyes\n"
	if lastStdin != expectedStdin {
		t.Fatalf("unexpected stdin payload: got %q, want %q", lastStdin, expectedStdin)
	}
}

type stdinCapturingRunner struct {
	inner   platform.CmdRunner
	onInput func(string)
}

func (s *stdinCapturingRunner) Run(ctx context.Context, args []string, opts platform.CmdOptions) platform.CmdResult {
	if len(opts.Input) > 0 && s.onInput != nil {
		s.onInput(string(opts.Input))
	}
	return s.inner.Run(ctx, args, opts)
}

func (s *stdinCapturingRunner) RunShell(ctx context.Context, cmd string, opts platform.CmdOptions) platform.CmdResult {
	return s.inner.RunShell(ctx, cmd, opts)
}

func (s *stdinCapturingRunner) Stream(ctx context.Context, cmd string, opts platform.CmdOptions, cb func(string) error) (int, error) {
	return s.inner.Stream(ctx, cmd, opts, cb)
}

func TestValidateDeviceName(t *testing.T) {
	validCases := []struct {
		raw  string
		want string
	}{
		{"거실 스피커", "거실 스피커"},
		{"  Living Room 01  ", "Living Room 01"},
		{"studio-dac_v2", "studio-dac_v2"},
		{strings.Repeat("가", 63), strings.Repeat("가", 63)},
	}
	for _, tc := range validCases {
		got, err := ValidateDeviceName(tc.raw)
		if err != nil {
			t.Fatalf("expected valid name for %q, got error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ValidateDeviceName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"   ",
		strings.Repeat("a", 64),
		strings.Repeat("가", 64),
		"line1\nline2",
		"tab\tname",
		`bad"quote`,
		`bad'quote`,
		`bad\slash`,
		"bad`tick",
		"bad$var",
		"bad;semi",
		"bad%H",
	}
	for _, raw := range invalidCases {
		if got, err := ValidateDeviceName(raw); err == nil {
			t.Fatalf("expected error for invalid name %q, got %q", raw, got)
		}
	}
}

func TestReplaceGMediaRenderFriendlyName(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		newName string
		want    string
		changed bool
	}{
		{
			name:    "short flag quoted",
			in:      "#!/sbin/openrc-run\ncommand_args=\"-f \\\"old\\\" -I 0.0.0.0\"\n",
			newName: "거실 스피커",
			want:    "#!/sbin/openrc-run\ncommand_args=\"-f \\\"거실 스피커\\\" -I 0.0.0.0\"\n",
			changed: true,
		},
		{
			name:    "short flag unquoted",
			in:      "#!/sbin/openrc-run\ncommand_args=\"-f old --port=49494\"\n",
			newName: "Bedroom",
			want:    "#!/sbin/openrc-run\ncommand_args=\"-f \\\"Bedroom\\\" --port=49494\"\n",
			changed: true,
		},
		{
			name:    "long flag equals",
			in:      "#!/sbin/openrc-run\ncommand_args=\"--friendly-name=old\"\n",
			newName: "Study Room",
			want:    "#!/sbin/openrc-run\ncommand_args=\"--friendly-name=\\\"Study Room\\\"\"\n",
			changed: true,
		},
		{
			name:    "long flag spaced single quotes",
			in:      "#!/sbin/openrc-run\ncommand_args=\"--friendly-name 'Old Name' -u uuid\"\n",
			newName: "New Name",
			want:    "#!/sbin/openrc-run\ncommand_args=\"--friendly-name \\\"New Name\\\" -u uuid\"\n",
			changed: true,
		},
		{
			name:    "no friendly flag appends -f",
			in:      "# command_args=\"ignored\"\ncommand_args=\"-I 0.0.0.0\"\n",
			newName: "거실",
			want:    "# command_args=\"ignored\"\ncommand_args=\"-I 0.0.0.0 -f \\\"거실\\\"\"\n",
			changed: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := replaceGMediaRenderFriendlyName(tc.in, tc.newName)
			if changed != tc.changed {
				t.Fatalf("changed = %v, want %v", changed, tc.changed)
			}
			if got != tc.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestDeviceNameSharedVsDedicatedAndPersistence(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfgShared := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     true,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	mgr := NewManager(cfgShared, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// Unauthenticated -> 401
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/system/device-name", strings.NewReader(`{"name":"거실"}`)))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	// Dedicated mode rejects /api/system/device-name with 400
	muxDed, authDed := newTestSystemMux(t, config.ModeDedicated)
	tokDed, _ := authDed.CreateSession()
	reqDed := httptest.NewRequest(http.MethodPost, "/api/system/device-name", strings.NewReader(`{"name":"거실"}`))
	reqDed.Header.Set("X-Admin-Token", tokDed)
	recDed := httptest.NewRecorder()
	muxDed.ServeHTTP(recDed, reqDed)
	if recDed.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 in dedicated mode, got %d (%s)", recDed.Code, recDed.Body.String())
	}

	// Shared mode updates display_name without changing hostname
	reqSet := httptest.NewRequest(http.MethodPost, "/api/system/device-name", strings.NewReader(`{"name":"거실 스피커"}`))
	reqSet.Header.Set("X-Admin-Token", tok)
	recSet := httptest.NewRecorder()
	mux.ServeHTTP(recSet, reqSet)
	if recSet.Code != http.StatusOK {
		t.Fatalf("expected 200 in shared mode, got %d (%s)", recSet.Code, recSet.Body.String())
	}

	recInfo := httptest.NewRecorder()
	mux.ServeHTTP(recInfo, httptest.NewRequest(http.MethodGet, "/api/system/info", nil))
	var info SystemInfo
	if err := json.NewDecoder(recInfo.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.DisplayName != "거실 스피커" {
		t.Fatalf("expected display_name '거실 스피커', got %q", info.DisplayName)
	}
	if info.Hostname == "거실 스피커" {
		t.Fatalf("expected OS hostname unchanged, got %q", info.Hostname)
	}

	// Changing icon preserves device_name, and reloading preserves both
	reqIcon := httptest.NewRequest(http.MethodPost, "/api/system/icon", strings.NewReader(`{"icon":"speaker"}`))
	reqIcon.Header.Set("X-Admin-Token", tok)
	recIcon := httptest.NewRecorder()
	mux.ServeHTTP(recIcon, reqIcon)
	if recIcon.Code != http.StatusOK {
		t.Fatalf("expected 200 on icon change, got %d", recIcon.Code)
	}

	mgrReloaded := NewManager(cfgShared, auth, platform.NewExecRunner(), fakeMCPProvider{}, "# lic", logger)
	if got := mgrReloaded.CurrentDeviceName(); got != "거실 스피커" {
		t.Fatalf("expected persisted device_name '거실 스피커', got %q", got)
	}
	if got := mgrReloaded.CurrentAppIcon(); got != "speaker" {
		t.Fatalf("expected persisted app_icon 'speaker', got %q", got)
	}
}

func TestDeviceNameNonMockUpdatesServices(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	unitPath := filepath.Join(dir, "gmediarender")
	if err := os.WriteFile(unitPath, []byte("#!/sbin/openrc-run\ncommand_args=\"-f \\\"old\\\"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(dir, "music-dashboard-set-device-name")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var capturedStdin string
	inner := &fakeSysRunner{
		handler: func(cmd string) platform.CmdResult {
			switch {
			case strings.Contains(cmd, "music-dashboard-set-device-name"):
				return platform.CmdResult{
					Code:   0,
					Stdout: "updated:shairport-sync.conf\nupdated:bluetooth-main.conf\nrestarted:bluetooth\n",
				}
			case cmd == "rc-service --user gmediarender status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			case cmd == "rc-service --user upmpdcli status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			case cmd == "rc-service --user shairport-sync status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}
	runner := &stdinCapturingRunner{
		inner: inner,
		onInput: func(in string) {
			capturedStdin = in
		},
	}

	mgr := NewManager(cfg, auth, runner, fakeMCPProvider{}, "# lic", logger)
	mgr.gmediarenderUnitPath = unitPath
	mgr.upmpdcliUserConfPath = filepath.Join(dir, "upmpdcli.conf")
	mgr.upmpdcliSystemConfPath = filepath.Join(dir, "missing-upmpdcli.conf")
	mgr.deviceNameHelperPath = helperPath
	mgr.shairportConfPath = filepath.Join(dir, "missing-shairport.conf")
	mgr.bluetoothConfPath = filepath.Join(dir, "missing-bt.conf")
	if err := os.WriteFile(mgr.upmpdcliUserConfPath, []byte("#friendlyname = Old\n#avfriendlyname = Old-UPnP/AV\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/system/device-name", strings.NewReader(`{"name":"거실 스피커"}`))
	req.Header.Set("X-Admin-Token", tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	rawUnit, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawUnit), `-f \"거실 스피커\"`) {
		t.Fatalf("expected updated gmediarender init script, got:\n%s", string(rawUnit))
	}

	wantStdin := base64.StdEncoding.EncodeToString([]byte("거실 스피커")) + "\n"
	if capturedStdin != wantStdin {
		t.Fatalf("helper stdin = %q, want %q", capturedStdin, wantStdin)
	}

	rawUp, err := os.ReadFile(mgr.upmpdcliUserConfPath)
	if err != nil {
		t.Fatal(err)
	}
	upStr := string(rawUp)
	for _, wantLine := range []string{
		"friendlyname = 거실 스피커",
		"avfriendlyname = 거실 스피커",
		"ohproductroom = 거실 스피커",
	} {
		if !strings.Contains(upStr, wantLine) {
			t.Fatalf("expected %q in updated upmpdcli.conf, got:\n%s", wantLine, upStr)
		}
	}

	for _, expectedCall := range []string{
		"rc-service --user gmediarender restart",
		"rc-service --user upmpdcli restart",
		"rc-service --user shairport-sync restart",
		"sudo -n " + helperPath,
	} {
		if !inner.hasCall(expectedCall) {
			t.Fatalf("expected runner call %q in %v", expectedCall, inner.calls)
		}
	}
}

func TestReplaceUpmpdcliConfNames(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		newName string
		want    string
		changed bool
	}{
		{
			name:    "commented templates uncommented and missing ohproductroom appended",
			in:      "#friendlyname = UpMpd\n# avfriendlyname = UpMpd-UPnP/AV\n",
			newName: "musicbox",
			want:    "friendlyname = musicbox\navfriendlyname = musicbox\nohproductroom = musicbox\n",
			changed: true,
		},
		{
			name:    "active overrides with suffix replaced",
			in:      "friendlyname = OldBox\navfriendlyname = OldBox-UPnP/AV\nohproductroom = Main Room\n",
			newName: "livingroom",
			want:    "friendlyname = livingroom\navfriendlyname = livingroom\nohproductroom = livingroom\n",
			changed: true,
		},
		{
			name:    "active takes precedence over earlier comment",
			in:      "#friendlyname = Default\nfriendlyname = Active\n",
			newName: "studio",
			want:    "#friendlyname = Default\nfriendlyname = studio\navfriendlyname = studio\nohproductroom = studio\n",
			changed: true,
		},
		{
			name:    "duplicate active lines collapsed",
			in:      "friendlyname = First\nfriendlyname = Second\navfriendlyname = First-av\nohproductroom = Room1\n",
			newName: "dac",
			want:    "friendlyname = dac\navfriendlyname = dac\nohproductroom = dac\n",
			changed: true,
		},
		{
			name:    "already matching returns changed=false",
			in:      "friendlyname = dac\navfriendlyname = dac\nohproductroom = dac\n",
			newName: "dac",
			want:    "friendlyname = dac\navfriendlyname = dac\nohproductroom = dac\n",
			changed: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := replaceUpmpdcliConfNames(tc.in, tc.newName)
			if changed != tc.changed {
				t.Fatalf("changed = %v, want %v", changed, tc.changed)
			}
			if got != tc.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestExtractUpmpdcliConfigPath(t *testing.T) {
	cases := []struct {
		unit string
		home string
		want string
	}{
		{"command_args=\"-c ${HOME}/.config/upmpdcli.conf\"\n", "/home/pi", "/home/pi/.config/upmpdcli.conf"},
		{"command_args=\"--config=/etc/upmpdcli.conf\"\n", "/home/pi", "/etc/upmpdcli.conf"},
		{"command_args=\"--config '$HOME/.config/my upmpd.conf'\"\n", "/home/pi", "/home/pi/.config/my upmpd.conf"},
		{"command_args=\"-c=%h/u.conf\"\n", "/home/pi", "/home/pi/u.conf"},
		{"command_args=\"\"\n", "/home/pi", ""},
	}
	for _, tc := range cases {
		if got := extractUpmpdcliConfigPath(tc.unit, tc.home); got != tc.want {
			t.Fatalf("extractUpmpdcliConfigPath(%q) = %q, want %q", tc.unit, got, tc.want)
		}
	}
}

func TestHostnameNonMockUpdatesUserUpmpdcliConfig(t *testing.T) {
	dir := t.TempDir()
	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
		Logger:              logger,
	})
	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}

	helperPath := filepath.Join(dir, "music-dashboard-set-hostname")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	userConf := filepath.Join(dir, "upmpdcli.conf")
	if err := os.WriteFile(userConf, []byte("friendlyname = old\navfriendlyname = old-UPnP/AV\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeSysRunner{
		handler: func(cmd string) platform.CmdResult {
			switch cmd {
			case "rc-service --user upmpdcli status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}

	mgr := NewManager(cfg, auth, runner, fakeMCPProvider{}, "# lic", logger)
	mgr.hostnameHelperPath = helperPath
	mgr.upmpdcliUserConfPath = userConf
	mgr.upmpdcliSystemConfPath = filepath.Join(dir, "missing-upmpdcli.conf")
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodPost, "/api/system/hostname", strings.NewReader(`{"hostname":"audiobox"}`))
	req.Header.Set("X-Admin-Token", tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	raw, err := os.ReadFile(userConf)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"friendlyname = audiobox",
		"avfriendlyname = audiobox",
		"ohproductroom = audiobox",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in updated user upmpdcli.conf, got:\n%s", want, got)
		}
	}
	if !runner.hasCall("rc-service --user upmpdcli restart") {
		t.Fatalf("expected user upmpdcli restart, got %v", runner.calls)
	}
}

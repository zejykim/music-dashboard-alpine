package updates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type recordingRunner struct {
	mu      sync.Mutex
	calls   [][]string
	active  bool
	rstCode int
}

func (r *recordingRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), args...))
	active := r.active
	rstCode := r.rstCode
	r.mu.Unlock()

	if len(args) == 4 && args[0] == "rc-service" && args[1] == "--user" && args[2] == "music-dashboard" && args[3] == "status" {
		if active {
			return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
		}
		return platform.CmdResult{Code: 3, Stdout: " * status: stopped\n"}
	}
	if len(args) == 4 && args[0] == "rc-service" && args[1] == "--user" && args[2] == "music-dashboard" && args[3] == "restart" {
		return platform.CmdResult{Code: rstCode}
	}
	return platform.CmdResult{Code: 0}
}

func (r *recordingRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (r *recordingRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func waitForJobTerminal(t *testing.T, mgr *Manager, wantStates ...string) AppUpdateJobStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job := mgr.getAppUpdateJob()
		for _, ws := range wantStates {
			if job.State == ws {
				return job
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job state %v, last=%+v", wantStates, mgr.getAppUpdateJob())
	return AppUpdateJobStatus{}
}

func waitForApplyUnlock(t *testing.T, mgr *Manager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.appApplyMu.TryLock() {
			mgr.appApplyMu.Unlock()
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for appApplyMu unlock")
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.4.0", "2.3.0", 1},
		{"v2.3.1", "2.3.0", 1},
		{"2.3.0", "2.3.0", 0},
		{"2.2.9", "2.3.0", -1},
		{"2.4.0", "2.4.0-rc.1", 1},
		{"2.4.0-alpha.1", "2.4.0", -1},
		{"2.4.0-beta.2", "2.4.0-beta.1", 1},
		{"2.4", "2.3.9", 1},
		{"invalid", "2.3.0", 0},
		{"2.3.0", "", 0},
	}
	for _, tc := range cases {
		if got := compareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("compareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseSHA256Sums(t *testing.T) {
	sum := strings.Repeat("a", 64)
	content := strings.Join([]string{
		"# comment line",
		sum + "  music-dashboard-linux-arm64",
		strings.Repeat("B", 64) + " *./music-dashboard-linux-amd64",
		"short music-dashboard-linux-bad",
	}, "\n")

	if got, ok := parseSHA256Sums(content, "music-dashboard-linux-arm64"); !ok || got != sum {
		t.Fatalf("expected %s, got %q (ok=%v)", sum, got, ok)
	}
	wantAmd := strings.Repeat("b", 64)
	if got, ok := parseSHA256Sums(content, "music-dashboard-linux-amd64"); !ok || got != wantAmd {
		t.Fatalf("expected %s, got %q (ok=%v)", wantAmd, got, ok)
	}
	if _, ok := parseSHA256Sums(content, "missing-file"); ok {
		t.Fatal("expected missing-file to return ok=false")
	}
	if _, ok := parseSHA256Sums(content, "music-dashboard-linux-bad"); ok {
		t.Fatal("expected invalid hash to return ok=false")
	}
}

func TestAppUpdateStatusCacheRefreshAndErrors(t *testing.T) {
	var hits atomic.Int32
	var statusCode atomic.Int32
	var rateRemain atomic.Value
	statusCode.Store(http.StatusOK)
	rateRemain.Store("59")

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if rem, ok := rateRemain.Load().(string); ok {
			w.Header().Set("X-RateLimit-Remaining", rem)
		}
		code := int(statusCode.Load())
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     "v99.0.0",
			"html_url":     "https://github.com/zejykim/music-dashboard-alpine/releases/tag/v99.0.0",
			"body":         "Release notes v99.0.0",
			"published_at": "2026-12-26T00:00:00Z",
		})
	}))
	defer apiSrv.Close()

	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "music-dashboard")
	if err := os.WriteFile(fakeExe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, nil, &recordingRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.githubAPIBase = apiSrv.URL
	mgr.goos = "linux"
	mgr.goarch = "arm64"
	mgr.exePathFn = func() (string, error) { return fakeExe, nil }

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// 1. First request succeeds and populates cache (allowed in shared mode)
	rec1 := httptest.NewRecorder()
	mux.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/updates/app", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec1.Code)
	}
	var resp1 AppUpdateResponse
	if err := json.NewDecoder(rec1.Body).Decode(&resp1); err != nil {
		t.Fatal(err)
	}
	if !resp1.Info.UpdateAvailable || resp1.Info.LatestVersion != "99.0.0" || !resp1.Info.CanApply {
		t.Fatalf("unexpected info: %+v", resp1.Info)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 API hit, got %d", hits.Load())
	}

	// 2. Second request uses 15-minute cache
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/updates/app", nil))
	if rec2.Code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("expected cached response with 1 hit, code=%d hits=%d", rec2.Code, hits.Load())
	}

	// 3. refresh=1 bypasses cache
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/updates/app?refresh=1", nil))
	if rec3.Code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("expected cache bypass with 2 hits, code=%d hits=%d", rec3.Code, hits.Load())
	}

	// 4. 404 returns friendly message (and is not cached)
	statusCode.Store(http.StatusNotFound)
	rec4 := httptest.NewRecorder()
	mux.ServeHTTP(rec4, httptest.NewRequest(http.MethodGet, "/api/updates/app?refresh=1", nil))
	var resp4 AppUpdateResponse
	_ = json.NewDecoder(rec4.Body).Decode(&resp4)
	if !strings.Contains(resp4.Info.Error, "릴리즈가 없습니다") {
		t.Fatalf("expected friendly 404 error, got %q", resp4.Info.Error)
	}

	// 5. 403 rate limit returns friendly message
	statusCode.Store(http.StatusForbidden)
	rateRemain.Store("0")
	rec5 := httptest.NewRecorder()
	mux.ServeHTTP(rec5, httptest.NewRequest(http.MethodGet, "/api/updates/app?refresh=1", nil))
	var resp5 AppUpdateResponse
	_ = json.NewDecoder(rec5.Body).Decode(&resp5)
	if !strings.Contains(resp5.Info.Error, "요청 한도") {
		t.Fatalf("expected rate-limit error, got %q", resp5.Info.Error)
	}
}

func TestAppUpdateApplyAuthSuccessMismatchAndConflict(t *testing.T) {
	newBinContent := []byte("brand-new-static-binary-v99.0.0")
	sumBytes := sha256.Sum256(newBinContent)
	validHash := hex.EncodeToString(sumBytes[:])
	var serveBadHash atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/zejykim/music-dashboard-alpine/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v99.0.0",
				"html_url": "https://example.invalid/releases/v99.0.0",
				"body":     "notes",
			})
		case "/dl/v99.0.0/SHA256SUMS.txt":
			h := validHash
			if serveBadHash.Load() {
				h = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  music-dashboard-linux-arm64\n", h)
		case "/dl/v99.0.0/music-dashboard-linux-arm64":
			_, _ = w.Write(newBinContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "music-dashboard")
	if err := os.WriteFile(exePath, []byte("original-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{
		ConfigDir:           dir,
		DisableFailureDelay: true,
	})
	tok, _ := auth.CreateSession()
	runner := &recordingRunner{active: true, rstCode: 0}

	mgr := NewManager(config.Config{
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeShared,
		Capabilities: config.DefaultCapabilities(config.ModeShared),
	}, auth, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	mgr.githubAPIBase = srv.URL
	mgr.downloadBase = srv.URL + "/dl"
	mgr.goos = "linux"
	mgr.goarch = "arm64"
	mgr.exePathFn = func() (string, error) { return exePath, nil }
	mgr.restartDelay = 0

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// 1. Unauthorized without admin token -> 401
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodPost, "/api/updates/app/apply", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin token, got %d", recUnauth.Code)
	}

	// 2. SHA-256 mismatch leaves original binary untouched and cleans temp files
	serveBadHash.Store(true)
	reqBad := httptest.NewRequest(http.MethodPost, "/api/updates/app/apply", nil)
	reqBad.Header.Set("X-Admin-Token", tok)
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusOK {
		t.Fatalf("expected 200 starting apply, got %d: %s", recBad.Code, recBad.Body.String())
	}
	badJob := waitForJobTerminal(t, mgr, "failed")
	waitForApplyUnlock(t, mgr)
	if !strings.Contains(badJob.Message, "SHA-256") {
		t.Fatalf("expected SHA-256 failure message, got %q", badJob.Message)
	}
	gotOrig, _ := os.ReadFile(exePath)
	if string(gotOrig) != "original-binary" {
		t.Fatalf("original binary must remain untouched on hash mismatch, got %q", string(gotOrig))
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("expected no leftover temp files on hash mismatch, got %d entries", len(entries))
	}

	// 3. Concurrent lock returns 409 Conflict
	mgr.appApplyMu.Lock()
	reqConflict := httptest.NewRequest(http.MethodPost, "/api/updates/app/apply", nil)
	reqConflict.Header.Set("X-Admin-Token", tok)
	recConflict := httptest.NewRecorder()
	mux.ServeHTTP(recConflict, reqConflict)
	mgr.appApplyMu.Unlock()
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict while apply lock held, got %d", recConflict.Code)
	}

	// 4. Successful update replaces binary atomically, sets 0755, and restarts systemd user service (shared mode allowed)
	serveBadHash.Store(false)
	reqOK := httptest.NewRequest(http.MethodPost, "/api/updates/app/apply", nil)
	reqOK.Header.Set("X-Admin-Token", tok)
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 starting apply in shared mode, got %d: %s", recOK.Code, recOK.Body.String())
	}
	okJob := waitForJobTerminal(t, mgr, "restarting", "completed")
	waitForApplyUnlock(t, mgr)
	if okJob.State != "restarting" || !okJob.Restarting {
		t.Fatalf("expected restarting state when systemd service is active, got %+v", okJob)
	}
	gotNew, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotNew, newBinContent) {
		t.Fatalf("expected replaced binary content, got %q", string(gotNew))
	}
	if fi, err := os.Stat(exePath); err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permissions on replaced binary, err=%v mode=%v", err, fi.Mode())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("expected no leftover temp files after success, got %d entries", len(entries))
	}

	wantRestart := []string{"rc-service", "--user", "music-dashboard", "restart"}
	runner.mu.Lock()
	foundRestart := false
	for _, call := range runner.calls {
		if reflect.DeepEqual(call, wantRestart) {
			foundRestart = true
			break
		}
	}
	runner.mu.Unlock()
	if !foundRestart {
		t.Fatalf("expected restart call %v, got %#v", wantRestart, runner.calls)
	}
}

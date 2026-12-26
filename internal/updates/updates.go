package updates

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const apkHelperPath = "/usr/local/sbin/music-dashboard-apk"

var (
	apkUpgradableLineRegex = regexp.MustCompile(`^(\S+)\s+(\S+)\s+\{[^}]*\}.*\[upgradable from:\s*(\S+)\]`)
	apkNameVerRegex        = regexp.MustCompile(`^(.+)-([0-9][^\s-]*-r[0-9]+)$`)
	apkSimUpgradeRegex     = regexp.MustCompile(`Upgrading\s+(\S+)\s+\(`)
)

// UpgradablePackage represents one upgradable apk package.
type UpgradablePackage struct {
	Name             string `json:"name"`
	CurrentVersion   string `json:"current_version"`
	CandidateVersion string `json:"candidate_version"`
	Architecture     string `json:"architecture"`
	KeptBack         bool   `json:"kept_back"`
}

// UpdateStatusResponse matches GET /api/updates/status.
type UpdateStatusResponse struct {
	UpgradableCount    int                 `json:"upgradable_count"`
	SafeUpgradeCount   int                 `json:"safe_upgrade_count"`
	DistUpgradeCount   int                 `json:"dist_upgrade_count"`
	Packages           []UpgradablePackage `json:"packages"`
	RebootRequired     bool                `json:"reboot_required"`
	RebootRequiredPkgs []string            `json:"reboot_required_pkgs"`
}

// Manager manages apk update inspection, checks, WebSocket streaming upgrades, and app binary self-updates.
type Manager struct {
	cfg             config.Config
	auth            *platform.AuthManager
	runner          platform.CmdRunner
	logger          *slog.Logger
	updateMu        sync.Mutex
	rebootFlagPaths []string
	rebootPkgsPaths []string
	osReleasePath   string
	modulesDir      string
	mockStepDelay   time.Duration
	upgrader        websocket.Upgrader

	appUpdateMu        sync.Mutex
	appApplyMu         sync.Mutex
	appUpdateCache     *AppUpdateInfo
	appUpdateCachedAt  time.Time
	appUpdateJob       AppUpdateJobStatus
	updateRepo         string
	githubAPIBase      string
	downloadBase       string
	apiHTTPClient      *http.Client
	downloadHTTPClient *http.Client
	goos               string
	goarch             string
	exePathFn          func() (string, error)
	restartDelay       time.Duration
}

// NewManager constructs an updates Manager.
func NewManager(cfg config.Config, auth *platform.AuthManager, runner platform.CmdRunner, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	repo := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_UPDATE_REPO"))
	if repo == "" {
		repo = defaultUpdateRepo
	}
	return &Manager{
		cfg:             cfg,
		auth:            auth,
		runner:          runner,
		logger:          logger,
		rebootFlagPaths: []string{"/var/run/reboot-required", "/run/reboot-required"},
		rebootPkgsPaths: []string{"/var/run/reboot-required.pkgs", "/run/reboot-required.pkgs"},
		osReleasePath:   "/proc/sys/kernel/osrelease",
		modulesDir:      "/lib/modules",
		mockStepDelay:   400 * time.Millisecond,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
		updateRepo:         repo,
		githubAPIBase:      "https://api.github.com",
		apiHTTPClient:      &http.Client{Timeout: 10 * time.Second},
		downloadHTTPClient: &http.Client{Timeout: 180 * time.Second},
		goos:               runtime.GOOS,
		goarch:             runtime.GOARCH,
		exePathFn:          defaultExecutablePath,
		restartDelay:       800 * time.Millisecond,
	}
}

func defaultExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

// RegisterRoutes mounts /api/updates endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	requireAdmin := platform.RequireAdmin(m.auth)

	mux.HandleFunc("GET /api/updates/app", m.handleAppUpdateStatus)
	mux.Handle("POST /api/updates/app/apply", requireAdmin(http.HandlerFunc(m.handleAppUpdateApply)))

	mux.HandleFunc("GET /api/updates/status", m.handleStatus)
	mux.Handle("POST /api/updates/check",
		platform.RequireCap(m.cfg.Capabilities, config.CapAPKUpdates)(
			requireAdmin(http.HandlerFunc(m.handleCheck)),
		),
	)
	mux.HandleFunc("GET /api/updates/ws/run", m.handleWSRun)
}

func (m *Manager) getRebootRequired() (bool, []string) {
	pkgs := []string{}
	if m.cfg.MockMode {
		return false, pkgs
	}
	required := false
	for _, p := range m.rebootFlagPaths {
		if _, err := os.Stat(p); err == nil {
			required = true
			break
		}
	}
	seen := make(map[string]struct{})
	for _, pkgFile := range m.rebootPkgsPaths {
		f, err := os.Open(pkgFile)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			name := strings.TrimSpace(scanner.Text())
			if name != "" {
				if _, ok := seen[name]; !ok {
					seen[name] = struct{}{}
					pkgs = append(pkgs, name)
				}
			}
		}
		_ = f.Close()
		break
	}

	// Alpine kernel upgrade detection: if /lib/modules exists and has entries,
	// but the running kernel's module directory is gone, a reboot is required.
	if m.osReleasePath != "" && m.modulesDir != "" {
		if entries, err := os.ReadDir(m.modulesDir); err == nil && len(entries) > 0 {
			if rawRel, rErr := os.ReadFile(m.osReleasePath); rErr == nil {
				runningRel := strings.TrimSpace(string(rawRel))
				if runningRel != "" {
					if _, statErr := os.Stat(filepath.Join(m.modulesDir, runningRel)); os.IsNotExist(statErr) {
						required = true
						label := fmt.Sprintf("kernel (%s)", runningRel)
						if _, ok := seen[label]; !ok {
							seen[label] = struct{}{}
							pkgs = append(pkgs, label)
						}
					}
				}
			}
		}
	}

	return required, pkgs
}

func splitAPKNameVer(token string) (name, ver string) {
	if m := apkNameVerRegex.FindStringSubmatch(token); len(m) == 3 {
		return m[1], m[2]
	}
	return token, ""
}

func parseAPKUpgradableOutput(stdout string) []UpgradablePackage {
	packages := []UpgradablePackage{}
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		matches := apkUpgradableLineRegex.FindStringSubmatch(line)
		if len(matches) != 4 {
			continue
		}
		name, candidateVer := splitAPKNameVer(matches[1])
		arch := matches[2]
		_, currentVer := splitAPKNameVer(matches[3])
		if currentVer == "" {
			currentVer = matches[3]
		}
		packages = append(packages, UpgradablePackage{
			Name:             name,
			CurrentVersion:   currentVer,
			CandidateVersion: candidateVer,
			Architecture:     arch,
		})
	}
	return packages
}

func parseAPKSimulateUpgrades(stdout string) map[string]struct{} {
	upgrading := make(map[string]struct{})
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if m := apkSimUpgradeRegex.FindStringSubmatch(line); len(m) == 2 {
			upgrading[m[1]] = struct{}{}
		}
	}
	return upgrading
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, UpdateStatusResponse{
			UpgradableCount:  3,
			SafeUpgradeCount: 2,
			DistUpgradeCount: 1,
			Packages: []UpgradablePackage{
				{Name: "pipewire", CurrentVersion: "1.4.0-r0", CandidateVersion: "1.4.1-r0", Architecture: "aarch64"},
				{Name: "wireplumber", CurrentVersion: "0.5.7-r0", CandidateVersion: "0.5.8-r0", Architecture: "aarch64"},
				{Name: "linux-lts", CurrentVersion: "6.12.10-r0", CandidateVersion: "6.12.12-r0", Architecture: "aarch64", KeptBack: true},
			},
			RebootRequired:     false,
			RebootRequiredPkgs: []string{},
		})
		return
	}

	res := m.runner.Run(r.Context(), []string{"apk", "list", "-u"}, platform.CmdOptions{Timeout: 30 * time.Second})
	packages := []UpgradablePackage{}
	if res.Code == 0 && res.Stdout != "" {
		packages = parseAPKUpgradableOutput(res.Stdout)
	}

	safeCount := len(packages)
	distCount := 0
	if len(packages) > 0 {
		simRes := m.runner.Run(r.Context(), []string{"apk", "upgrade", "--simulate"}, platform.CmdOptions{Timeout: 30 * time.Second})
		if simRes.Code == 0 && simRes.Stdout != "" {
			simSet := parseAPKSimulateUpgrades(simRes.Stdout)
			if len(simSet) > 0 {
				safeCount = 0
				for i := range packages {
					if _, ok := simSet[packages[i].Name]; ok {
						safeCount++
					} else {
						packages[i].KeptBack = true
						distCount++
					}
				}
			}
		}
	}

	rebootReq, rebootPkgs := m.getRebootRequired()

	platform.WriteJSON(w, http.StatusOK, UpdateStatusResponse{
		UpgradableCount:    len(packages),
		SafeUpgradeCount:   safeCount,
		DistUpgradeCount:   distCount,
		Packages:           packages,
		RebootRequired:     rebootReq,
		RebootRequiredPkgs: rebootPkgs,
	})
}

func (m *Manager) handleCheck(w http.ResponseWriter, r *http.Request) {
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]string{
			"status":  "ok",
			"message": "Mock: apk update completed",
		})
		return
	}

	if !m.updateMu.TryLock() {
		platform.WriteError(w, platform.ErrConflict("이미 다른 업데이트 작업이 진행 중입니다."))
		return
	}
	defer m.updateMu.Unlock()

	res := m.runner.Run(r.Context(), []string{"sudo", apkHelperPath, "update"}, platform.CmdOptions{Timeout: 120 * time.Second})
	if res.Code != 0 {
		detail := res.Stderr
		if detail == "" {
			detail = res.Stdout
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("패키지 목록 갱신 실패: %s", detail)))
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "패키지 목록 갱신 완료",
	})
}

type wsRunRequest struct {
	Action string `json:"action"`
	Token  string `json:"token"`
}

func (m *Manager) handleWSRun(w http.ResponseWriter, r *http.Request) {
	conn, err := m.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	var req wsRunRequest
	if err := conn.ReadJSON(&req); err != nil {
		return
	}

	if !m.cfg.Capabilities.Allowed(config.CapAPKUpdates) {
		_ = conn.WriteJSON(map[string]any{
			"type":    "error",
			"code":    "feature_disabled",
			"message": "공용 서버 모드에서는 OS 패키지 업데이트가 비활성화되어 있습니다.",
		})
		return
	}

	if m.auth == nil || !m.auth.ValidateToken(req.Token) {
		_ = conn.WriteJSON(map[string]any{
			"type":    "error",
			"code":    "auth_required",
			"message": "관리자 인증이 필요합니다. 다시 로그인 후 시도해주세요.",
		})
		return
	}

	if !m.updateMu.TryLock() {
		_ = conn.WriteJSON(map[string]any{
			"type":    "error",
			"message": "이미 다른 업데이트 작업이 진행 중입니다. 잠시 후 다시 시도해주세요.",
		})
		return
	}
	defer m.updateMu.Unlock()

	var cmd string
	switch req.Action {
	case "apk_update":
		cmd = fmt.Sprintf("sudo %s update && apk list -u 2>/dev/null", apkHelperPath)
	case "apk_upgrade":
		cmd = fmt.Sprintf("sudo %s upgrade && sudo %s clean", apkHelperPath, apkHelperPath)
	case "apk_dist_upgrade":
		cmd = fmt.Sprintf("sudo %s dist-upgrade && sudo %s clean", apkHelperPath, apkHelperPath)
	default:
		_ = conn.WriteJSON(map[string]any{
			"type":    "error",
			"message": fmt.Sprintf("지원하지 않는 동작입니다: %s", req.Action),
		})
		return
	}

	if err := conn.WriteJSON(map[string]any{
		"type":    "start",
		"action":  req.Action,
		"command": cmd,
	}); err != nil {
		return
	}

	if m.cfg.MockMode {
		steps := []string{
			fmt.Sprintf("Executing mock command: %s", cmd),
			"fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/main/aarch64/APKINDEX.tar.gz",
			"fetch https://dl-cdn.alpinelinux.org/alpine/v3.21/community/aarch64/APKINDEX.tar.gz",
			"(1/2) Upgrading pipewire (1.4.0-r0 -> 1.4.1-r0)",
			"(2/2) Upgrading wireplumber (0.5.7-r0 -> 0.5.8-r0)",
			"Executing busybox-1.37.0-r12.trigger",
			"OK: 245 MiB in 128 packages",
			"Update completed successfully!",
		}
		for _, step := range steps {
			if err := conn.WriteJSON(map[string]any{
				"type": "log",
				"data": step + "\r\n",
			}); err != nil {
				return
			}
			if m.mockStepDelay > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(m.mockStepDelay):
				}
			}
		}
		_ = conn.WriteJSON(map[string]any{
			"type":       "done",
			"returncode": 0,
		})
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var wsMu sync.Mutex
	code, streamErr := m.runner.Stream(ctx, cmd, platform.CmdOptions{Timeout: -1}, func(line string) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		return conn.WriteJSON(map[string]any{
			"type": "log",
			"data": line,
		})
	})
	if streamErr != nil {
		_ = conn.WriteJSON(map[string]any{
			"type":    "error",
			"message": streamErr.Error(),
		})
		return
	}

	_ = conn.WriteJSON(map[string]any{
		"type": "log",
		"data": fmt.Sprintf("\n[Process exited with code %d]\n", code),
	})

	rebootReq, rebootPkgs := m.getRebootRequired()
	_ = conn.WriteJSON(map[string]any{
		"type":                 "done",
		"returncode":           code,
		"reboot_required":      rebootReq,
		"reboot_required_pkgs": rebootPkgs,
	})
}

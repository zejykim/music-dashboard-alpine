package updates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const (
	defaultUpdateRepo   = "zejykim/music-dashboard-alpine"
	appUpdateCacheTTL   = 15 * time.Minute
	maxReleaseNotesRune = 4000
	maxSHA256SumsBytes  = 64 * 1024
	maxBinaryBytes      = 128 * 1024 * 1024
	maxAppUpdateLogs    = 30
)

var releaseTagRegex = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([-.][A-Za-z0-9.]+)?$`)

// AppUpdateInfo describes the current vs. latest GitHub Release state for music-dashboard itself.
type AppUpdateInfo struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version,omitempty"`
	LatestTag       string `json:"latest_tag,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Supported       bool   `json:"supported"`
	Arch            string `json:"arch"`
	CanApply        bool   `json:"can_apply"`
	CantApplyReason string `json:"cant_apply_reason,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	ReleaseNotes    string `json:"release_notes,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	CheckedAt       int64  `json:"checked_at"`
	Repo            string `json:"repo"`
	Error           string `json:"error,omitempty"`
}

// AppUpdateJobStatus describes the live status of a self-update job.
type AppUpdateJobStatus struct {
	State          string   `json:"state"`
	CurrentVersion string   `json:"current_version,omitempty"`
	TargetVersion  string   `json:"target_version,omitempty"`
	Message        string   `json:"message,omitempty"`
	Restarting     bool     `json:"restarting,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
	Logs           []string `json:"logs,omitempty"`
}

// AppUpdateResponse is returned by GET /api/updates/app.
type AppUpdateResponse struct {
	Info AppUpdateInfo      `json:"info"`
	Job  AppUpdateJobStatus `json:"job"`
}

type githubReleasePayload struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
}

func normalizeSemver(raw string) (nums [3]int, prerelease string, ok bool) {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		return nums, "", false
	}
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		prerelease = v[idx+1:]
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return nums, "", false
	}
	for i := 0; i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, prerelease, true
}

// compareSemver returns 1 if a > b, -1 if a < b, and 0 if equal (or invalid).
func compareSemver(a, b string) int {
	na, pa, oka := normalizeSemver(a)
	nb, pb, okb := normalizeSemver(b)
	if !oka || !okb {
		return 0
	}
	for i := 0; i < 3; i++ {
		if na[i] > nb[i] {
			return 1
		}
		if na[i] < nb[i] {
			return -1
		}
	}
	// Release version is greater than prerelease of same numeric core.
	if pa == "" && pb != "" {
		return 1
	}
	if pa != "" && pb == "" {
		return -1
	}
	if pa > pb {
		return 1
	}
	if pa < pb {
		return -1
	}
	return 0
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "\n…"
}

func parseSHA256Sums(content, targetFilename string) (string, bool) {
	target := strings.TrimSpace(targetFilename)
	if target == "" {
		return "", false
	}
	for _, rawLine := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(rawLine))
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		if len(hash) != 64 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if name == target {
			return hash, true
		}
	}
	return "", false
}

func (m *Manager) resolveUpdateRepo() string {
	if r := strings.TrimSpace(m.updateRepo); r != "" {
		return r
	}
	return defaultUpdateRepo
}

func (m *Manager) resolveDownloadBase() string {
	if b := strings.TrimRight(strings.TrimSpace(m.downloadBase), "/"); b != "" {
		return b
	}
	return fmt.Sprintf("https://github.com/%s/releases/download", m.resolveUpdateRepo())
}

func (m *Manager) detectAppApplyCapability() (supported bool, arch string, canApply bool, reason string, exePath string) {
	arch = strings.TrimSpace(m.goarch)
	osName := strings.TrimSpace(m.goos)
	supported = osName == "linux" && (arch == "amd64" || arch == "arm64")
	if !supported {
		return false, arch, false, "이 OS/아키텍처에서는 자동 바이너리 교체를 지원하지 않습니다.", ""
	}
	if m.exePathFn == nil {
		return true, arch, false, "실행 파일 경로를 확인할 수 없습니다.", ""
	}
	p, err := m.exePathFn()
	if err != nil || strings.TrimSpace(p) == "" {
		return true, arch, false, "실행 파일 경로를 확인할 수 없습니다.", ""
	}
	if strings.Contains(p, "go-build") {
		return true, arch, false, "개발 실행(go run) 환경에서는 자동 바이너리 교체를 지원하지 않습니다.", p
	}
	dir := filepath.Dir(p)
	probe, err := os.CreateTemp(dir, ".music-dashboard-writecheck-*")
	if err != nil {
		return true, arch, false, "실행 파일 디렉터리에 쓰기 권한이 없습니다. install.sh로 수동 업데이트해 주세요.", p
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)
	return true, arch, true, "", p
}

// CheckAppUpdate returns current vs. latest GitHub Release info, using a 15-minute cache for successes.
func (m *Manager) CheckAppUpdate(ctx context.Context, force bool) AppUpdateInfo {
	repo := m.resolveUpdateRepo()
	if m.cfg.MockMode {
		return AppUpdateInfo{
			CurrentVersion:  config.AppVersion,
			LatestVersion:   "2.5.0",
			LatestTag:       "v2.5.0",
			UpdateAvailable: true,
			Supported:       true,
			Arch:            "arm64",
			CanApply:        true,
			ReleaseURL:      fmt.Sprintf("https://github.com/%s/releases/tag/v2.5.0", repo),
			ReleaseNotes:    "Mock 릴리즈 노트: GitHub Releases 자동 업데이트 테스트",
			CheckedAt:       time.Now().Unix(),
			Repo:            repo,
		}
	}

	m.appUpdateMu.Lock()
	if !force && m.appUpdateCache != nil && time.Since(m.appUpdateCachedAt) < appUpdateCacheTTL {
		cached := *m.appUpdateCache
		m.appUpdateMu.Unlock()
		return cached
	}
	m.appUpdateMu.Unlock()

	supported, arch, canApply, reason, _ := m.detectAppApplyCapability()
	info := AppUpdateInfo{
		CurrentVersion:  config.AppVersion,
		Supported:       supported,
		Arch:            arch,
		CanApply:        canApply,
		CantApplyReason: reason,
		CheckedAt:       time.Now().Unix(),
		Repo:            repo,
	}

	apiBase := strings.TrimRight(strings.TrimSpace(m.githubAPIBase), "/")
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	url := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		info.Error = "업데이트 확인 요청을 생성할 수 없습니다: " + err.Error()
		return info
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "music-dashboard/"+config.AppVersion)

	client := m.apiHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		info.Error = "GitHub Releases에 연결할 수 없습니다 (오프라인 또는 네트워크 오류)."
		return info
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		info.Error = "아직 게시된 GitHub 릴리즈가 없습니다."
		return info
	}
	if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		info.Error = "GitHub API 요청 한도를 초과했습니다. 잠시 후 다시 시도해 주세요."
		return info
	}
	if resp.StatusCode != http.StatusOK {
		info.Error = fmt.Sprintf("GitHub Releases API 응답 오류 (HTTP %d)", resp.StatusCode)
		return info
	}

	var payload githubReleasePayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		info.Error = "GitHub Releases 응답을 해석할 수 없습니다."
		return info
	}

	tag := strings.TrimSpace(payload.TagName)
	if !releaseTagRegex.MatchString(tag) {
		info.Error = "릴리즈 태그 형식이 올바르지 않습니다: " + tag
		return info
	}
	latestVer := strings.TrimPrefix(tag, "v")
	if _, _, ok := normalizeSemver(latestVer); !ok {
		info.Error = "릴리즈 버전 형식이 올바르지 않습니다: " + tag
		return info
	}

	info.LatestTag = tag
	info.LatestVersion = latestVer
	info.ReleaseURL = strings.TrimSpace(payload.HTMLURL)
	info.ReleaseNotes = truncateRunes(strings.TrimSpace(payload.Body), maxReleaseNotesRune)
	info.PublishedAt = strings.TrimSpace(payload.PublishedAt)
	info.UpdateAvailable = compareSemver(latestVer, config.AppVersion) > 0

	m.appUpdateMu.Lock()
	copyInfo := info
	m.appUpdateCache = &copyInfo
	m.appUpdateCachedAt = time.Now()
	m.appUpdateMu.Unlock()

	return info
}

func (m *Manager) getAppUpdateJob() AppUpdateJobStatus {
	m.appUpdateMu.Lock()
	defer m.appUpdateMu.Unlock()
	if m.appUpdateJob.State == "" {
		return AppUpdateJobStatus{State: "idle"}
	}
	job := m.appUpdateJob
	if len(m.appUpdateJob.Logs) > 0 {
		job.Logs = append([]string(nil), m.appUpdateJob.Logs...)
	}
	return job
}

func (m *Manager) updateAppJob(state, curVer, targetVer, msg string, restarting bool, logLine string) AppUpdateJobStatus {
	m.appUpdateMu.Lock()
	defer m.appUpdateMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339)
	m.appUpdateJob.State = state
	if curVer != "" {
		m.appUpdateJob.CurrentVersion = curVer
	}
	if targetVer != "" {
		m.appUpdateJob.TargetVersion = targetVer
	}
	m.appUpdateJob.Message = msg
	m.appUpdateJob.Restarting = restarting
	m.appUpdateJob.UpdatedAt = now
	if logLine != "" {
		entry := fmt.Sprintf("[%s] %s", now, logLine)
		m.appUpdateJob.Logs = append(m.appUpdateJob.Logs, entry)
		if len(m.appUpdateJob.Logs) > maxAppUpdateLogs {
			m.appUpdateJob.Logs = append([]string(nil), m.appUpdateJob.Logs[len(m.appUpdateJob.Logs)-maxAppUpdateLogs:]...)
		}
	}
	job := m.appUpdateJob
	if len(m.appUpdateJob.Logs) > 0 {
		job.Logs = append([]string(nil), m.appUpdateJob.Logs...)
	}
	return job
}

func (m *Manager) handleAppUpdateStatus(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh")
	force := refresh == "1" || strings.EqualFold(refresh, "true")
	info := m.CheckAppUpdate(r.Context(), force)
	job := m.getAppUpdateJob()
	platform.WriteJSON(w, http.StatusOK, AppUpdateResponse{
		Info: info,
		Job:  job,
	})
}

func (m *Manager) handleAppUpdateApply(w http.ResponseWriter, _ *http.Request) {
	if m.cfg.MockMode {
		m.appUpdateMu.Lock()
		m.appUpdateJob = AppUpdateJobStatus{
			State:          "completed",
			CurrentVersion: "2.5.0",
			TargetVersion:  "2.5.0",
			Message:        "Mock 모드: v2.5.0 업데이트가 완료되었습니다.",
			Restarting:     false,
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
			Logs: []string{
				"[mock] SHA-256 무결성 검증 통과",
				"[mock] 실행 파일 교체 완료",
			},
		}
		job := m.appUpdateJob
		job.Logs = append([]string(nil), m.appUpdateJob.Logs...)
		m.appUpdateMu.Unlock()
		platform.WriteJSON(w, http.StatusOK, job)
		return
	}

	if !m.appApplyMu.TryLock() {
		platform.WriteError(w, platform.ErrConflict("이미 프로그램 업데이트가 진행 중입니다."))
		return
	}

	supported, _, canApply, reason, exePath := m.detectAppApplyCapability()
	if !supported || !canApply || exePath == "" {
		m.appApplyMu.Unlock()
		if reason == "" {
			reason = "현재 환경에서는 자동 바이너리 교체를 사용할 수 없습니다."
		}
		platform.WriteError(w, platform.ErrBadRequest(reason))
		return
	}

	m.appUpdateMu.Lock()
	m.appUpdateCache = nil
	m.appUpdateJob = AppUpdateJobStatus{
		State:          "running",
		CurrentVersion: config.AppVersion,
		Message:        "최신 릴리즈 정보를 확인하는 중...",
		Restarting:     false,
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		Logs:           []string{fmt.Sprintf("[%s] 프로그램 업데이트 시작 (현재 버전: v%s)", time.Now().UTC().Format(time.RFC3339), config.AppVersion)},
	}
	job := m.appUpdateJob
	job.Logs = append([]string(nil), m.appUpdateJob.Logs...)
	m.appUpdateMu.Unlock()

	go m.runAppSelfUpdate(exePath)

	platform.WriteJSON(w, http.StatusOK, job)
}

func (m *Manager) runAppSelfUpdate(exePath string) {
	defer m.appApplyMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	info := m.CheckAppUpdate(ctx, true)
	if info.Error != "" {
		m.updateAppJob("failed", config.AppVersion, "", info.Error, false, "릴리즈 확인 실패: "+info.Error)
		return
	}
	if !info.UpdateAvailable || compareSemver(info.LatestVersion, config.AppVersion) <= 0 {
		msg := fmt.Sprintf("이미 최신 버전(v%s)입니다.", config.AppVersion)
		m.updateAppJob("up_to_date", config.AppVersion, info.LatestVersion, msg, false, msg)
		return
	}

	tag := info.LatestTag
	targetVer := info.LatestVersion
	assetName := fmt.Sprintf("music-dashboard-linux-%s", m.goarch)
	dlBase := m.resolveDownloadBase()

	client := m.downloadHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 180 * time.Second}
	}

	// 1. Download SHA256SUMS.txt
	sumsURL := fmt.Sprintf("%s/%s/SHA256SUMS.txt", dlBase, tag)
	m.updateAppJob("running", config.AppVersion, targetVer, "SHA256SUMS.txt 다운로드 중...", false, "체크섬 다운로드: "+sumsURL)

	sumsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		m.updateAppJob("failed", config.AppVersion, targetVer, "체크섬 요청 생성 실패: "+err.Error(), false, err.Error())
		return
	}
	sumsReq.Header.Set("User-Agent", "music-dashboard/"+config.AppVersion)

	sumsResp, err := client.Do(sumsReq)
	if err != nil {
		msg := "SHA256SUMS.txt 다운로드에 실패했습니다: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	sumsRaw, readErr := io.ReadAll(io.LimitReader(sumsResp.Body, maxSHA256SumsBytes))
	_ = sumsResp.Body.Close()
	if sumsResp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("SHA256SUMS.txt 다운로드 실패 (HTTP %d)", sumsResp.StatusCode)
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if readErr != nil {
		msg := "SHA256SUMS.txt 읽기 실패: " + readErr.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}

	expectedHash, ok := parseSHA256Sums(string(sumsRaw), assetName)
	if !ok {
		msg := fmt.Sprintf("SHA256SUMS.txt에서 %s 해시를 찾을 수 없습니다.", assetName)
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}

	// 2. Download binary into temp file in the same directory as exePath
	binURL := fmt.Sprintf("%s/%s/%s", dlBase, tag, assetName)
	m.updateAppJob("running", config.AppVersion, targetVer, fmt.Sprintf("%s 다운로드 중...", assetName), false, "바이너리 다운로드: "+binURL)

	dir := filepath.Dir(exePath)
	tmpFile, err := os.CreateTemp(dir, ".music-dashboard.update.*")
	if err != nil {
		msg := "임시 파일 생성 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	tmpPath := tmpFile.Name()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	binReq, err := http.NewRequestWithContext(ctx, http.MethodGet, binURL, nil)
	if err != nil {
		msg := "바이너리 요청 생성 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	binReq.Header.Set("User-Agent", "music-dashboard/"+config.AppVersion)

	binResp, err := client.Do(binReq)
	if err != nil {
		msg := "바이너리 다운로드에 실패했습니다: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if binResp.StatusCode != http.StatusOK {
		_ = binResp.Body.Close()
		msg := fmt.Sprintf("바이너리 다운로드 실패 (HTTP %d)", binResp.StatusCode)
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(binResp.Body, maxBinaryBytes+1))
	_ = binResp.Body.Close()
	if copyErr != nil {
		msg := "바이너리 저장 중 오류가 발생했습니다: " + copyErr.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if written == 0 {
		msg := "다운로드된 바이너리 파일이 비어 있습니다."
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if written > maxBinaryBytes {
		msg := "다운로드된 바이너리 파일 크기가 허용 한도를 초과했습니다."
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if actualHash != expectedHash {
		msg := fmt.Sprintf("SHA-256 무결성 검증 실패 (%s)", assetName)
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, fmt.Sprintf("해시 불일치: 기대=%s, 실제=%s", expectedHash, actualHash))
		return
	}
	m.updateAppJob("running", config.AppVersion, targetVer, "실행 파일 교체 중...", false, "SHA-256 무결성 검증 통과: "+assetName)

	if err := tmpFile.Sync(); err != nil {
		msg := "임시 파일 동기화 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if err := tmpFile.Close(); err != nil {
		msg := "임시 파일 닫기 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		msg := "실행 권한 설정 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	if err := os.Rename(tmpPath, exePath); err != nil {
		msg := "실행 파일 원자적 교체 실패: " + err.Error()
		m.updateAppJob("failed", config.AppVersion, targetVer, msg, false, msg)
		return
	}
	keepTmp = true

	// 3. Restart OpenRC user service if active
	isActiveRes := m.runner.Run(ctx, []string{"rc-service", "--user", "music-dashboard", "status"}, platform.CmdOptions{Timeout: 5 * time.Second})
	if isActiveRes.Code == 0 {
		m.updateAppJob(
			"restarting",
			targetVer,
			targetVer,
			fmt.Sprintf("v%s 바이너리 교체 완료. 서비스를 재시작합니다...", targetVer),
			true,
			"실행 파일 교체 완료 — music-dashboard 서비스 재시작 요청",
		)
		if m.restartDelay > 0 {
			time.Sleep(m.restartDelay)
		}
		rstRes := m.runner.Run(ctx, []string{"rc-service", "--user", "music-dashboard", "restart"}, platform.CmdOptions{Timeout: 10 * time.Second, Detached: true})
		if rstRes.Code != 0 {
			errMsg := strings.TrimSpace(rstRes.Stderr)
			if errMsg == "" {
				errMsg = fmt.Sprintf("exit code %d", rstRes.Code)
			}
			m.logger.Warn("failed to restart music-dashboard OpenRC user service after self-update", "error", errMsg)
			m.updateAppJob(
				"completed",
				targetVer,
				targetVer,
				fmt.Sprintf("v%s 바이너리 교체는 완료되었으나 자동 재시작에 실패했습니다. 수동으로 서비스를 재시작해 주세요.", targetVer),
				false,
				"자동 재시작 실패: "+errMsg,
			)
		}
		return
	}

	m.updateAppJob(
		"completed",
		targetVer,
		targetVer,
		fmt.Sprintf("v%s 바이너리 교체가 완료되었습니다. 프로세스를 재시작하면 새 버전이 적용됩니다.", targetVer),
		false,
		"실행 파일 교체 완료 (수동 재시작 필요)",
	)
}

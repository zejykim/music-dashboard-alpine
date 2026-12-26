package youtube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const DefaultMPVSocket = "/tmp/mpv-youtube.sock"

var youtubeIDRegex = regexp.MustCompile(`^[a-zA-Z0-9_-]{11}$`)

// AudioCoordinator decouples youtube from internal/audio to avoid import cycles.
type AudioCoordinator interface {
	IsAutoSwitchEnabled() bool
	GetActiveSourceForSwitch(ctx context.Context, exclude string) string
	IsSourceStillActive(ctx context.Context, sourceID string, freshAudible bool) bool
	SuspendLineInForDigital(ctx context.Context, waitIdle bool) bool
	IsMPVMuted() bool
	IsSourceFading(sourceKey string) bool
	SetCurrentCrossfadeTarget(target string)
	StartCrossfadeSwitch(ctx context.Context, oldSource, newSource string, fadeInNew bool, newTargetVol int)
	StopPlayer(ctx context.Context, sourceID string)
}

type YouTubeTrack struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Uploader       string `json:"uploader"`
	Thumbnail      string `json:"thumbnail"`
	Duration       int    `json:"duration"`
	DurationString string `json:"duration_string"`
	URL            string `json:"url"`
}

type HistoryEntry struct {
	YouTubeTrack
	PlayedAt int64 `json:"played_at,omitempty"`
	AddedAt  int64 `json:"added_at,omitempty"`
}

type HistoryData struct {
	Recent    []HistoryEntry `json:"recent"`
	Favorites []HistoryEntry `json:"favorites"`
}

type YouTubeSearchResult struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Uploader       string `json:"uploader"`
	Duration       int    `json:"duration"`
	DurationString string `json:"duration_string"`
	Thumbnail      string `json:"thumbnail"`
	URL            string `json:"url"`
}

type YouTubeStatus struct {
	IsPlaying     bool          `json:"is_playing"`
	IsPaused      bool          `json:"is_paused"`
	IsLoading     bool          `json:"is_loading"`
	LoadingTitle  string        `json:"loading_title"`
	Track         *YouTubeTrack `json:"track"`
	Position      float64       `json:"position"`
	Duration      float64       `json:"duration"`
	Volume        int           `json:"volume"`
	EngineVersion string        `json:"engine_version"`
}

// Manager manages yt-dlp search/extraction, history, and mpv playback.
type Manager struct {
	cfg         config.Config
	runner      platform.CmdRunner
	ipc         *platform.MpvIPC
	historyFile string
	logger      *slog.Logger

	playMu sync.Mutex

	mu            sync.Mutex
	verMu         sync.Mutex
	historyMu     sync.Mutex
	audio         AudioCoordinator
	currentTrack  *YouTubeTrack
	lastPlayedAt  int64
	proc          *exec.Cmd
	procWait      chan error
	isPaused      bool
	isLoading     bool
	loadingTitle  string
	volume        int
	cachedVersion string
	lastVerCheck  time.Time
	lastVerFail   time.Time
}

// NewManager constructs a youtube Manager.
func NewManager(cfg config.Config, runner platform.CmdRunner, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:         cfg,
		runner:      runner,
		ipc:         platform.NewMpvIPC(DefaultMPVSocket, cfg.MockMode),
		historyFile: filepath.Join(cfg.DataDir, "youtube_history.json"),
		logger:      logger,
		volume:      100,
	}
}

// SetAudioCoordinator attaches an AudioCoordinator after construction.
func (m *Manager) SetAudioCoordinator(ac AudioCoordinator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audio = ac
}

func (m *Manager) coordinator() AudioCoordinator {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.audio
}

// RegisterRoutes mounts all 12 /api/youtube endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/youtube/status", m.handleStatus)
	mux.HandleFunc("POST /api/youtube/search", m.handleSearch)
	mux.HandleFunc("POST /api/youtube/play", m.handlePlay)
	mux.HandleFunc("POST /api/youtube/pause", m.handlePause)
	mux.HandleFunc("POST /api/youtube/stop", m.handleStop)
	mux.HandleFunc("POST /api/youtube/seek", m.handleSeek)
	mux.HandleFunc("POST /api/youtube/volume", m.handleVolume)
	mux.HandleFunc("GET /api/youtube/history", m.handleHistory)
	mux.HandleFunc("POST /api/youtube/favorites", m.handleFavorites)
	mux.HandleFunc("DELETE /api/youtube/history", m.handleClearHistory)
	mux.HandleFunc("GET /api/youtube/engine", m.handleEngineInfo)
	mux.HandleFunc("POST /api/youtube/engine/update", m.handleEngineUpdate)
}

// GetYtDlpBin resolves the yt-dlp binary path according to the Go migration spec.
func (m *Manager) GetYtDlpBin() string {
	binName := "yt-dlp"
	if runtime.GOOS == "windows" {
		binName = "yt-dlp.exe"
	}

	candidates := []string{}
	if envBin := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_YTDLP_BIN")); envBin != "" {
		candidates = append(candidates, envBin)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", binName))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), binName))
	}
	candidates = append(candidates, "/usr/local/bin/yt-dlp", "/usr/bin/yt-dlp")

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			if runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0 {
				return c
			}
		}
	}
	if p, err := exec.LookPath(binName); err == nil {
		return p
	}
	return binName
}

func (m *Manager) getEngineVersion(_ context.Context) string {
	m.mu.Lock()
	if m.cachedVersion != "" && time.Since(m.lastVerCheck) < 600*time.Second {
		v := m.cachedVersion
		m.mu.Unlock()
		return v
	}
	if !m.lastVerFail.IsZero() && time.Since(m.lastVerFail) < 60*time.Second {
		m.mu.Unlock()
		return "알 수 없음"
	}
	m.mu.Unlock()

	m.verMu.Lock()
	defer m.verMu.Unlock()

	m.mu.Lock()
	if m.cachedVersion != "" && time.Since(m.lastVerCheck) < 600*time.Second {
		v := m.cachedVersion
		m.mu.Unlock()
		return v
	}
	if !m.lastVerFail.IsZero() && time.Since(m.lastVerFail) < 60*time.Second {
		m.mu.Unlock()
		return "알 수 없음"
	}
	m.mu.Unlock()

	// Decouple from HTTP request ctx so client disconnects never SIGKILL yt-dlp mid-run.
	res := m.runner.Run(context.Background(), []string{m.GetYtDlpBin(), "--version"}, platform.CmdOptions{Timeout: 20 * time.Second})
	if res.Code == 0 && strings.TrimSpace(res.Stdout) != "" {
		ver := strings.TrimSpace(res.Stdout)
		m.mu.Lock()
		m.cachedVersion = ver
		m.lastVerCheck = time.Now()
		m.lastVerFail = time.Time{}
		m.mu.Unlock()
		return ver
	}
	m.mu.Lock()
	m.lastVerFail = time.Now()
	m.mu.Unlock()
	return "알 수 없음"
}

func (m *Manager) upgradeEngine(ctx context.Context) (bool, string) {
	bin := m.GetYtDlpBin()
	res := m.runner.Run(ctx, []string{bin, "-U"}, platform.CmdOptions{Timeout: 120 * time.Second})
	if res.Code == 0 {
		m.mu.Lock()
		m.cachedVersion = ""
		m.lastVerFail = time.Time{}
		m.mu.Unlock()
		ver := m.getEngineVersion(ctx)
		return true, fmt.Sprintf("yt-dlp 엔진이 성공적으로 최신 버전(%s)으로 업데이트되었습니다.", ver)
	}
	errDetail := res.Stderr
	if errDetail == "" {
		errDetail = res.Stdout
	}
	return false, fmt.Sprintf("엔진 업데이트 실패: %s", errDetail)
}

func (m *Manager) loadHistory() HistoryData {
	m.historyMu.Lock()
	defer m.historyMu.Unlock()
	return m.loadHistoryLocked()
}

func (m *Manager) loadHistoryLocked() HistoryData {
	data := HistoryData{
		Recent:    []HistoryEntry{},
		Favorites: []HistoryEntry{},
	}
	raw, err := os.ReadFile(m.historyFile)
	if err != nil {
		_ = m.saveHistoryLocked(data)
		return data
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return HistoryData{Recent: []HistoryEntry{}, Favorites: []HistoryEntry{}}
	}
	if data.Recent == nil {
		data.Recent = []HistoryEntry{}
	}
	if data.Favorites == nil {
		data.Favorites = []HistoryEntry{}
	}
	return data
}

func (m *Manager) saveHistoryLocked(data HistoryData) error {
	if data.Recent == nil {
		data.Recent = []HistoryEntry{}
	}
	if data.Favorites == nil {
		data.Favorites = []HistoryEntry{}
	}
	return platform.WriteJSONAtomic(m.historyFile, data, 0o644)
}

func (m *Manager) addRecentTrack(track YouTubeTrack) {
	m.historyMu.Lock()
	defer m.historyMu.Unlock()

	data := m.loadHistoryLocked()
	filtered := make([]HistoryEntry, 0, len(data.Recent)+1)
	filtered = append(filtered, HistoryEntry{
		YouTubeTrack: track,
		PlayedAt:     time.Now().Unix(),
	})
	for _, item := range data.Recent {
		if item.ID != track.ID {
			filtered = append(filtered, item)
		}
		if len(filtered) >= 30 {
			break
		}
	}
	data.Recent = filtered
	_ = m.saveHistoryLocked(data)
}

func (m *Manager) isRunningLocked() bool {
	if m.cfg.MockMode {
		return m.currentTrack != nil
	}
	if m.proc == nil {
		return false
	}
	select {
	case <-m.procWait:
		m.proc = nil
		m.procWait = nil
		return false
	default:
		return true
	}
}

func (m *Manager) IsPlaying() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isRunningLocked()
}

func (m *Manager) IsPaused() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isRunningLocked() && m.isPaused
}

func (m *Manager) IsLoading() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isLoading, m.loadingTitle
}

func (m *Manager) CurrentTitle() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.isRunningLocked() || m.currentTrack == nil {
		return ""
	}
	return m.currentTrack.Title
}

func (m *Manager) LastPlayedAt() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastPlayedAt
}

func (m *Manager) LatestRecentURL() string {
	h := m.loadHistory()
	if len(h.Recent) > 0 {
		return h.Recent[0].URL
	}
	return ""
}

func (m *Manager) LatestRecentTitle() string {
	h := m.loadHistory()
	if len(h.Recent) > 0 {
		return h.Recent[0].Title
	}
	return ""
}

func (m *Manager) Volume() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.volume
}

func (m *Manager) SetVolumeProperty(ctx context.Context, vol int) {
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	m.mu.Lock()
	m.volume = vol
	m.mu.Unlock()
	_ = m.ipc.SetProperty(ctx, "volume", vol)
}

// SetLiveVolume adjusts the active mpv IPC volume without mutating m.volume.
func (m *Manager) SetLiveVolume(ctx context.Context, vol int) {
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	_ = m.ipc.SetProperty(ctx, "volume", vol)
}

func (m *Manager) SetMuteProperty(ctx context.Context, muted bool) {
	_ = m.ipc.SetProperty(ctx, "mute", muted)
}

// Stop terminates YouTube mpv playback and cleans its IPC socket.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	proc := m.proc
	waitCh := m.procWait
	m.proc = nil
	m.procWait = nil
	m.currentTrack = nil
	m.isPaused = false
	m.mu.Unlock()

	if !m.cfg.MockMode {
		m.ipc.StopProcess(ctx, proc, waitCh, m.runner, "mpv.*mpv-youtube")
	}
}

// GetStatus returns YouTubeStatus including live mpv IPC playback properties.
func (m *Manager) GetStatus(ctx context.Context) YouTubeStatus {
	m.mu.Lock()
	running := m.isRunningLocked()
	if !running {
		m.currentTrack = nil
		m.isPaused = false
	}
	var trackCopy *YouTubeTrack
	if m.currentTrack != nil {
		cp := *m.currentTrack
		trackCopy = &cp
	}
	isPaused := m.isPaused
	isLoading := m.isLoading
	loadingTitle := m.loadingTitle
	vol := m.volume
	m.mu.Unlock()

	ver := m.getEngineVersion(ctx)
	if !running {
		return YouTubeStatus{
			IsPlaying:     false,
			IsPaused:      false,
			IsLoading:     isLoading,
			LoadingTitle:  loadingTitle,
			Track:         nil,
			Position:      0,
			Duration:      0,
			Volume:        vol,
			EngineVersion: ver,
		}
	}

	var pos, dur float64
	if trackCopy != nil {
		dur = float64(trackCopy.Duration)
	}
	if !m.cfg.MockMode {
		if v, err := m.ipc.GetProperty(ctx, "time-pos"); err == nil {
			if f, ok := asFloat(v); ok {
				pos = f
			}
		}
		if v, err := m.ipc.GetProperty(ctx, "duration"); err == nil {
			if f, ok := asFloat(v); ok && f > 0 {
				dur = f
			}
		}
		if v, err := m.ipc.GetProperty(ctx, "pause"); err == nil {
			if b, ok := v.(bool); ok {
				isPaused = b
			}
		}
		ac := m.coordinator()
		fading := ac != nil && ac.IsSourceFading("youtube")
		if !fading {
			if v, err := m.ipc.GetProperty(ctx, "volume"); err == nil {
				if f, ok := asFloat(v); ok {
					vol = int(f)
				}
			}
		}
		m.mu.Lock()
		m.isPaused = isPaused
		if !fading {
			m.volume = vol
		}
		m.mu.Unlock()
	}

	return YouTubeStatus{
		IsPlaying:     true,
		IsPaused:      isPaused,
		IsLoading:     isLoading,
		LoadingTitle:  loadingTitle,
		Track:         trackCopy,
		Position:      pos,
		Duration:      dur,
		Volume:        vol,
		EngineVersion: ver,
	}
}

// Search searches YouTube via yt-dlp flat-playlist tab-delimited output.
func (m *Manager) Search(ctx context.Context, query string, limit int) ([]YouTubeSearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return []YouTubeSearchResult{}, nil
	}
	if limit < 1 {
		limit = 1
	} else if limit > 12 {
		limit = 12
	}

	fetchLimit := limit + 4
	searchTarget := fmt.Sprintf("ytsearch%d:%s", fetchLimit, q)
	limitArg := "--flat-playlist"
	if strings.Contains(q, "youtube.com") || strings.Contains(q, "youtu.be") {
		searchTarget = q
		limitArg = "--no-playlist"
	}

	args := []string{
		m.GetYtDlpBin(),
		limitArg,
		"--print",
		"%(id)s\t%(title)s\t%(uploader)s\t%(duration_string)s\t%(duration)s",
		searchTarget,
	}
	res := m.runner.Run(ctx, args, platform.CmdOptions{Timeout: 30 * time.Second})
	if res.Code != 0 {
		m.logger.Warn("youtube search failed", "code", res.Code, "stderr", strings.TrimSpace(res.Stderr))
		if isTimeoutResult(ctx, res) {
			return nil, &platform.AppError{
				Status: http.StatusGatewayTimeout,
				Code:   "youtube_search_timeout",
				Detail: "유튜브 검색 시간이 초과되었습니다. 잠시 후 다시 시도해주세요.",
			}
		}
		errMsg := strings.TrimSpace(res.Stderr)
		if errMsg == "" {
			errMsg = "응답 없음"
		}
		return nil, &platform.AppError{
			Status: http.StatusBadGateway,
			Code:   "youtube_search_failed",
			Detail: fmt.Sprintf("유튜브 검색에 실패했습니다: %s", errMsg),
		}
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return []YouTubeSearchResult{}, nil
	}

	results := []YouTubeSearchResult{}
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		vidID := strings.TrimSpace(parts[0])
		if !youtubeIDRegex.MatchString(vidID) {
			continue
		}
		title := strings.TrimSpace(parts[1])
		uploader := "YouTube"
		if len(parts) > 2 && strings.TrimSpace(parts[2]) != "" && strings.TrimSpace(parts[2]) != "NA" {
			uploader = strings.TrimSpace(parts[2])
		}
		durStr := "00:00"
		if len(parts) > 3 && strings.TrimSpace(parts[3]) != "" && strings.TrimSpace(parts[3]) != "NA" {
			durStr = strings.TrimSpace(parts[3])
		}
		durSec := parseDurationString(durStr)
		if len(parts) > 4 {
			if n, err := strconv.Atoi(strings.TrimSpace(parts[4])); err == nil {
				durSec = n
			}
		}
		results = append(results, YouTubeSearchResult{
			ID:             vidID,
			Title:          title,
			Uploader:       uploader,
			Duration:       durSec,
			DurationString: durStr,
			Thumbnail:      fmt.Sprintf("https://i.ytimg.com/vi/%s/mqdefault.jpg", vidID),
			URL:            fmt.Sprintf("https://www.youtube.com/watch?v=%s", vidID),
		})
		if len(results) >= limit {
			break
		}
	}
	return results, nil
}

type ytdlpInfo struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Uploader   string      `json:"uploader"`
	Channel    string      `json:"channel"`
	Duration   float64     `json:"duration"`
	Thumbnail  string      `json:"thumbnail"`
	URL        string      `json:"url"`
	WebpageURL string      `json:"webpage_url"`
	Entries    []ytdlpInfo `json:"entries"`
}

// Play extracts audio stream URL via yt-dlp (retrying once after yt-dlp -U) and launches mpv.
func (m *Manager) Play(ctx context.Context, rawQuery, reqTitle string) (map[string]any, error) {
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return nil, platform.ErrBadRequest("유튜브 링크 또는 검색어를 입력해주세요.")
	}
	if !m.playMu.TryLock() {
		return nil, platform.ErrTooManyRequests("현재 다른 유튜브 음원을 로딩 중입니다. 잠시만 기다려주세요.")
	}
	defer m.playMu.Unlock()

	lt := strings.TrimSpace(reqTitle)
	if lt == "" {
		lt = q
	}
	m.mu.Lock()
	m.isLoading = true
	m.loadingTitle = lt
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.isLoading = false
		m.loadingTitle = ""
		m.mu.Unlock()
	}()

	ac := m.coordinator()
	autoSwitch := ac != nil && ac.IsAutoSwitchEnabled()
	crossfadeFrom := ""
	if autoSwitch {
		crossfadeFrom = ac.GetActiveSourceForSwitch(ctx, "youtube")
	}

	if ac != nil {
		if crossfadeFrom != "radio" {
			ac.StopPlayer(ctx, "radio")
		}
		if crossfadeFrom != "local" {
			ac.StopPlayer(ctx, "local")
		}
	}
	m.Stop(ctx)

	target := fmt.Sprintf("ytsearch1:%s", q)
	if strings.Contains(q, "youtube.com") || strings.Contains(q, "youtu.be") {
		target = q
	} else if youtubeIDRegex.MatchString(q) {
		target = fmt.Sprintf("https://www.youtube.com/watch?v=%s", q)
	}

	info, err := m.extractStreamWithRetry(ctx, target, 0)
	if err != nil {
		return nil, err
	}
	if len(info.Entries) > 0 {
		info = info.Entries[0]
	}

	title := info.Title
	if title == "" {
		title = "YouTube Audio"
	}
	uploader := info.Uploader
	if uploader == "" {
		uploader = info.Channel
	}
	if uploader == "" {
		uploader = "YouTube"
	}
	dur := int(info.Duration)
	thumb := info.Thumbnail
	if thumb == "" && info.ID != "" {
		thumb = fmt.Sprintf("https://i.ytimg.com/vi/%s/mqdefault.jpg", info.ID)
	}
	streamURL := info.URL
	if streamURL == "" {
		streamURL = target
	}
	webpageURL := info.WebpageURL
	if webpageURL == "" && info.ID != "" {
		webpageURL = fmt.Sprintf("https://www.youtube.com/watch?v=%s", info.ID)
	}

	track := YouTubeTrack{
		ID:             info.ID,
		Title:          title,
		Uploader:       uploader,
		Thumbnail:      thumb,
		Duration:       dur,
		DurationString: formatSeconds(dur),
		URL:            webpageURL,
	}

	if m.cfg.MockMode {
		m.mu.Lock()
		m.currentTrack = &track
		m.lastPlayedAt = time.Now().Unix()
		m.isPaused = false
		m.mu.Unlock()
		m.addRecentTrack(track)
		return map[string]any{
			"status":  "ok",
			"message": fmt.Sprintf("%s 재생 시작 (Windows mock)", title),
			"track":   track,
		}, nil
	}

	m.Stop(ctx)

	if autoSwitch && crossfadeFrom != "" && ac != nil {
		if !ac.IsSourceStillActive(ctx, crossfadeFrom, false) {
			crossfadeFrom = ""
		}
	}
	if crossfadeFrom != "linein" && ac != nil {
		ac.SuspendLineInForDigital(ctx, true)
	}

	mpvMuted := false
	if ac != nil {
		mpvMuted = ac.IsMPVMuted()
	}

	if crossfadeFrom != "" && ac != nil {
		ac.SetCurrentCrossfadeTarget("youtube")
	}

	m.mu.Lock()
	targetVol := m.volume
	m.mu.Unlock()
	initialVol := targetVol
	if crossfadeFrom != "" {
		initialVol = 0
	}

	mpvArgs := []string{
		"--no-video",
		"--idle=no",
		"--really-quiet",
		fmt.Sprintf("--volume=%d", initialVol),
		fmt.Sprintf("--input-ipc-server=%s", DefaultMPVSocket),
		fmt.Sprintf("--title=mpv-youtube - %s", title),
	}
	if mpvMuted {
		mpvArgs = append(mpvArgs, "--mute=yes")
	}
	mpvArgs = append(mpvArgs, streamURL)

	cmd := exec.Command("mpv", mpvArgs...)
	if err := cmd.Start(); err != nil {
		if crossfadeFrom != "" && ac != nil {
			ac.SetCurrentCrossfadeTarget("")
		}
		m.Stop(ctx)
		return nil, platform.ErrInternal(fmt.Sprintf("유튜브 재생 실패: %v", err))
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
		close(waitCh)
	}()

	m.mu.Lock()
	m.proc = cmd
	m.procWait = waitCh
	m.currentTrack = &track
	m.lastPlayedAt = time.Now().Unix()
	m.isPaused = false
	m.mu.Unlock()

	timer := time.NewTimer(500 * time.Millisecond)
	select {
	case <-ctx.Done():
		timer.Stop()
		m.Stop(context.Background())
		return nil, ctx.Err()
	case <-waitCh:
		timer.Stop()
		if crossfadeFrom != "" && ac != nil {
			ac.SetCurrentCrossfadeTarget("")
		}
		m.Stop(context.Background())
		return nil, platform.ErrInternal("오디오 재생 엔진 구동에 실패했습니다.")
	case <-timer.C:
	}

	if crossfadeFrom != "" && ac != nil {
		ac.StartCrossfadeSwitch(ctx, crossfadeFrom, "youtube", true, targetVol)
	}
	m.addRecentTrack(track)

	return map[string]any{
		"status":  "ok",
		"message": fmt.Sprintf("'%s' 재생을 시작합니다.", title),
		"track":   track,
	}, nil
}

func isTimeoutResult(ctx context.Context, res platform.CmdResult) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || strings.Contains(res.Stderr, "Timeout")
}

func (m *Manager) extractStreamWithRetry(ctx context.Context, target string, retry int) (ytdlpInfo, error) {
	args := []string{
		m.GetYtDlpBin(),
		"--dump-single-json",
		"--no-playlist",
		"-f",
		"bestaudio/ba",
		target,
	}
	res := m.runner.Run(ctx, args, platform.CmdOptions{Timeout: 40 * time.Second})
	if res.Code != 0 || strings.TrimSpace(res.Stdout) == "" {
		if isTimeoutResult(ctx, res) {
			return ytdlpInfo{}, &platform.AppError{
				Status: http.StatusGatewayTimeout,
				Code:   "youtube_extract_timeout",
				Detail: "유튜브 오디오 스트림 추출 시간이 초과되었습니다. 잠시 후 다시 시도해주세요.",
			}
		}
		if retry == 0 {
			if ok, _ := m.upgradeEngine(ctx); ok {
				return m.extractStreamWithRetry(ctx, target, 1)
			}
		}
		errMsg := strings.TrimSpace(res.Stderr)
		if errMsg == "" {
			errMsg = "응답 없음"
		}
		return ytdlpInfo{}, &platform.AppError{
			Status: http.StatusBadGateway,
			Code:   "youtube_extract_failed",
			Detail: fmt.Sprintf("유튜브 오디오 스트림 추출에 실패했습니다: %s", errMsg),
		}
	}
	var info ytdlpInfo
	if err := json.Unmarshal([]byte(res.Stdout), &info); err != nil {
		return ytdlpInfo{}, &platform.AppError{
			Status: http.StatusBadGateway,
			Code:   "youtube_metadata_error",
			Detail: "유튜브 메타데이터 파싱 실패",
		}
	}
	return info, nil
}

// PauseToggle toggles pause on active YouTube playback.
func (m *Manager) PauseToggle(ctx context.Context) (bool, error) {
	if !m.cfg.MockMode {
		_, _ = m.ipc.SendCommand(ctx, []any{"cycle", "pause"})
		if v, err := m.ipc.GetProperty(ctx, "pause"); err == nil {
			if b, ok := v.(bool); ok {
				m.mu.Lock()
				m.isPaused = b
				m.mu.Unlock()
				return b, nil
			}
		}
	}
	m.mu.Lock()
	m.isPaused = !m.isPaused
	paused := m.isPaused
	m.mu.Unlock()
	return paused, nil
}

// Seek seeks to position seconds.
func (m *Manager) Seek(ctx context.Context, position float64) float64 {
	if position < 0 {
		position = 0
	}
	if !m.cfg.MockMode {
		_, _ = m.ipc.SendCommand(ctx, []any{"seek", position, "absolute"})
	}
	return position
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetStatus(r.Context()))
}

func (m *Manager) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	if req.Limit == 0 {
		req.Limit = 6
	}
	results, err := m.Search(r.Context(), req.Query, req.Limit)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, results)
}

func (m *Manager) handlePlay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query string  `json:"query"`
		Title *string `json:"title"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	title := ""
	if req.Title != nil {
		title = *req.Title
	}
	resp, err := m.Play(r.Context(), req.Query, title)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handlePause(w http.ResponseWriter, r *http.Request) {
	paused, err := m.PauseToggle(r.Context())
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "is_paused": paused})
}

func (m *Manager) handleStop(w http.ResponseWriter, r *http.Request) {
	m.Stop(r.Context())
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok", "message": "유튜브 재생을 중지했습니다."})
}

func (m *Manager) handleSeek(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Position float64 `json:"position"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	pos := m.Seek(r.Context(), req.Position)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "position": pos})
}

func (m *Manager) handleVolume(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Volume int `json:"volume"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	m.SetVolumeProperty(r.Context(), req.Volume)
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "volume": m.Volume()})
}

func (m *Manager) handleHistory(w http.ResponseWriter, _ *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.loadHistory())
}

// GetHistory exposes history data for MCP tools.
func (m *Manager) GetHistory() HistoryData {
	return m.loadHistory()
}

func (m *Manager) handleFavorites(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Track YouTubeTrack `json:"track"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	m.historyMu.Lock()
	defer m.historyMu.Unlock()
	data := m.loadHistoryLocked()

	idx := -1
	for i, f := range data.Favorites {
		if f.ID == req.Track.ID {
			idx = i
			break
		}
	}
	isFav := false
	if idx >= 0 {
		data.Favorites = append(data.Favorites[:idx], data.Favorites[idx+1:]...)
	} else {
		entry := HistoryEntry{
			YouTubeTrack: req.Track,
			AddedAt:      time.Now().Unix(),
		}
		data.Favorites = append([]HistoryEntry{entry}, data.Favorites...)
		isFav = true
	}
	_ = m.saveHistoryLocked(data)

	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"is_favorite": isFav,
		"favorites":   data.Favorites,
	})
}

func (m *Manager) handleClearHistory(w http.ResponseWriter, _ *http.Request) {
	m.historyMu.Lock()
	defer m.historyMu.Unlock()
	data := m.loadHistoryLocked()
	data.Recent = []HistoryEntry{}
	_ = m.saveHistoryLocked(data)
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "최근 재생 목록을 초기화했습니다.",
	})
}

func (m *Manager) handleEngineInfo(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": m.getEngineVersion(r.Context()),
		"binary":  m.GetYtDlpBin(),
	})
}

func (m *Manager) handleEngineUpdate(w http.ResponseWriter, r *http.Request) {
	ok, msg := m.upgradeEngine(r.Context())
	status := "error"
	if ok {
		status = "ok"
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  status,
		"message": msg,
		"version": m.getEngineVersion(r.Context()),
	})
}

func formatSeconds(sec int) string {
	if sec < 0 {
		sec = 0
	}
	m, s := sec/60, sec%60
	h, m := m/60, m%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func parseDurationString(s string) int {
	parts := strings.Split(strings.TrimSpace(s), ":")
	switch len(parts) {
	case 3:
		h, _ := strconv.Atoi(parts[0])
		m, _ := strconv.Atoi(parts[1])
		sec, _ := strconv.Atoi(parts[2])
		return h*3600 + m*60 + sec
	case 2:
		m, _ := strconv.Atoi(parts[0])
		sec, _ := strconv.Atoi(parts[1])
		return m*60 + sec
	case 1:
		sec, _ := strconv.Atoi(parts[0])
		return sec
	default:
		return 0
	}
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

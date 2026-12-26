package radio

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const (
	DefaultMPVSocket = "/tmp/mpv-radio.sock"
	userAgent        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
)

// AudioCoordinator decouples radio from internal/audio to avoid import cycles.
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

// RadioChannel matches the JSON schema of GET /api/radio/channels.
type RadioChannel struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Broadcaster string  `json:"broadcaster"`
	Category    string  `json:"category"`
	Frequency   *string `json:"frequency,omitempty"`
	Description string  `json:"description"`
	Icon        string  `json:"icon"`
	LogoBG      string  `json:"logo_bg"`
}

// RadioStatus matches GET /api/radio/status.
type RadioStatus struct {
	IsPlaying          bool    `json:"is_playing"`
	IsPaused           bool    `json:"is_paused"`
	IsLoading          bool    `json:"is_loading"`
	CurrentChannelID   *string `json:"current_channel_id"`
	CurrentChannelName *string `json:"current_channel_name"`
	CurrentBroadcaster *string `json:"current_broadcaster"`
	Volume             int     `json:"volume"`
	Muted              bool    `json:"muted"`
}

// Channels contains all 15 Korean internet radio channels.
var Channels = []RadioChannel{
	{ID: "kbs_1fm", Name: "KBS 1FM (클래식FM)", Broadcaster: "KBS", Category: "음악", Description: "클래식, 재즈, 국악 전문 음악 라디오", Icon: "music", LogoBG: "bg-amber-500/10 text-amber-400 border-amber-500/20"},
	{ID: "kbs_2fm", Name: "KBS 2FM (쿨FM)", Broadcaster: "KBS", Category: "대중음악", Description: "대중가요, 예능 및 인기 DJ 프로그램", Icon: "radio", LogoBG: "bg-yellow-500/10 text-yellow-400 border-yellow-500/20"},
	{ID: "kbs_1radio", Name: "KBS 제1라디오", Broadcaster: "KBS", Category: "뉴스/시사", Description: "실시간 뉴스, 시사, 정보 채널", Icon: "newspaper", LogoBG: "bg-blue-500/10 text-blue-400 border-blue-500/20"},
	{ID: "kbs_2radio", Name: "KBS 제2라디오 (해피FM)", Broadcaster: "KBS", Category: "종합/가요", Description: "추억의 가요, 올드가요, 편안한 음악", Icon: "smile", LogoBG: "bg-emerald-500/10 text-emerald-400 border-emerald-500/20"},
	{ID: "mbc_fm4u", Name: "MBC FM4U", Broadcaster: "MBC", Category: "대중음악", Description: "배철수의 음악캠프, 정오의 희망곡 등 인기 음악", Icon: "music-2", LogoBG: "bg-indigo-500/10 text-indigo-400 border-indigo-500/20"},
	{ID: "mbc_sfm", Name: "MBC 표준FM", Broadcaster: "MBC", Category: "뉴스/시사/교양", Description: "시선집중, 싱글벙글쇼, 여성시대", Icon: "radio", LogoBG: "bg-cyan-500/10 text-cyan-400 border-cyan-500/20"},
	{ID: "mbc_allthat", Name: "MBC 올댓뮤직", Broadcaster: "MBC", Category: "음악", Description: "24시간 논스톱 음악 연속 재생 스트림", Icon: "disc", LogoBG: "bg-sky-500/10 text-sky-400 border-sky-500/20"},
	{ID: "sbs_powerfm", Name: "SBS 파워FM", Broadcaster: "SBS", Category: "대중음악/예능", Description: "두시탈출 컬투쇼, 영스트리트, 인기 예능", Icon: "radio", LogoBG: "bg-red-500/10 text-red-400 border-red-500/20"},
	{ID: "sbs_lovefm", Name: "SBS 러브FM", Broadcaster: "SBS", Category: "종합/교양", Description: "시사, 교양, 대중가요 프로그램", Icon: "heart", LogoBG: "bg-pink-500/10 text-pink-400 border-pink-500/20"},
	{ID: "sbs_dmb", Name: "SBS 고릴라디오M", Broadcaster: "SBS", Category: "음악", Description: "24시간 릴레이 음악 전문 방송", Icon: "headphones", LogoBG: "bg-rose-500/10 text-rose-400 border-rose-500/20"},
	{ID: "cbs_music", Name: "CBS 음악FM", Broadcaster: "CBS", Category: "음악", Description: "가장 사랑받는 24시간 가요/팝 음악 라디오", Icon: "music", LogoBG: "bg-purple-500/10 text-purple-400 border-purple-500/20"},
	{ID: "cbs_standard", Name: "CBS 표준FM", Broadcaster: "CBS", Category: "뉴스/시사", Description: "김현정의 뉴스쇼, 박재홍의 한판승부", Icon: "mic", LogoBG: "bg-violet-500/10 text-violet-400 border-violet-500/20"},
	{ID: "ebs_fm", Name: "EBS FM", Broadcaster: "EBS", Category: "교육/어학", Description: "외국어 학습 및 지식 교양 교육방송", Icon: "book-open", LogoBG: "bg-teal-500/10 text-teal-400 border-teal-500/20"},
	{ID: "tbs_fm", Name: "TBS FM", Broadcaster: "TBS", Category: "교통/시사", Description: "서울 수도권 교통정보 및 시민 생활방송", Icon: "navigation", LogoBG: "bg-emerald-500/10 text-emerald-400 border-emerald-500/20"},
	{ID: "tbn_fm", Name: "TBN 한국교통방송", Broadcaster: "TBN", Category: "교통", Description: "전국 실시간 고속도로 및 교통 상황 안내", Icon: "car", LogoBG: "bg-blue-500/10 text-blue-400 border-blue-500/20"},
}

// Manager manages internet radio stream resolution and mpv playback.
type Manager struct {
	cfg        config.Config
	runner     platform.CmdRunner
	ipc        *platform.MpvIPC
	httpClient *http.Client
	logger     *slog.Logger
	kbsBaseURL string
	mbcBaseURL string
	sbsBaseURL string

	mu                 sync.Mutex
	audio              AudioCoordinator
	currentChannelID   string
	lastChannelID      string
	lastPlayedAt       int64
	proc               *exec.Cmd
	procWait           chan error
	volume             int
	muted              bool
	paused             bool
	isLoading          bool
	loadingChannelName string
}

// NewManager constructs a radio Manager.
func NewManager(cfg config.Config, runner platform.CmdRunner, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:        cfg,
		runner:     runner,
		ipc:        platform.NewMpvIPC(DefaultMPVSocket, cfg.MockMode),
		httpClient: &http.Client{Timeout: 4 * time.Second},
		logger:     logger,
		kbsBaseURL: "https://cfpwwwapi.kbs.co.kr",
		mbcBaseURL: "https://sminiplay.imbc.com",
		sbsBaseURL: "https://apis.sbs.co.kr",
		volume:     100,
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

// RegisterRoutes mounts all 6 /api/radio endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/radio/channels", m.handleChannels)
	mux.HandleFunc("GET /api/radio/status", m.handleStatus)
	mux.HandleFunc("POST /api/radio/play", m.handlePlay)
	mux.HandleFunc("POST /api/radio/pause", m.handlePause)
	mux.HandleFunc("POST /api/radio/stop", m.handleStop)
	mux.HandleFunc("POST /api/radio/volume", m.handleVolume)
}

func findChannel(id string) (RadioChannel, bool) {
	for _, ch := range Channels {
		if ch.ID == id {
			return ch, true
		}
	}
	return RadioChannel{}, false
}

// ChannelName returns the display name of channelID or channelID itself if unknown.
func (m *Manager) ChannelName(channelID string) string {
	if ch, ok := findChannel(channelID); ok {
		return ch.Name
	}
	return channelID
}

// GetChannels returns all 15 radio channels.
func (m *Manager) GetChannels() []RadioChannel {
	out := make([]RadioChannel, len(Channels))
	copy(out, Channels)
	return out
}

func (m *Manager) fetchText(ctx context.Context, url string, headers map[string]string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

func (m *Manager) resolveKBSStream(ctx context.Context, code string) string {
	u := fmt.Sprintf("%s/api/v1/landing/live/channel_code/%s", strings.TrimRight(m.kbsBaseURL, "/"), code)
	raw, err := m.fetchText(ctx, u, map[string]string{
		"Accept":  "application/json",
		"Referer": "https://onair.kbs.co.kr/",
		"Origin":  "https://onair.kbs.co.kr",
	})
	if err != nil || raw == "" {
		return ""
	}
	var payload struct {
		ChannelItem []struct {
			MediaType  string `json:"media_type"`
			ServiceURL string `json:"service_url"`
		} `json:"channel_item"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ""
	}
	for _, item := range payload.ChannelItem {
		if item.MediaType == "radio" && item.ServiceURL != "" {
			return item.ServiceURL
		}
	}
	if len(payload.ChannelItem) > 0 {
		return payload.ChannelItem[0].ServiceURL
	}
	return ""
}

func (m *Manager) resolveMBCStream(ctx context.Context, channel string) string {
	u := fmt.Sprintf("%s/aacplay.ashx?agent=webapp&channel=%s", strings.TrimRight(m.mbcBaseURL, "/"), channel)
	txt, err := m.fetchText(ctx, u, nil)
	if err == nil && strings.HasPrefix(txt, "http") {
		return txt
	}
	return ""
}

func (m *Manager) resolveSBSStream(ctx context.Context, channelKey string) string {
	u := fmt.Sprintf("%s/play-api/1.0/livestream/%s?protocol=hls&ssl=Y", strings.TrimRight(m.sbsBaseURL, "/"), channelKey)
	txt, err := m.fetchText(ctx, u, nil)
	if err == nil && strings.HasPrefix(txt, "http") {
		return txt
	}
	return ""
}

// ResolveStreamURL resolves the live stream URL for channelID.
func (m *Manager) ResolveStreamURL(ctx context.Context, channelID string) string {
	switch channelID {
	case "kbs_1fm":
		return m.resolveKBSStream(ctx, "24")
	case "kbs_2fm":
		return m.resolveKBSStream(ctx, "25")
	case "kbs_1radio":
		return m.resolveKBSStream(ctx, "21")
	case "kbs_2radio":
		return m.resolveKBSStream(ctx, "22")
	case "mbc_fm4u":
		return m.resolveMBCStream(ctx, "mfm")
	case "mbc_sfm":
		return m.resolveMBCStream(ctx, "sfm")
	case "mbc_allthat":
		return m.resolveMBCStream(ctx, "chm")
	case "sbs_powerfm":
		return m.resolveSBSStream(ctx, "powerpc/powerfm")
	case "sbs_lovefm":
		return m.resolveSBSStream(ctx, "lovepc/lovefm")
	case "sbs_dmb":
		return m.resolveSBSStream(ctx, "sbsdmbpc/sbsdmb")
	case "cbs_music":
		return "https://m-aac.cbs.co.kr/mweb_cbs939/_definst_/cbs939.stream/playlist.m3u8"
	case "cbs_standard":
		return "https://m-aac.cbs.co.kr/mweb_cbs981/_definst_/cbs981.stream/playlist.m3u8"
	case "ebs_fm":
		return "https://ebsonair.ebs.co.kr/fmradiofamilypc/familypc1m/playlist.m3u8"
	case "tbs_fm":
		return "https://cdn.tbs.seoul.kr/live/fm_hls/playlist.m3u8"
	case "tbn_fm":
		return "http://tbn.hscdn.com/tbn_national_aac.m3u8"
	default:
		return ""
	}
}

func (m *Manager) isRunningLocked() bool {
	if m.cfg.MockMode {
		return m.currentChannelID != ""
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

// IsPlaying reports whether radio mpv playback is active.
func (m *Manager) IsPlaying() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isRunningLocked()
}

// IsPaused reports whether radio playback is paused.
func (m *Manager) IsPaused() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isRunningLocked() && m.paused
}

// IsLoading reports whether radio stream resolution is in progress.
func (m *Manager) IsLoading() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.isLoading, m.loadingChannelName
}

// CurrentChannelID returns the active channel ID or empty string.
func (m *Manager) CurrentChannelID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.isRunningLocked() {
		return ""
	}
	return m.currentChannelID
}

// LastChannelID returns the most recently played channel ID.
func (m *Manager) LastChannelID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastChannelID
}

// LastPlayedAt returns the Unix timestamp when radio was last started.
func (m *Manager) LastPlayedAt() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastPlayedAt
}

// Volume returns the configured radio volume (0..100).
func (m *Manager) Volume() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.volume
}

// SetVolumeProperty updates radio volume on mpv IPC.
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

// SetLiveVolume adjusts the active radio mpv IPC volume without mutating m.volume.
func (m *Manager) SetLiveVolume(ctx context.Context, vol int) {
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	_ = m.ipc.SetProperty(ctx, "volume", vol)
}

// SetMuteProperty updates mute state on mpv IPC.
func (m *Manager) SetMuteProperty(ctx context.Context, muted bool) {
	m.mu.Lock()
	m.muted = muted
	m.mu.Unlock()
	_ = m.ipc.SetProperty(ctx, "mute", muted)
}

// Stop terminates any running radio mpv process and cleans its IPC socket.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	proc := m.proc
	waitCh := m.procWait
	m.proc = nil
	m.procWait = nil
	m.currentChannelID = ""
	m.paused = false
	m.mu.Unlock()

	if !m.cfg.MockMode {
		m.ipc.StopProcess(ctx, proc, waitCh, m.runner, "mpv.*"+DefaultMPVSocket)
	}
}

// GetStatus returns the current RadioStatus.
func (m *Manager) GetStatus() RadioStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	playing := m.isRunningLocked()
	if !playing {
		m.currentChannelID = ""
		m.paused = false
	}

	var curID, curName, curBC *string
	if m.currentChannelID != "" {
		id := m.currentChannelID
		curID = &id
		if ch, ok := findChannel(id); ok {
			n := ch.Name
			b := ch.Broadcaster
			curName = &n
			curBC = &b
		}
	}

	return RadioStatus{
		IsPlaying:          playing,
		IsPaused:           playing && m.paused,
		IsLoading:          m.isLoading,
		CurrentChannelID:   curID,
		CurrentChannelName: curName,
		CurrentBroadcaster: curBC,
		Volume:             m.volume,
		Muted:              m.muted,
	}
}

// Play starts playing channelID via mpv, coordinating crossfade and Line-In suspension.
func (m *Manager) Play(ctx context.Context, channelID string) (map[string]any, error) {
	ch, ok := findChannel(channelID)
	if !ok {
		return nil, platform.ErrNotFound("요청한 라디오 채널을 찾을 수 없습니다.")
	}

	m.mu.Lock()
	m.isLoading = true
	m.loadingChannelName = ch.Name
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.isLoading = false
		m.loadingChannelName = ""
		m.mu.Unlock()
	}()

	ac := m.coordinator()
	autoSwitch := ac != nil && ac.IsAutoSwitchEnabled()
	crossfadeFrom := ""
	if autoSwitch {
		crossfadeFrom = ac.GetActiveSourceForSwitch(ctx, "radio")
	}

	streamURL := m.ResolveStreamURL(ctx, channelID)
	if streamURL == "" {
		if m.cfg.MockMode {
			streamURL = "https://mock.local/radio/" + channelID + ".m3u8"
		} else {
			return nil, &platform.AppError{
				Status: http.StatusBadGateway,
				Code:   "stream_resolve_failed",
				Detail: fmt.Sprintf("%s 방송국의 실시간 스트림 주소를 획득하지 못했습니다. 잠시 후 다시 시도해주세요.", ch.Name),
			}
		}
	}

	m.Stop(ctx)
	if ac != nil {
		if crossfadeFrom != "youtube" {
			ac.StopPlayer(ctx, "youtube")
		}
		if crossfadeFrom != "local" {
			ac.StopPlayer(ctx, "local")
		}
	}

	muted := m.muted
	if ac != nil {
		muted = ac.IsMPVMuted()
	}

	m.mu.Lock()
	m.muted = muted
	m.lastChannelID = channelID
	m.lastPlayedAt = time.Now().Unix()
	m.paused = false
	targetVol := m.volume
	m.mu.Unlock()

	if m.cfg.MockMode {
		m.mu.Lock()
		m.currentChannelID = channelID
		m.mu.Unlock()
		return map[string]any{
			"status":     "ok",
			"message":    fmt.Sprintf("%s 재생 시작 (Windows mock)", ch.Name),
			"channel":    ch,
			"stream_url": streamURL,
		}, nil
	}

	if autoSwitch && crossfadeFrom != "" && ac != nil {
		if !ac.IsSourceStillActive(ctx, crossfadeFrom, false) {
			crossfadeFrom = ""
		}
	}
	if crossfadeFrom != "linein" && ac != nil {
		ac.SuspendLineInForDigital(ctx, true)
	}

	m.ipc.CleanupSocket()
	if crossfadeFrom != "" && ac != nil {
		ac.SetCurrentCrossfadeTarget("radio")
	}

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
		fmt.Sprintf("--title=인터넷 라디오 - %s", ch.Name),
	}
	if muted {
		mpvArgs = append(mpvArgs, "--mute=yes")
	}
	mpvArgs = append(mpvArgs, streamURL)

	cmd := exec.Command("mpv", mpvArgs...)
	if err := cmd.Start(); err != nil {
		if crossfadeFrom != "" && ac != nil {
			ac.SetCurrentCrossfadeTarget("")
		}
		return nil, platform.ErrInternal(fmt.Sprintf("라디오 재생 실패: %v", err))
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
		close(waitCh)
	}()

	m.mu.Lock()
	m.proc = cmd
	m.procWait = waitCh
	m.currentChannelID = channelID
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
		return nil, platform.ErrInternal("라디오 재생 엔진 구동에 실패했습니다.")
	case <-timer.C:
	}

	if crossfadeFrom != "" && ac != nil {
		ac.StartCrossfadeSwitch(ctx, crossfadeFrom, "radio", true, targetVol)
	}

	return map[string]any{
		"status":  "ok",
		"message": fmt.Sprintf("%s 재생을 시작합니다.", ch.Name),
		"channel": ch,
	}, nil
}

// PauseToggle toggles pause state on active radio playback.
func (m *Manager) PauseToggle(ctx context.Context) (bool, error) {
	m.mu.Lock()
	if !m.isRunningLocked() {
		m.mu.Unlock()
		return false, platform.ErrBadRequest("재생 중인 라디오가 없습니다.")
	}
	m.paused = !m.paused
	paused := m.paused
	m.mu.Unlock()

	if !m.cfg.MockMode {
		_ = m.ipc.SetProperty(ctx, "pause", paused)
	}
	return paused, nil
}

func (m *Manager) handleChannels(w http.ResponseWriter, _ *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetChannels())
}

func (m *Manager) handleStatus(w http.ResponseWriter, _ *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetStatus())
}

func (m *Manager) handlePlay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelID string `json:"channel_id"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Play(r.Context(), req.ChannelID)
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
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"is_paused": paused,
	})
}

func (m *Manager) handleStop(w http.ResponseWriter, r *http.Request) {
	m.Stop(r.Context())
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "라디오 재생을 중지했습니다.",
	})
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
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"volume": m.Volume(),
	})
}

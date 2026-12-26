package audio

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const (
	MonoServiceName   = "mono-audio"
	MonoSinkName      = "mono_downmix"
	MonoPlaybackNode  = "playback.mono_downmix"
	LineInServiceName = "pipewire_patchbay"

	DefaultCrossfadeDuration = 2 * time.Second
	DefaultCrossfadeSteps    = 20
	LineInResumeGrace        = 5 * time.Second
	BTTransportGrace         = 6 * time.Second
)

var notificationMediaRoles = map[string]struct{}{
	"notification": {},
	"event":        {},
	"alert":        {},
	"phone":        {},
}

// YouTubePlayer defines the minimal YouTube player interface consumed by audio.
type YouTubePlayer interface {
	IsPlaying() bool
	IsPaused() bool
	IsLoading() (bool, string)
	CurrentTitle() string
	LastPlayedAt() int64
	LatestRecentURL() string
	LatestRecentTitle() string
	Volume() int
	SetVolumeProperty(ctx context.Context, vol int)
	SetLiveVolume(ctx context.Context, vol int)
	SetMuteProperty(ctx context.Context, muted bool)
	PauseToggle(ctx context.Context) (bool, error)
	Stop(ctx context.Context)
	Play(ctx context.Context, query, title string) (map[string]any, error)
}

// RadioPlayer defines the minimal Radio player interface consumed by audio.
type RadioPlayer interface {
	IsPlaying() bool
	IsPaused() bool
	IsLoading() (bool, string)
	CurrentChannelID() string
	ChannelName(id string) string
	LastPlayedAt() int64
	LastChannelID() string
	Volume() int
	SetVolumeProperty(ctx context.Context, vol int)
	SetLiveVolume(ctx context.Context, vol int)
	SetMuteProperty(ctx context.Context, muted bool)
	PauseToggle(ctx context.Context) (bool, error)
	Stop(ctx context.Context)
	Play(ctx context.Context, channelID string) (map[string]any, error)
}

// LocalPlayer defines the minimal Local music player interface consumed by audio.
type LocalPlayer interface {
	IsPlaying() bool
	IsPaused() bool
	CurrentTrackName() string
	LastPlayedAt() int64
	HasResumableQueue() (bool, string, int)
	Volume() int
	SetVolumeProperty(ctx context.Context, vol int)
	SetLiveVolume(ctx context.Context, vol int)
	Stop(ctx context.Context)
	PauseToggle(ctx context.Context) (bool, error)
	JumpQueue(ctx context.Context, index int) (map[string]any, error)
}

// SourceSpec describes a known audio input source.
type SourceSpec struct {
	ID              string
	Name            string
	Description     string
	Icon            string
	WirePlumberKey  string
	AppMatch        []string
	MediaMatch      []string
	NodeMatch       []string
	APIMatch        []string
	DefaultVolume   int
	DefaultMuted    bool
	OptionalService string
}

var sourceOrder = []string{"airplay", "dlna", "bluetooth", "mpv", "linein"}

var defaultSources = map[string]SourceSpec{
	"airplay": {
		ID:             "airplay",
		Name:           "AirPlay",
		Description:    "Apple AirPlay 오디오 스트리밍 음량",
		Icon:           "music",
		WirePlumberKey: `Output/Audio:application.name:Shairport\sSync`,
		AppMatch:       []string{"shairport sync", "shairport"},
		MediaMatch:     []string{"airplay"},
		DefaultVolume:  100,
	},
	"dlna": {
		ID:             "dlna",
		Name:           "DLNA / UPnP",
		Description:    "UPnP / DLNA 오디오 스트리밍 음량",
		Icon:           "radio",
		WirePlumberKey: `Output/Audio:media.name:gmediarender`,
		AppMatch:       []string{"gmediarender", "music player daemon"},
		MediaMatch:     []string{"gmediarender", "music player daemon"},
		DefaultVolume:  100,
	},
	"bluetooth": {
		ID:             "bluetooth",
		Name:           "블루투스 오디오",
		Description:    "스마트폰 블루투스 A2DP 음량",
		Icon:           "bluetooth",
		WirePlumberKey: `Output/Audio:application.name:ALSA\splug-in\s\obluealsa-aplay\c`,
		AppMatch:       []string{"bluealsa", "bluealsa-aplay", "bluez"},
		MediaMatch:     []string{"bluealsa", "bluez_input", "bluez5"},
		NodeMatch:      []string{"bluez_input", "bluealsa"},
		APIMatch:       []string{"bluez5"},
		DefaultVolume:  100,
	},
	"mpv": {
		ID:             "mpv",
		Name:           "내장 미디어",
		Description:    "유튜브 음악, 인터넷 라디오 및 로컬 음원 음량",
		Icon:           "play-circle",
		WirePlumberKey: `Output/Audio:application.name:mpv`,
		AppMatch:       []string{"mpv", "mpv media player"},
		MediaMatch:     []string{"mpv-youtube", "mpv-local", "인터넷 라디오"},
		DefaultVolume:  100,
	},
	"linein": {
		ID:              "linein",
		Name:            "외부 입력",
		Description:     "아날로그 Line-In 루프백 입력 음량",
		Icon:            "plug",
		WirePlumberKey:  `Output/Audio:media.name:Line-In\sLoopback\soutput`,
		MediaMatch:      []string{"line-in loopback"},
		NodeMatch:       []string{"playback.line_in_loopback", "line_in_loopback"},
		DefaultVolume:   100,
		OptionalService: LineInServiceName,
	},
}

type AudioSink struct {
	ID          int     `json:"id"`
	Name        string  `json:"name"`
	IsDefault   bool    `json:"is_default"`
	Description *string `json:"description"`
}

type AudioSourceInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Icon        string `json:"icon"`
	Volume      int    `json:"volume"`
	Muted       bool   `json:"muted"`
	Active      bool   `json:"active"`
	AutoPaused  bool   `json:"auto_paused"`
	SinkInputID *int   `json:"sink_input_id"`
}

type TransportStatus struct {
	ActiveSource string `json:"active_source"`
	SourceLabel  string `json:"source_label"`
	Title        string `json:"title"`
	State        string `json:"state"`
	CanPlay      bool   `json:"can_play"`
	CanPause     bool   `json:"can_pause"`
	CanStop      bool   `json:"can_stop"`
}

type ActiveStreamInfo struct {
	ID          int     `json:"id"`
	Name        string  `json:"name"`
	SampleRate  *int    `json:"sample_rate"`
	BitDepth    *int    `json:"bit_depth"`
	FormatLabel *string `json:"format_label"`
	Channels    *int    `json:"channels"`
	Corked      bool    `json:"corked"`
}

type AudioStatusResponse struct {
	Volume            int                `json:"volume"`
	Muted             bool               `json:"muted"`
	MonoEnabled       bool               `json:"mono_enabled"`
	MonoAvailable     bool               `json:"mono_available"`
	AutoSwitchEnabled bool               `json:"auto_switch_enabled"`
	CurrentSampleRate *int               `json:"current_sample_rate"`
	CurrentBitDepth   *int               `json:"current_bit_depth"`
	CurrentFormat     *string            `json:"current_format"`
	Sinks             []AudioSink        `json:"sinks"`
	DefaultSinkID     *int               `json:"default_sink_id"`
	DefaultSinkName   *string            `json:"default_sink_name"`
	Streams           []string           `json:"streams"`
	ActiveStreams     []ActiveStreamInfo `json:"active_streams"`
	BitperfectRates   []int              `json:"bitperfect_rates"`
	Sources           []AudioSourceInfo  `json:"sources"`
	Transport         TransportStatus    `json:"transport"`
}

type SinkInput struct {
	ID          int
	ObjectID    string
	AppName     string
	MediaName   string
	MediaRole   string
	NodeName    string
	Volume      int
	Muted       bool
	Corked      bool
	SampleRate  *int
	BitDepth    *int
	FormatLabel *string
	Channels    *int
	SourceKey   string
	ControlType string // "sink-input" | "source"
	Audible     bool
}

type audibleCache struct {
	mu      sync.Mutex
	ts      time.Time
	audible bool
}

// Engine coordinates PipeWire/WirePlumber audio state, DSP chains, Line-In auto-pause, crossfade, and transport.
type Engine struct {
	cfg             config.Config
	runner          platform.CmdRunner
	logger          *slog.Logger
	sourceVolFile   string
	audioSetFile    string
	settingsCache   *platform.JSONCache[audioSettingsData]
	streamPropsFile string
	rateConfPath    string
	hwParamsGlob    string
	mpdAddr         string
	mpdAddrExplicit bool
	hasCmd          func(string) bool

	crossfadeDuration time.Duration
	crossfadeSteps    int
	rollbackStepDelay time.Duration

	// Optional unit-test hooks for crossfade without external binaries.
	liveGetVolFn    func(ctx context.Context, sourceID string) int
	liveSetVolFn    func(ctx context.Context, sourceID string, vol int, activeInputs []SinkInput)
	stillActiveFn   func(ctx context.Context, sourceID string, freshAudible bool) bool
	stopSourceFn    func(ctx context.Context, sourceID string)
	activeSourcesFn func(ctx context.Context, activeInputs []SinkInput) []string

	volMu           sync.Mutex
	lastVolAutosave time.Time

	dspMu           sync.Mutex
	mockMonoEnabled bool

	lineInMu             sync.Mutex
	lineInAutoPaused     bool
	lineInManualOverride bool
	digitalInactiveSince time.Time

	crossfadeMu           sync.Mutex
	activeCrossfadeCancel context.CancelFunc
	activeCrossfadeDone   chan struct{}
	currentCrossfadeTgt   string
	knownActiveSources    []string
	fadingSources         map[string]struct{}

	btAudibleCache     audibleCache
	lineInAudibleCache audibleCache
	btGraceMu          sync.Mutex
	btLastAudibleTS    time.Time

	playersMu sync.RWMutex
	yt        YouTubePlayer
	rad       RadioPlayer
	loc       LocalPlayer
}

// NewEngine constructs an audio Engine.
func NewEngine(cfg config.Config, runner platform.CmdRunner, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	home, _ := os.UserHomeDir()
	streamProps := ""
	rateConf := ""
	if home != "" {
		streamProps = filepath.Join(home, ".local", "state", "wireplumber", "stream-properties")
		rateConf = filepath.Join(home, ".config", "pipewire", "pipewire.conf.d", "10-rate.conf")
	}
	setFile := filepath.Join(cfg.ConfigDir, "audio_settings.json")
	mpdAddr := "127.0.0.1:6600"
	mpdAddrExplicit := false
	if envAddr := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_MPD_ADDR")); envAddr != "" {
		mpdAddr = envAddr
		mpdAddrExplicit = true
	}
	return &Engine{
		cfg:               cfg,
		runner:            runner,
		logger:            logger,
		sourceVolFile:     filepath.Join(cfg.ConfigDir, "source_volumes.json"),
		audioSetFile:      setFile,
		settingsCache:     platform.NewJSONCache[audioSettingsData](setFile),
		streamPropsFile:   streamProps,
		rateConfPath:      rateConf,
		hwParamsGlob:      "/proc/asound/card*/pcm*p/sub*/hw_params",
		mpdAddr:           mpdAddr,
		mpdAddrExplicit:   mpdAddrExplicit,
		hasCmd:            defaultHasCmd,
		crossfadeDuration: DefaultCrossfadeDuration,
		crossfadeSteps:    DefaultCrossfadeSteps,
		rollbackStepDelay: 80 * time.Millisecond,
		fadingSources:     make(map[string]struct{}),
	}
}

func defaultHasCmd(name string) bool {
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	return false
}

// SetPlayers wires internal media players into the audio Engine.
func (e *Engine) SetPlayers(yt YouTubePlayer, rad RadioPlayer, loc LocalPlayer) {
	e.playersMu.Lock()
	defer e.playersMu.Unlock()
	e.yt = yt
	e.rad = rad
	e.loc = loc
}

func (e *Engine) getPlayers() (YouTubePlayer, RadioPlayer, LocalPlayer) {
	e.playersMu.RLock()
	defer e.playersMu.RUnlock()
	return e.yt, e.rad, e.loc
}

// StopPlayer stops an internal media player by sourceID ("youtube", "radio", "local").
func (e *Engine) StopPlayer(ctx context.Context, sourceID string) {
	yt, rad, loc := e.getPlayers()
	switch sourceID {
	case "youtube":
		if yt != nil {
			yt.Stop(ctx)
		}
	case "radio":
		if rad != nil {
			rad.Stop(ctx)
		}
	case "local":
		if loc != nil {
			loc.Stop(ctx)
		}
	}
}

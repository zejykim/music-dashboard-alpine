package audio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeAudioRunner struct {
	mu      sync.Mutex
	calls   []string
	handler func(cmd string) platform.CmdResult
}

func (f *fakeAudioRunner) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	cmd := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	if f.handler != nil {
		return f.handler(cmd)
	}
	return platform.CmdResult{Code: 0}
}

func (f *fakeAudioRunner) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeAudioRunner) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

type fakeYT struct {
	loading bool
	title   string
	playing bool
	vol     int
	liveVol int
}

func (f *fakeYT) IsPlaying() bool           { return f.playing }
func (f *fakeYT) IsPaused() bool            { return false }
func (f *fakeYT) IsLoading() (bool, string) { return f.loading, f.title }
func (f *fakeYT) CurrentTitle() string      { return "" }
func (f *fakeYT) LastPlayedAt() int64       { return 0 }
func (f *fakeYT) LatestRecentURL() string   { return "" }
func (f *fakeYT) LatestRecentTitle() string { return "" }
func (f *fakeYT) Volume() int {
	if f.vol == 0 {
		return 100
	}
	return f.vol
}
func (f *fakeYT) SetVolumeProperty(_ context.Context, v int) {
	f.vol = v
	f.liveVol = v
}
func (f *fakeYT) SetLiveVolume(_ context.Context, v int) { f.liveVol = v }
func (f *fakeYT) SetMuteProperty(context.Context, bool)  {}
func (f *fakeYT) PauseToggle(context.Context) (bool, error) {
	return false, nil
}
func (f *fakeYT) Stop(context.Context) { f.playing = false }
func (f *fakeYT) Play(context.Context, string, string) (map[string]any, error) {
	return nil, nil
}

type fakeRadio struct {
	playing bool
	vol     int
	liveVol int
}

func (f *fakeRadio) IsPlaying() bool                            { return f.playing }
func (f *fakeRadio) IsPaused() bool                             { return false }
func (f *fakeRadio) IsLoading() (bool, string)                  { return false, "" }
func (f *fakeRadio) CurrentChannelID() string                   { return "" }
func (f *fakeRadio) ChannelName(string) string                  { return "" }
func (f *fakeRadio) LastPlayedAt() int64                        { return 0 }
func (f *fakeRadio) LastChannelID() string                      { return "" }
func (f *fakeRadio) Volume() int                                { return f.vol }
func (f *fakeRadio) SetVolumeProperty(_ context.Context, v int) { f.vol = v; f.liveVol = v }
func (f *fakeRadio) SetLiveVolume(_ context.Context, v int)     { f.liveVol = v }
func (f *fakeRadio) SetMuteProperty(context.Context, bool)      {}
func (f *fakeRadio) PauseToggle(context.Context) (bool, error)  { return false, nil }
func (f *fakeRadio) Stop(context.Context)                       { f.playing = false }
func (f *fakeRadio) Play(context.Context, string) (map[string]any, error) {
	return nil, nil
}

type fakeLocal struct {
	playing bool
	vol     int
	liveVol int
}

func (f *fakeLocal) IsPlaying() bool                            { return f.playing }
func (f *fakeLocal) IsPaused() bool                             { return false }
func (f *fakeLocal) CurrentTrackName() string                   { return "" }
func (f *fakeLocal) LastPlayedAt() int64                        { return 0 }
func (f *fakeLocal) HasResumableQueue() (bool, string, int)     { return false, "", 0 }
func (f *fakeLocal) Volume() int                                { return f.vol }
func (f *fakeLocal) SetVolumeProperty(_ context.Context, v int) { f.vol = v; f.liveVol = v }
func (f *fakeLocal) SetLiveVolume(_ context.Context, v int)     { f.liveVol = v }
func (f *fakeLocal) Stop(context.Context)                       { f.playing = false }
func (f *fakeLocal) PauseToggle(context.Context) (bool, error)  { return false, nil }
func (f *fakeLocal) JumpQueue(context.Context, int) (map[string]any, error) {
	return nil, nil
}

func TestSourceVolumesAndAutoSwitchSettings(t *testing.T) {
	dir := t.TempDir()
	eng := NewEngine(config.Config{ConfigDir: dir, MockMode: true}, &fakeAudioRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))

	payload := map[string]SourceVolumeRecord{
		"mpv": {Volume: 85, Muted: false},
	}
	if err := eng.SaveSourceVolumes(payload); err != nil {
		t.Fatal(err)
	}
	loaded := eng.LoadSourceVolumes()
	if loaded["mpv"].Volume != 85 {
		t.Fatalf("expected mpv volume 85, got %+v", loaded)
	}

	if !eng.IsAutoSwitchEnabled() {
		t.Fatal("expected auto_switch default true")
	}
	if _, err := eng.SetAutoSwitchMode(nil); err != nil {
		t.Fatal(err)
	}
	if eng.IsAutoSwitchEnabled() {
		t.Fatal("expected auto_switch toggled to false")
	}
}

func TestMatchSourceKeyAndCorkedStreamFiltering(t *testing.T) {
	if got := matchSourceKey("Shairport Sync", "", "", "", "", false); got != "airplay" {
		t.Fatalf("expected airplay, got %q", got)
	}
	if got := matchSourceKey("", "gmediarender", "", "", "", false); got != "dlna" {
		t.Fatalf("expected dlna, got %q", got)
	}
	if got := matchSourceKey("", "", "bluez_input.00_11", "", "bluez5", true); got != "bluetooth" {
		t.Fatalf("expected bluetooth, got %q", got)
	}
	if got := matchSourceKey("mpv", "mpv-youtube", "", "", "", false); got != "mpv" {
		t.Fatalf("expected mpv, got %q", got)
	}
	if got := matchSourceKey("", "Line-In Loopback output", "", "", "", false); got != "linein" {
		t.Fatalf("expected linein, got %q", got)
	}

	items := buildActiveStreams([]SinkInput{
		{ID: 1, SourceKey: "airplay", Corked: true},
		{ID: 2, SourceKey: "bluetooth", Corked: false, Audible: true},
		{ID: 3, SourceKey: "linein", Corked: false, Audible: false},
	})
	if len(items) != 1 || items[0].ID != 2 {
		t.Fatalf("expected only audible bluetooth stream #2, got %+v", items)
	}
}

func TestPeakFromWAVBytes(t *testing.T) {
	buf := make([]byte, 44+8)
	binary.LittleEndian.PutUint16(buf[44:46], 10)
	// -320 as int16
	v := int16(-320)
	binary.LittleEndian.PutUint16(buf[46:48], uint16(v))
	if peak := peakFromWAVBytes(buf); peak != 320 {
		t.Fatalf("expected peak 320, got %d", peak)
	}
}

func TestCrossfadeCompleteAndEarlyRollback(t *testing.T) {
	dir := t.TempDir()
	eng := NewEngine(config.Config{ConfigDir: dir, MockMode: true}, &fakeAudioRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.crossfadeDuration = 20 * time.Millisecond
	eng.crossfadeSteps = 4
	eng.rollbackStepDelay = 0

	var mu sync.Mutex
	var volCalls [][2]any
	var stopped []string

	eng.liveGetVolFn = func(context.Context, string) int { return 80 }
	eng.liveSetVolFn = func(_ context.Context, src string, vol int, _ []SinkInput) {
		mu.Lock()
		volCalls = append(volCalls, [2]any{src, vol})
		mu.Unlock()
	}
	eng.stillActiveFn = func(context.Context, string, bool) bool { return true }
	eng.stopSourceFn = func(_ context.Context, src string) {
		mu.Lock()
		stopped = append(stopped, src)
		mu.Unlock()
	}
	eng.activeSourcesFn = func(context.Context, []SinkInput) []string { return []string{"youtube"} }

	eng.RunCrossfadeSwitch(context.Background(), "airplay", "youtube", true, 90)
	if len(stopped) != 1 || stopped[0] != "airplay" {
		t.Fatalf("expected airplay stopped, got %#v", stopped)
	}
	saved := eng.LoadSourceVolumes()
	if saved["airplay"].Volume != 80 {
		t.Fatalf("expected restored airplay volume 80, got %+v", saved["airplay"])
	}

	// Early rollback when new source stops immediately
	volCalls = nil
	stopped = nil
	eng.liveGetVolFn = func(context.Context, string) int { return 75 }
	eng.stillActiveFn = func(context.Context, string, bool) bool { return false }

	eng.RunCrossfadeSwitch(context.Background(), "airplay", "youtube", true, 90)
	if len(stopped) != 0 {
		t.Fatalf("expected no stop on early rollback, got %#v", stopped)
	}
	foundRestore := false
	for _, vc := range volCalls {
		if vc[0] == "airplay" && vc[1] == 75 {
			foundRestore = true
			break
		}
	}
	if !foundRestore {
		t.Fatalf("expected airplay volume 75 restored on rollback, got %#v", volCalls)
	}
}

func TestStopBluetoothFallbackMutesSinkInput(t *testing.T) {
	runner := &fakeAudioRunner{
		handler: func(cmd string) platform.CmdResult {
			if strings.HasPrefix(cmd, "dbus-send --system --print-reply --dest=org.bluez / org.freedesktop.DBus.ObjectManager.GetManagedObjects") {
				return platform.CmdResult{Code: 1}
			}
			if cmd == "pactl list sink-inputs" {
				return platform.CmdResult{
					Code:   0,
					Stdout: "Sink Input #42\n\tMute: no\n\tCorked: no\n\tVolume: front-left: 65536 / 100%\n\t\tapplication.name = \"bluez\"\n",
				}
			}
			return platform.CmdResult{Code: 0}
		},
	}
	eng := NewEngine(config.Config{ConfigDir: t.TempDir(), MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.stopSourceForSwitch(context.Background(), "bluetooth")

	runner.mu.Lock()
	calls := append([]string(nil), runner.calls...)
	runner.mu.Unlock()

	foundMute := false
	for _, c := range calls {
		if c == "pactl set-sink-input-mute 42 1" {
			foundMute = true
			break
		}
	}
	if !foundMute {
		t.Fatalf("expected pactl set-sink-input-mute 42 1, got %#v", calls)
	}
}

func TestParseBluezManagedObjects(t *testing.T) {
	playerDump := `
method return time=1700000000.0 sender=:1.5 -> destination=:1.99 serial=2 reply_serial=2
   array [
      dict entry(
         object path "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_01"
         array [
            dict entry(
               string "org.bluez.Device1"
               array [
                  dict entry(
                     string "Alias"
                     variant                         string "iPhone 15 Pro"
                  )
                  dict entry(
                     string "Connected"
                     variant                         boolean true
                  )
               ]
            )
            dict entry(
               string "org.bluez.MediaControl1"
               array [
                  dict entry(
                     string "Connected"
                     variant                         boolean true
                  )
               ]
            )
         ]
      )
      dict entry(
         object path "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_01/player0"
         array [
            dict entry(
               string "org.bluez.MediaPlayer1"
               array [
                  dict entry(
                     string "Status"
                     variant                         string "playing"
                  )
                  dict entry(
                     string "Track"
                     variant                         array [
                           dict entry(
                              string "Title"
                              variant                                  string "Spring Day"
                           )
                        ]
                  )
               ]
            )
         ]
      )
   ]
`
	info := parseBluezManagedObjects(playerDump)
	if info == nil {
		t.Fatal("expected parsed bluez player info")
	}
	if !info.Controllable || info.Iface != "org.bluez.MediaPlayer1" || info.Path != "/org/bluez/hci0/dev_AA_BB_CC_DD_EE_01/player0" {
		t.Fatalf("unexpected player target: %+v", info)
	}
	if info.Status != "playing" || info.Title != "Spring Day" || info.Alias != "iPhone 15 Pro" || info.MAC != "AA:BB:CC:DD:EE:01" {
		t.Fatalf("unexpected parsed metadata: %+v", info)
	}

	ctrlOnlyDump := `
   array [
      dict entry(
         object path "/org/bluez/hci0/dev_11_22_33_44_55_66"
         array [
            dict entry(
               string "org.bluez.Device1"
               array [
                  dict entry(
                     string "Alias"
                     variant                         string "Galaxy S24"
                  )
                  dict entry(
                     string "Connected"
                     variant                         boolean true
                  )
               ]
            )
            dict entry(
               string "org.bluez.MediaControl1"
               array [
                  dict entry(
                     string "Connected"
                     variant                         boolean true
                  )
               ]
            )
         ]
      )
   ]
`
	ctrlInfo := parseBluezManagedObjects(ctrlOnlyDump)
	if ctrlInfo == nil || !ctrlInfo.Controllable || ctrlInfo.Iface != "org.bluez.MediaControl1" || ctrlInfo.Alias != "Galaxy S24" {
		t.Fatalf("unexpected MediaControl1 info: %+v", ctrlInfo)
	}
}

func TestTransportYouTubeLoadingAndDSPChain(t *testing.T) {
	eng := NewEngine(config.Config{ConfigDir: t.TempDir(), MockMode: true}, &fakeAudioRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.SetPlayers(&fakeYT{loading: true, title: "테스트 유튜브 음원"}, nil, nil)

	tr := eng.GetTransportStatus(context.Background(), nil)
	if tr.State != "loading" || tr.ActiveSource != "youtube" || !strings.Contains(tr.Title, "테스트 유튜브 음원") {
		t.Fatalf("unexpected youtube loading transport: %+v", tr)
	}

	// DSP chain verification (finalizeDSPHead sets physical sink 100% and head to mono_downmix)
	runner := &fakeAudioRunner{}
	engLinux := NewEngine(config.Config{ConfigDir: t.TempDir(), MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	vol := 70
	muted := false
	engLinux.finalizeDSPHead(context.Background(), true, "alsa_output.dac", &vol, &muted)

	runner.mu.Lock()
	calls := append([]string(nil), runner.calls...)
	runner.mu.Unlock()
	raw, _ := json.Marshal(calls)
	s := string(raw)
	if !strings.Contains(s, "pactl set-sink-volume alsa_output.dac 100%") ||
		!strings.Contains(s, "pactl set-default-sink mono_downmix") ||
		!strings.Contains(s, "pactl set-sink-volume mono_downmix 70%") {
		t.Fatalf("unexpected DSP chain calls: %s", s)
	}
}

func TestCrossfadeBetweenMPVPlayersPreservesVolume(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeAudioRunner{}
	eng := NewEngine(config.Config{ConfigDir: dir, MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.crossfadeDuration = 10 * time.Millisecond
	eng.crossfadeSteps = 4

	if err := eng.SaveSourceVolumes(map[string]SourceVolumeRecord{
		"mpv": {Volume: 85, Muted: false},
	}); err != nil {
		t.Fatal(err)
	}

	yt := &fakeYT{playing: true, vol: 90, liveVol: 90}
	rad := &fakeRadio{playing: true, vol: 80, liveVol: 0}
	loc := &fakeLocal{playing: false, vol: 75, liveVol: 75}
	eng.SetPlayers(yt, rad, loc)

	// Stub active source checks and pactl sink-inputs to isolate player volume + mpv record preservation
	eng.activeSourcesFn = func(_ context.Context, _ []SinkInput) []string {
		var out []string
		if yt.playing {
			out = append(out, "youtube")
		}
		if rad.playing {
			out = append(out, "radio")
		}
		if loc.playing {
			out = append(out, "local")
		}
		return out
	}
	eng.stillActiveFn = func(_ context.Context, src string, _ bool) bool {
		switch src {
		case "youtube":
			return yt.playing
		case "radio":
			return rad.playing
		case "local":
			return loc.playing
		default:
			return false
		}
	}

	// 1. youtube -> radio (MockMode=false path exercised via fakeAudioRunner returning 0 inputs fast)
	// Temporarily disable ensureMPVPlaybackVolume's 3s wait by using MockMode=false with StopPlayer updating fake state,
	// and verify yt.vol stays 90 while rad.liveVol reaches 80 and mpv saved record stays 85.
	eng.cfg.MockMode = true
	eng.liveSetVolFn = nil
	// Exercise non-mock setLiveSourceVolume by running direct live calls via non-mock mode with 2 rounds matched:
	eng.cfg.MockMode = false
	runner.mu.Lock()
	eng.runner = &fakeAudioRunnerWithMPVSink{}
	runner.mu.Unlock()

	eng.RunCrossfadeSwitch(context.Background(), "youtube", "radio", true, rad.Volume())
	if yt.Volume() != 90 {
		t.Fatalf("outgoing youtube Volume() was clobbered: got %d, want 90", yt.Volume())
	}
	if rad.liveVol != 80 {
		t.Fatalf("incoming radio liveVol expected 80, got %d", rad.liveVol)
	}
	if got := eng.LoadSourceVolumes()["mpv"].Volume; got != 85 {
		t.Fatalf("saved mpv volume expected 85, got %d", got)
	}

	// 2. radio -> youtube
	yt.playing = true
	yt.liveVol = 0
	eng.RunCrossfadeSwitch(context.Background(), "radio", "youtube", true, yt.Volume())
	if rad.Volume() != 80 {
		t.Fatalf("outgoing radio Volume() was clobbered: got %d, want 80", rad.Volume())
	}
	if yt.liveVol != 90 {
		t.Fatalf("incoming youtube liveVol expected 90, got %d", yt.liveVol)
	}

	// 3. youtube -> local
	loc.playing = true
	loc.liveVol = 0
	eng.RunCrossfadeSwitch(context.Background(), "youtube", "local", true, loc.Volume())
	if yt.Volume() != 90 {
		t.Fatalf("outgoing youtube Volume() was clobbered: got %d, want 90", yt.Volume())
	}
	if loc.liveVol != 75 {
		t.Fatalf("incoming local liveVol expected 75, got %d", loc.liveVol)
	}
}

type fakeAudioRunnerWithMPVSink struct{}

func (f *fakeAudioRunnerWithMPVSink) Run(_ context.Context, args []string, _ platform.CmdOptions) platform.CmdResult {
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "pactl list sink-inputs") {
		return platform.CmdResult{
			Code:   0,
			Stdout: "Sink Input #99\n\tMute: no\n\tVolume: front-left: 55705 /  85% / -4.23 dB,   front-right: 55705 /  85% / -4.23 dB\n\tProperties:\n\t\tapplication.name = \"mpv\"\n",
		}
	}
	return platform.CmdResult{Code: 0}
}

func (f *fakeAudioRunnerWithMPVSink) RunShell(context.Context, string, platform.CmdOptions) platform.CmdResult {
	return platform.CmdResult{}
}

func (f *fakeAudioRunnerWithMPVSink) Stream(context.Context, string, platform.CmdOptions, func(string) error) (int, error) {
	return 0, nil
}

func startMockMPDServer(t *testing.T, initialState, artist, title string) (string, func() []string, func(string)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	state := initialState
	var cmds []string

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("OK MPD 0.23.5\n"))
				r := bufio.NewReader(c)
				inList := false
				var batch []string
				execCmd := func(line string) {
					mu.Lock()
					cmds = append(cmds, line)
					curState := state
					switch {
					case line == "stop":
						state = "stop"
					case line == "play":
						state = "play"
					case line == "pause 1":
						state = "pause"
					}
					mu.Unlock()

					switch line {
					case "status":
						_, _ = c.Write([]byte("state: " + curState + "\n"))
					case "currentsong":
						if artist != "" {
							_, _ = c.Write([]byte("Artist: " + artist + "\n"))
						}
						if title != "" {
							_, _ = c.Write([]byte("Title: " + title + "\n"))
						}
					}
				}
				for {
					raw, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line := strings.TrimSpace(raw)
					if line == "command_list_begin" {
						inList = true
						batch = nil
						continue
					}
					if line == "command_list_end" {
						for _, b := range batch {
							execCmd(b)
						}
						inList = false
						_, _ = c.Write([]byte("OK\n"))
						continue
					}
					if inList {
						batch = append(batch, line)
						continue
					}
					execCmd(line)
					_, _ = c.Write([]byte("OK\n"))
				}
			}(conn)
		}
	}()

	t.Cleanup(func() { _ = ln.Close() })
	getCmds := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), cmds...)
	}
	setState := func(s string) {
		mu.Lock()
		state = s
		mu.Unlock()
	}
	return ln.Addr().String(), getCmds, setState
}

func TestMPDSourceMatchingLabelsAndWirePlumber(t *testing.T) {
	cases := []struct {
		app, media, node string
		want             string
	}{
		{"Music Player Daemon", "", "", "dlna"},
		{"mpd", "", "", "dlna"},
		{"ALSA plug-in [mpd]", "", "", "dlna"},
		{"", "", "mpd.output", "dlna"},
		{"mpv", "mpv-youtube", "", "mpv"},
		{"gmediarender", "", "", "dlna"},
	}
	for _, tc := range cases {
		if got := matchSourceKey(tc.app, tc.media, tc.node, "", "", false); got != tc.want {
			t.Fatalf("matchSourceKey(%q, %q, %q) = %q, want %q", tc.app, tc.media, tc.node, got, tc.want)
		}
	}

	items := buildActiveStreams([]SinkInput{
		{ID: 1, SourceKey: "dlna", AppName: "Music Player Daemon", Corked: false, Audible: true},
		{ID: 2, SourceKey: "dlna", MediaName: "gmediarender", Corked: false, Audible: true},
	})
	if len(items) != 2 {
		t.Fatalf("expected 2 streams, got %d", len(items))
	}
	if items[0].Name != "DLNA / UPnP (upmpdcli / MPD)" {
		t.Fatalf("unexpected MPD stream label: %q", items[0].Name)
	}
	if items[1].Name != "DLNA / UPnP (GMediaRender)" {
		t.Fatalf("unexpected GMediaRender stream label: %q", items[1].Name)
	}

	dir := t.TempDir()
	propsPath := filepath.Join(dir, "stream-properties")
	if err := os.WriteFile(propsPath, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(config.Config{ConfigDir: dir, MockMode: false}, &fakeAudioRunner{}, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.streamPropsFile = propsPath
	eng.hasCmd = func(name string) bool { return name == "mpd" || name == "upmpdcli" }

	eng.syncWirePlumberSourceProperties("dlna", 77, false, []SinkInput{
		{ID: 1, SourceKey: "dlna", AppName: "Music Player Daemon"},
	})
	raw, err := os.ReadFile(propsPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, `Output/Audio:application.name:Music\sPlayer\sDaemon=`) || !strings.Contains(content, `"volume":0.770000`) {
		t.Fatalf("expected MPD WirePlumber property written, got:\n%s", content)
	}
	if strings.Contains(content, `Output/Audio:media.name:gmediarender=`) {
		t.Fatalf("did not expect gmediarender appended when only MPD is present, got:\n%s", content)
	}
}

func TestMPDTransportControlAndFallback(t *testing.T) {
	addr, getCmds, setState := startMockMPDServer(t, "play", "IU", "Through the Night")

	runner := &fakeAudioRunner{
		handler: func(cmd string) platform.CmdResult {
			if cmd == "pactl list sink-inputs" {
				return platform.CmdResult{
					Code:   0,
					Stdout: "Sink Input #7\n\tMute: no\n\tCorked: no\n\tVolume: front-left: 65536 / 100%\n\t\tapplication.name = \"Music Player Daemon\"\n",
				}
			}
			return platform.CmdResult{Code: 0}
		},
	}
	eng := NewEngine(config.Config{ConfigDir: t.TempDir(), MockMode: false}, runner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	eng.mpdAddr = addr
	eng.mpdAddrExplicit = true
	eng.hasCmd = func(name string) bool { return name == "mpd" }

	// Playing with track info
	sources := []AudioSourceInfo{{ID: "dlna", Active: true}}
	tr := eng.GetTransportStatus(context.Background(), sources)
	if tr.ActiveSource != "dlna" || tr.State != "playing" || tr.Title != "IU - Through the Night" || !tr.CanPause || !tr.CanStop {
		t.Fatalf("unexpected MPD playing transport: %+v", tr)
	}

	// Pause via ControlTransport sends MPD pause 1
	if _, err := eng.ControlTransport(context.Background(), "pause"); err != nil {
		t.Fatalf("expected pause ok, got %v", err)
	}

	// Paused with no active sink-inputs still shows DLNA paused
	setState("pause")
	trPaused := eng.GetTransportStatus(context.Background(), nil)
	if trPaused.ActiveSource != "dlna" || trPaused.State != "paused" || !trPaused.CanPlay || trPaused.CanPause {
		t.Fatalf("unexpected MPD paused transport: %+v", trPaused)
	}

	// Play resumes via MPD play
	if _, err := eng.ControlTransport(context.Background(), "play"); err != nil {
		t.Fatalf("expected play ok, got %v", err)
	}

	// stopSourceForSwitch sends MPD stop without restarting gmediarender
	eng.stopSourceForSwitch(context.Background(), "dlna")
	cmdsJoined := strings.Join(getCmds(), "|")
	for _, want := range []string{"pause 1", "play", "stop"} {
		if !strings.Contains(cmdsJoined, want) {
			t.Fatalf("expected MPD command %q in %q", want, cmdsJoined)
		}
	}
	runner.mu.Lock()
	for _, c := range runner.calls {
		if strings.Contains(c, "restart gmediarender.service") {
			runner.mu.Unlock()
			t.Fatalf("did not expect gmediarender restart when MPD stop succeeded: %v", runner.calls)
		}
	}
	runner.mu.Unlock()

	// Fallback when MPD is unreachable: pause -> 400, stop -> restarts active gmediarender.service
	fallbackRunner := &fakeAudioRunner{
		handler: func(cmd string) platform.CmdResult {
			switch cmd {
			case "pactl list sink-inputs":
				return platform.CmdResult{
					Code:   0,
					Stdout: "Sink Input #8\n\tMute: no\n\tCorked: no\n\tVolume: front-left: 65536 / 100%\n\t\tmedia.name = \"gmediarender\"\n",
				}
			case "rc-service --user mpd status":
				return platform.CmdResult{Code: 3, Stdout: " * status: stopped\n"}
			case "rc-service --user gmediarender status":
				return platform.CmdResult{Code: 0, Stdout: " * status: started\n"}
			default:
				return platform.CmdResult{Code: 0}
			}
		},
	}
	engUnreach := NewEngine(config.Config{ConfigDir: t.TempDir(), MockMode: false}, fallbackRunner, config.SetupLogger("ERROR", &bytes.Buffer{}))
	engUnreach.mpdAddr = "127.0.0.1:1"
	engUnreach.mpdAddrExplicit = false
	engUnreach.hasCmd = func(string) bool { return false }

	if _, err := engUnreach.ControlTransport(context.Background(), "pause"); err == nil {
		t.Fatal("expected error on DLNA pause when MPD is unreachable")
	}
	if _, err := engUnreach.ControlTransport(context.Background(), "stop"); err != nil {
		t.Fatalf("expected stop fallback ok, got %v", err)
	}
	fallbackRunner.mu.Lock()
	foundGMR := false
	for _, c := range fallbackRunner.calls {
		if c == "rc-service --user gmediarender restart" {
			foundGMR = true
			break
		}
	}
	fallbackRunner.mu.Unlock()
	if !foundGMR {
		t.Fatalf("expected gmediarender restart fallback, got %v", fallbackRunner.calls)
	}
}

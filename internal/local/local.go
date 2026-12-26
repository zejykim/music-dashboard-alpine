package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

const (
	DefaultMPVSocket = "/tmp/mpv-local.sock"
	PlaylistTmpFile  = "/tmp/music-dashboard-local-playlist.m3u8"
	USBHelperPath    = "/usr/local/sbin/music-dashboard-usb-mount"
	MaxQueueAdd      = 2000
)

var (
	devNameRegex     = regexp.MustCompile(`^[a-zA-Z0-9_-]{2,32}$`)
	defaultMountRoot = []string{"/media", "/mnt", "/run/media"}
	audioExtensions  = map[string]struct{}{
		".flac": {}, ".wav": {}, ".mp3": {}, ".m4a": {}, ".aac": {},
		".ogg": {}, ".opus": {}, ".wma": {}, ".aiff": {}, ".aif": {},
		".alac": {}, ".ape": {}, ".wv": {}, ".dsf": {}, ".dff": {},
	}
	ignoredDirNames = map[string]struct{}{
		"system volume information": {},
		"$recycle.bin":              {},
		"@eadir":                    {},
		"@tmp":                      {},
		"lost+found":                {},
		"recycler":                  {},
	}
)

// AudioCoordinator decouples local from internal/audio to avoid import cycles.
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

type Track struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	Ext       string `json:"ext"`
	Size      int64  `json:"size"`
	SizeLabel string `json:"size_label"`
}

type USBDevice struct {
	Dev        string `json:"dev"`
	Label      string `json:"label"`
	FSType     string `json:"fstype"`
	Size       string `json:"size"`
	Mountpoint string `json:"mountpoint"`
	Mounted    bool   `json:"mounted"`
	Removable  bool   `json:"removable"`
}

type Breadcrumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type FolderEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type LocalStatus struct {
	IsPlaying    bool    `json:"is_playing"`
	IsPaused     bool    `json:"is_paused"`
	CurrentIndex int     `json:"current_index"`
	CurrentTrack *Track  `json:"current_track"`
	Position     float64 `json:"position"`
	Duration     float64 `json:"duration"`
	Volume       int     `json:"volume"`
	Shuffle      bool    `json:"shuffle"`
	Repeat       string  `json:"repeat"`
	Queue        []Track `json:"queue"`
}

// Manager manages USB storage inspection, safe browsing, and local mpv playlist playback.
type Manager struct {
	cfg           config.Config
	runner        platform.CmdRunner
	ipc           *platform.MpvIPC
	usbHelperPath string
	playlistFile  string
	logger        *slog.Logger

	playMu sync.Mutex

	mu           sync.Mutex
	audio        AudioCoordinator
	proc         *exec.Cmd
	procWait     chan error
	mockRunning  bool
	queue        []Track
	currentIndex int
	isPaused     bool
	volume       int
	shuffle      bool
	repeatMode   string
	lastPlayedAt int64
	mockPosition float64
}

// NewManager constructs a local music Manager.
func NewManager(cfg config.Config, runner platform.CmdRunner, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:           cfg,
		runner:        runner,
		ipc:           platform.NewMpvIPC(DefaultMPVSocket, cfg.MockMode),
		usbHelperPath: USBHelperPath,
		playlistFile:  PlaylistTmpFile,
		logger:        logger,
		queue:         []Track{},
		currentIndex:  -1,
		volume:        100,
		repeatMode:    "off",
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

// RegisterRoutes mounts all 16 /api/local endpoints onto mux.
func (m *Manager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/local/devices", m.handleDevices)
	mux.Handle("POST /api/local/mount",
		platform.RequireCap(m.cfg.Capabilities, config.CapUSBMountControl)(http.HandlerFunc(m.handleMount)),
	)
	mux.Handle("POST /api/local/unmount",
		platform.RequireCap(m.cfg.Capabilities, config.CapUSBMountControl)(http.HandlerFunc(m.handleUnmount)),
	)
	mux.HandleFunc("GET /api/local/browse", m.handleBrowse)
	mux.HandleFunc("GET /api/local/status", m.handleStatus)
	mux.HandleFunc("POST /api/local/play", m.handlePlay)
	mux.HandleFunc("POST /api/local/pause", m.handlePause)
	mux.HandleFunc("POST /api/local/stop", m.handleStop)
	mux.HandleFunc("POST /api/local/next", m.handleNext)
	mux.HandleFunc("POST /api/local/prev", m.handlePrev)
	mux.HandleFunc("POST /api/local/seek", m.handleSeek)
	mux.HandleFunc("POST /api/local/volume", m.handleVolume)
	mux.HandleFunc("POST /api/local/mode", m.handleMode)
	mux.HandleFunc("POST /api/local/queue/jump", m.handleQueueJump)
	mux.HandleFunc("POST /api/local/queue/remove", m.handleQueueRemove)
	mux.HandleFunc("POST /api/local/queue/clear", m.handleQueueClear)
}

func resolveRealPath(raw string) string {
	abs, err := filepath.Abs(raw)
	if err != nil {
		abs = filepath.Clean(raw)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return filepath.Clean(abs)
}

func (m *Manager) getAllowedRoots() []string {
	var roots []string
	customEnv := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_LOCAL_DIRS"))
	if customEnv != "" {
		for _, entry := range strings.Split(customEnv, string(os.PathListSeparator)) {
			entry = strings.TrimSpace(entry)
			if entry != "" {
				roots = append(roots, resolveRealPath(entry))
			}
		}
	}
	for _, base := range defaultMountRoot {
		if _, err := os.Stat(base); err == nil || runtime.GOOS != "windows" {
			roots = append(roots, resolveRealPath(base))
		}
	}
	if runtime.GOOS == "windows" && customEnv == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			roots = append(roots, resolveRealPath(home))
		}
	}

	seen := make(map[string]struct{}, len(roots))
	unique := make([]string, 0, len(roots))
	for _, r := range roots {
		if _, ok := seen[r]; !ok {
			seen[r] = struct{}{}
			unique = append(unique, r)
		}
	}
	return unique
}

func isUnderRoot(target, root string) bool {
	t := filepath.Clean(target)
	r := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		t = strings.ToLower(t)
		r = strings.ToLower(r)
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (m *Manager) resolveSafePath(rawPath string) (string, string, error) {
	if rawPath == "" {
		return "", "", platform.ErrBadRequest("경로를 입력해주세요.")
	}
	if strings.ContainsRune(rawPath, '\x00') {
		return "", "", platform.ErrBadRequest("잘못된 경로입니다.")
	}

	// Check cleaned absolute path first so non-existent traversal like <root>/../../etc/passwd yields 403.
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", "", platform.ErrForbidden("허용된 USB/로컬 미디어 저장소 경로가 아닙니다.")
	}
	cleaned := filepath.Clean(absPath)
	roots := m.getAllowedRoots()
	underCleaned := false
	for _, r := range roots {
		if isUnderRoot(cleaned, r) {
			underCleaned = true
			break
		}
	}
	if !underCleaned {
		return "", "", platform.ErrForbidden("허용된 USB/로컬 미디어 저장소 경로가 아닙니다.")
	}

	realTarget := resolveRealPath(cleaned)
	for _, r := range roots {
		if isUnderRoot(realTarget, r) {
			return realTarget, r, nil
		}
	}
	return "", "", platform.ErrForbidden("허용된 USB/로컬 미디어 저장소 경로가 아닙니다.")
}

func isAudioFilename(name string) bool {
	_, ok := audioExtensions[strings.ToLower(filepath.Ext(name))]
	return ok
}

func isIgnoredDirName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	_, ok := ignoredDirNames[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

func naturalLess(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ra, rb := a[ia], b[ib]
		da, db := unicode.IsDigit(rune(ra)), unicode.IsDigit(rune(rb))
		if da && db {
			ja := ia
			for ja < len(a) && unicode.IsDigit(rune(a[ja])) {
				ja++
			}
			jb := ib
			for jb < len(b) && unicode.IsDigit(rune(b[jb])) {
				jb++
			}
			na, errA := strconv.ParseUint(a[ia:ja], 10, 64)
			nb, errB := strconv.ParseUint(b[ib:jb], 10, 64)
			if errA == nil && errB == nil && na != nb {
				return na < nb
			}
			ia, ib = ja, jb
			continue
		}
		la := strings.ToLower(string(ra))
		lb := strings.ToLower(string(rb))
		if la != lb {
			return la < lb
		}
		ia++
		ib++
	}
	return len(a) < len(b)
}

func formatBytes(size int64) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	v := float64(size)
	for _, unit := range []string{"KB", "MB", "GB", "TB"} {
		v /= 1024.0
		if v < 1024.0 || unit == "TB" {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return fmt.Sprintf("%d B", size)
}

func (m *Manager) collectAudioFiles(paths []string, maxFiles int) ([]Track, error) {
	collected := make([]Track, 0)
	seen := make(map[string]struct{})

	addFile := func(filePath string) {
		if len(collected) >= maxFiles {
			return
		}
		if _, dup := seen[filePath]; dup || !isAudioFilename(filePath) {
			return
		}
		info, err := os.Stat(filePath)
		if err != nil || info.IsDir() {
			return
		}
		seen[filePath] = struct{}{}
		fname := filepath.Base(filePath)
		parent := filepath.Base(filepath.Dir(filePath))
		if parent == "" || parent == "." {
			parent = "/"
		}
		ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(fname)), ".")
		collected = append(collected, Track{
			Path:      filePath,
			Name:      fname,
			Folder:    parent,
			Ext:       ext,
			Size:      info.Size(),
			SizeLabel: formatBytes(info.Size()),
		})
	}

	var walkDir func(dir string)
	walkDir = func(dir string) {
		if len(collected) >= maxFiles {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var dirs []string
		var files []string
		for _, ent := range entries {
			if ent.Type()&fs.ModeSymlink != 0 {
				continue
			}
			name := ent.Name()
			if ent.IsDir() {
				if !isIgnoredDirName(name) {
					dirs = append(dirs, name)
				}
			} else if !strings.HasPrefix(name, ".") {
				files = append(files, name)
			}
		}
		sort.Slice(dirs, func(i, j int) bool { return naturalLess(dirs[i], dirs[j]) })
		sort.Slice(files, func(i, j int) bool { return naturalLess(files[i], files[j]) })

		for _, fname := range files {
			addFile(filepath.Join(dir, fname))
			if len(collected) >= maxFiles {
				return
			}
		}
		for _, dname := range dirs {
			walkDir(filepath.Join(dir, dname))
			if len(collected) >= maxFiles {
				return
			}
		}
	}

	for _, raw := range paths {
		safePath, _, err := m.resolveSafePath(raw)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(safePath)
		if err != nil {
			return nil, platform.ErrNotFound(fmt.Sprintf("경로를 찾을 수 없습니다: %s", raw))
		}
		if !info.IsDir() {
			addFile(safePath)
		} else {
			walkDir(safePath)
			if len(collected) >= maxFiles {
				return collected, nil
			}
		}
	}
	return collected, nil
}

func (m *Manager) isRunningLocked() bool {
	if m.cfg.MockMode {
		return m.mockRunning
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

func (m *Manager) CurrentTrackName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.isRunningLocked() || m.currentIndex < 0 || m.currentIndex >= len(m.queue) {
		return ""
	}
	return m.queue[m.currentIndex].Name
}

func (m *Manager) LastPlayedAt() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastPlayedAt
}

func (m *Manager) HasResumableQueue() (bool, string, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.currentIndex >= 0 && m.currentIndex < len(m.queue) {
		return true, m.queue[m.currentIndex].Name, m.currentIndex
	}
	return false, "", -1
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
	if !m.cfg.MockMode {
		_ = m.ipc.SetProperty(ctx, "volume", vol)
	}
}

// SetLiveVolume adjusts the active local mpv IPC volume without mutating m.volume.
func (m *Manager) SetLiveVolume(ctx context.Context, vol int) {
	if vol < 0 {
		vol = 0
	} else if vol > 100 {
		vol = 100
	}
	if !m.cfg.MockMode {
		_ = m.ipc.SetProperty(ctx, "volume", vol)
	}
}

// Stop terminates local mpv playback and cleans IPC socket.
func (m *Manager) Stop(ctx context.Context) {
	m.mu.Lock()
	proc := m.proc
	waitCh := m.procWait
	m.proc = nil
	m.procWait = nil
	m.mockRunning = false
	m.isPaused = false
	m.mockPosition = 0
	m.mu.Unlock()

	if !m.cfg.MockMode {
		m.ipc.StopProcess(ctx, proc, waitCh, m.runner, "input-ipc-server="+DefaultMPVSocket)
	}
}

func (m *Manager) writeM3U8Playlist(tracks []Track) {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, t := range tracks {
		b.WriteString(t.Path)
		b.WriteByte('\n')
	}
	_ = os.WriteFile(m.playlistFile, []byte(b.String()), 0o644)
}

func (m *Manager) launchLocalMPV(ctx context.Context, startIndex int, crossfadeFrom string) error {
	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return platform.ErrBadRequest("재생할 음원 파일이 없습니다.")
	}
	if startIndex < 0 {
		startIndex = 0
	} else if startIndex >= len(m.queue) {
		startIndex = len(m.queue) - 1
	}
	m.currentIndex = startIndex
	m.isPaused = false
	m.lastPlayedAt = time.Now().Unix()
	m.mockPosition = 0

	if m.cfg.MockMode {
		m.mockRunning = true
		m.mu.Unlock()
		return nil
	}

	queueCopy := append([]Track(nil), m.queue...)
	targetVol := m.volume
	shuffle := m.shuffle
	repeat := m.repeatMode
	curName := queueCopy[startIndex].Name
	m.mu.Unlock()

	m.writeM3U8Playlist(queueCopy)

	ac := m.coordinator()
	if crossfadeFrom != "linein" && ac != nil {
		ac.SuspendLineInForDigital(ctx, true)
	}

	mpvMuted := false
	if ac != nil {
		mpvMuted = ac.IsMPVMuted()
	}
	if crossfadeFrom != "" && ac != nil {
		ac.SetCurrentCrossfadeTarget("local")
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
		fmt.Sprintf("--playlist-start=%d", startIndex),
		fmt.Sprintf("--title=mpv-local - %s", curName),
	}
	if mpvMuted {
		mpvArgs = append(mpvArgs, "--mute=yes")
	}
	if shuffle {
		mpvArgs = append(mpvArgs, "--shuffle")
	}
	switch repeat {
	case "one":
		mpvArgs = append(mpvArgs, "--loop-file=inf")
	case "all":
		mpvArgs = append(mpvArgs, "--loop-playlist=inf")
	}
	mpvArgs = append(mpvArgs, fmt.Sprintf("--playlist=%s", m.playlistFile))

	cmd := exec.Command("mpv", mpvArgs...)
	if err := cmd.Start(); err != nil {
		if crossfadeFrom != "" && ac != nil {
			ac.SetCurrentCrossfadeTarget("")
		}
		return platform.ErrInternal(fmt.Sprintf("로컬 음원 재생 엔진 구동에 실패했습니다: %v", err))
	}

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
		close(waitCh)
	}()

	m.mu.Lock()
	m.proc = cmd
	m.procWait = waitCh
	m.mu.Unlock()

	for i := 0; i < 25; i++ {
		select {
		case <-waitCh:
			m.Stop(context.Background())
			return platform.ErrInternal("로컬 음원 재생 엔진 구동에 실패했습니다.")
		default:
		}
		if _, err := os.Stat(DefaultMPVSocket); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	time.Sleep(250 * time.Millisecond)
	select {
	case <-waitCh:
		m.Stop(context.Background())
		return platform.ErrInternal("로컬 음원 재생 엔진 구동에 실패했습니다.")
	default:
	}

	if crossfadeFrom != "" && ac != nil {
		ac.StartCrossfadeSwitch(ctx, crossfadeFrom, "local", true, targetVol)
	}
	return nil
}

type lsblkNode struct {
	Name       string      `json:"name"`
	KName      string      `json:"kname"`
	Label      string      `json:"label"`
	FSType     string      `json:"fstype"`
	Size       string      `json:"size"`
	Mountpoint string      `json:"mountpoint"`
	Tran       string      `json:"tran"`
	RM         any         `json:"rm"`
	Hotplug    any         `json:"hotplug"`
	Type       string      `json:"type"`
	Children   []lsblkNode `json:"children"`
}

func asBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "1" || strings.EqualFold(b, "true")
	case float64:
		return b != 0
	default:
		return false
	}
}

func walkLsblkUSB(nodes []lsblkNode, parentUSB bool) []USBDevice {
	var devices []USBDevice
	for _, node := range nodes {
		tran := strings.ToLower(strings.TrimSpace(node.Tran))
		nodeType := strings.ToLower(strings.TrimSpace(node.Type))
		isUSB := parentUSB || tran == "usb" || (nodeType == "disk" && (asBool(node.RM) || asBool(node.Hotplug)))
		fstype := strings.TrimSpace(node.FSType)
		mountpoint := strings.TrimSpace(node.Mountpoint)
		name := strings.TrimSpace(node.Name)
		if name == "" {
			name = strings.TrimSpace(node.KName)
		}

		if isUSB && fstype != "" && (nodeType == "part" || nodeType == "disk") {
			if mountpoint != "/" && mountpoint != "/boot" && mountpoint != "/boot/firmware" && mountpoint != "[SWAP]" {
				label := strings.TrimSpace(node.Label)
				if label == "" {
					label = name
				}
				devices = append(devices, USBDevice{
					Dev:        name,
					Label:      label,
					FSType:     fstype,
					Size:       strings.TrimSpace(node.Size),
					Mountpoint: mountpoint,
					Mounted:    mountpoint != "",
					Removable:  true,
				})
			}
		}
		if len(node.Children) > 0 {
			devices = append(devices, walkLsblkUSB(node.Children, isUSB)...)
		}
	}
	return devices
}

// ListDevices lists mounted local directories and USB block devices.
func (m *Manager) ListDevices(ctx context.Context) []USBDevice {
	devices := []USBDevice{}
	seenMounts := make(map[string]struct{})

	customEnv := strings.TrimSpace(os.Getenv("MUSIC_DASHBOARD_LOCAL_DIRS"))
	if customEnv != "" {
		for idx, entry := range strings.Split(customEnv, string(os.PathListSeparator)) {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			if info, err := os.Stat(entry); err == nil && info.IsDir() {
				real := resolveRealPath(entry)
				seenMounts[real] = struct{}{}
				label := filepath.Base(real)
				if label == "" {
					label = real
				}
				devices = append(devices, USBDevice{
					Dev:        fmt.Sprintf("dir%d", idx),
					Label:      label,
					FSType:     "local",
					Size:       "",
					Mountpoint: real,
					Mounted:    true,
					Removable:  false,
				})
			}
		}
	}

	if m.cfg.MockMode {
		if len(devices) == 0 {
			home, _ := os.UserHomeDir()
			mnt := home
			if home != "" {
				music := filepath.Join(home, "Music")
				if info, err := os.Stat(music); err == nil && info.IsDir() {
					mnt = music
				}
			}
			devices = append(devices, USBDevice{
				Dev:        "sda1",
				Label:      "USB Audio (Mock)",
				FSType:     "exfat",
				Size:       "64G",
				Mountpoint: resolveRealPath(mnt),
				Mounted:    true,
				Removable:  true,
			})
		}
		return devices
	}

	res := m.runner.Run(ctx, []string{"lsblk", "-J", "-o", "NAME,KNAME,LABEL,FSTYPE,SIZE,MOUNTPOINT,TRAN,RM,HOTPLUG,TYPE"}, platform.CmdOptions{Timeout: 5 * time.Second})
	if res.Code == 0 && res.Stdout != "" {
		var parsed struct {
			Blockdevices []lsblkNode `json:"blockdevices"`
		}
		if err := json.Unmarshal([]byte(res.Stdout), &parsed); err != nil {
			m.logger.Warn("failed to parse lsblk output", "error", err)
		} else {
			for _, dev := range walkLsblkUSB(parsed.Blockdevices, false) {
				if dev.Mountpoint != "" {
					seenMounts[resolveRealPath(dev.Mountpoint)] = struct{}{}
				}
				devices = append(devices, dev)
			}
		}
	}

	for _, base := range defaultMountRoot {
		info, err := os.Stat(base)
		if err != nil || !info.IsDir() {
			continue
		}
		cands := []string{base}
		if ents, err := os.ReadDir(base); err == nil {
			sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
			for _, ent := range ents {
				if !ent.IsDir() {
					continue
				}
				sub := filepath.Join(base, ent.Name())
				cands = append(cands, sub)
				if base == "/media" {
					if nested, err := os.ReadDir(sub); err == nil {
						sort.Slice(nested, func(i, j int) bool { return nested[i].Name() < nested[j].Name() })
						for _, n := range nested {
							if n.IsDir() {
								cands = append(cands, filepath.Join(sub, n.Name()))
							}
						}
					}
				}
			}
		}
		for _, cand := range cands {
			realCand := resolveRealPath(cand)
			if _, seen := seenMounts[realCand]; seen {
				continue
			}
			if realCand == "/media" || realCand == "/media/musicbox" || realCand == "/mnt" || realCand == "/run/media" {
				continue
			}
			if isMountPoint(realCand) {
				seenMounts[realCand] = struct{}{}
				devices = append(devices, USBDevice{
					Dev:        filepath.Base(realCand),
					Label:      filepath.Base(realCand),
					FSType:     "mounted",
					Size:       "",
					Mountpoint: realCand,
					Mounted:    true,
					Removable:  false,
				})
			}
		}
	}

	return devices
}

func (m *Manager) pruneQueueTracks(ctx context.Context, removedRoot string) bool {
	normRoot := ""
	if removedRoot != "" {
		normRoot = resolveRealPath(removedRoot)
	}

	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return false
	}

	prevCurPath := ""
	if m.currentIndex >= 0 && m.currentIndex < len(m.queue) {
		prevCurPath = m.queue[m.currentIndex].Path
	}

	remaining := make([]Track, 0, len(m.queue))
	for _, tr := range m.queue {
		if tr.Path == "" {
			continue
		}
		if _, err := os.Stat(tr.Path); err != nil {
			continue
		}
		if normRoot != "" && isUnderRoot(resolveRealPath(tr.Path), normRoot) {
			continue
		}
		remaining = append(remaining, tr)
	}

	if len(remaining) == len(m.queue) {
		m.mu.Unlock()
		return false
	}

	curRemoved := prevCurPath != ""
	for _, tr := range remaining {
		if tr.Path == prevCurPath {
			curRemoved = false
			break
		}
	}

	m.queue = remaining
	if len(m.queue) == 0 {
		m.currentIndex = -1
		running := m.isRunningLocked()
		m.isPaused = false
		m.mu.Unlock()
		if running {
			m.Stop(ctx)
		}
		return true
	}

	if curRemoved {
		running := m.isRunningLocked()
		m.currentIndex = 0
		m.mu.Unlock()
		if running {
			m.Stop(ctx)
		}
		return true
	}

	if prevCurPath != "" {
		newIdx := 0
		for i, tr := range m.queue {
			if tr.Path == prevCurPath {
				newIdx = i
				break
			}
		}
		m.currentIndex = newIdx
	}
	queueCopy := append([]Track(nil), m.queue...)
	m.mu.Unlock()

	if !m.cfg.MockMode {
		m.writeM3U8Playlist(queueCopy)
	}
	return true
}

// Browse lists directories and audio files under path (or the first mounted device when empty).
func (m *Manager) Browse(ctx context.Context, rawPath string) (map[string]any, error) {
	devices := m.ListDevices(ctx)
	var mounted []USBDevice
	for _, d := range devices {
		if d.Mounted && d.Mountpoint != "" {
			mounted = append(mounted, d)
		}
	}

	if rawPath == "" {
		if len(mounted) > 0 {
			rawPath = mounted[0].Mountpoint
		} else {
			return map[string]any{
				"path":        "",
				"root":        "",
				"parent":      nil,
				"breadcrumbs": []Breadcrumb{},
				"folders":     []FolderEntry{},
				"files":       []Track{},
			}, nil
		}
	}

	safeDir, matchedRoot, err := m.resolveSafePath(rawPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(safeDir)
	if err != nil || !info.IsDir() {
		return nil, platform.ErrNotFound("폴더를 찾을 수 없습니다.")
	}

	navRoot := matchedRoot
	for _, d := range mounted {
		mp := resolveRealPath(d.Mountpoint)
		if isUnderRoot(safeDir, mp) && len(mp) >= len(navRoot) {
			navRoot = mp
		}
	}

	var parent any = nil
	if safeDir != navRoot {
		cand := filepath.Dir(safeDir)
		if isUnderRoot(cand, navRoot) {
			parent = cand
		}
	}

	rootName := filepath.Base(navRoot)
	if rootName == "" {
		rootName = navRoot
	}
	breadcrumbs := []Breadcrumb{{Name: rootName, Path: navRoot}}
	if rel, err := filepath.Rel(navRoot, safeDir); err == nil && rel != "." {
		acc := navRoot
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			acc = filepath.Join(acc, part)
			breadcrumbs = append(breadcrumbs, Breadcrumb{Name: part, Path: acc})
		}
	}

	entries, err := os.ReadDir(safeDir)
	if err != nil {
		return nil, platform.ErrInternal(fmt.Sprintf("폴더 조회 실패: %v", err))
	}
	sort.Slice(entries, func(i, j int) bool { return naturalLess(entries[i].Name(), entries[j].Name()) })

	folders := []FolderEntry{}
	files := []Track{}
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || ent.Type()&fs.ModeSymlink != 0 {
			continue
		}
		full := filepath.Join(safeDir, name)
		if ent.IsDir() {
			if isIgnoredDirName(name) {
				continue
			}
			folders = append(folders, FolderEntry{Name: name, Path: resolveRealPath(full)})
		} else if isAudioFilename(name) {
			st, err := ent.Info()
			if err != nil {
				continue
			}
			ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(name)), ".")
			files = append(files, Track{
				Path:      resolveRealPath(full),
				Name:      name,
				Folder:    filepath.Base(safeDir),
				Ext:       ext,
				Size:      st.Size(),
				SizeLabel: formatBytes(st.Size()),
			})
		}
	}

	return map[string]any{
		"path":        safeDir,
		"root":        navRoot,
		"parent":      parent,
		"breadcrumbs": breadcrumbs,
		"folders":     folders,
		"files":       files,
	}, nil
}

// GetStatus returns LocalStatus after pruning disappeared queue entries.
func (m *Manager) GetStatus(ctx context.Context) LocalStatus {
	m.pruneQueueTracks(ctx, "")

	m.mu.Lock()
	running := m.isRunningLocked()
	if !running {
		m.mockRunning = false
		m.isPaused = false
	}
	pos := 0.0
	dur := 0.0
	if m.cfg.MockMode && running {
		pos = m.mockPosition
		dur = 180.0
	}
	isPaused := m.isPaused
	vol := m.volume
	m.mu.Unlock()

	if running && !m.cfg.MockMode {
		var wg sync.WaitGroup
		var posV, durV, pauseV, volV, pathV, plPosV any
		wg.Add(6)
		go func() { defer wg.Done(); posV, _ = m.ipc.GetProperty(ctx, "time-pos") }()
		go func() { defer wg.Done(); durV, _ = m.ipc.GetProperty(ctx, "duration") }()
		go func() { defer wg.Done(); pauseV, _ = m.ipc.GetProperty(ctx, "pause") }()
		go func() { defer wg.Done(); volV, _ = m.ipc.GetProperty(ctx, "volume") }()
		go func() { defer wg.Done(); pathV, _ = m.ipc.GetProperty(ctx, "path") }()
		go func() { defer wg.Done(); plPosV, _ = m.ipc.GetProperty(ctx, "playlist-pos") }()
		wg.Wait()

		if f, ok := asFloat(posV); ok {
			pos = f
		}
		if f, ok := asFloat(durV); ok {
			dur = f
		}
		if b, ok := pauseV.(bool); ok {
			isPaused = b
		}
		ac := m.coordinator()
		fading := ac != nil && ac.IsSourceFading("local")
		if !fading {
			if f, ok := asFloat(volV); ok {
				vol = int(f)
			}
		}

		m.mu.Lock()
		m.isPaused = isPaused
		if !fading {
			m.volume = vol
		}
		if pStr, ok := pathV.(string); ok && pStr != "" {
			for i, q := range m.queue {
				if q.Path == pStr {
					m.currentIndex = i
					break
				}
			}
		} else if idxF, ok := asFloat(plPosV); ok {
			idx := int(idxF)
			if idx >= 0 && idx < len(m.queue) {
				m.currentIndex = idx
			}
		}
		m.mu.Unlock()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	curIdx := -1
	var curTrack *Track
	if m.currentIndex >= 0 && m.currentIndex < len(m.queue) {
		curIdx = m.currentIndex
		cp := m.queue[curIdx]
		curTrack = &cp
	}
	queueCopy := append([]Track(nil), m.queue...)
	return LocalStatus{
		IsPlaying:    running,
		IsPaused:     running && m.isPaused,
		CurrentIndex: curIdx,
		CurrentTrack: curTrack,
		Position:     pos,
		Duration:     dur,
		Volume:       m.volume,
		Shuffle:      m.shuffle,
		Repeat:       m.repeatMode,
		Queue:        queueCopy,
	}
}

// Play replaces or appends tracks and optionally starts playback.
func (m *Manager) Play(ctx context.Context, paths []string, mode string, startIndex int) (map[string]any, error) {
	if len(paths) == 0 {
		return nil, platform.ErrBadRequest("재생할 파일 또는 폴더를 선택해주세요.")
	}
	normMode := strings.ToLower(strings.TrimSpace(mode))
	if normMode == "" {
		normMode = "replace"
	}
	if normMode != "replace" && normMode != "append" {
		return nil, platform.ErrBadRequest("유효하지 않은 재생 모드입니다. (replace 또는 append)")
	}

	tracks, err := m.collectAudioFiles(paths, MaxQueueAdd)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, platform.ErrNotFound("선택한 경로에 재생 가능한 오디오 파일이 없습니다.")
	}

	m.playMu.Lock()
	defer m.playMu.Unlock()

	if normMode == "append" {
		m.mu.Lock()
		existing := make(map[string]struct{}, len(m.queue))
		for _, t := range m.queue {
			existing[t.Path] = struct{}{}
		}
		var added []Track
		for _, t := range tracks {
			if _, ok := existing[t.Path]; !ok {
				added = append(added, t)
			}
		}
		if len(added) == 0 {
			qLen := len(m.queue)
			running := m.isRunningLocked()
			m.mu.Unlock()
			return map[string]any{
				"status":       "ok",
				"added_count":  0,
				"queue_length": qLen,
				"is_playing":   running,
				"message":      "이미 재생목록에 포함된 곡입니다.",
			}, nil
		}
		avail := MaxQueueAdd - len(m.queue)
		if avail < 0 {
			avail = 0
		}
		if len(added) > avail {
			added = added[:avail]
		}
		m.queue = append(m.queue, added...)
		if m.currentIndex < 0 && len(m.queue) > 0 {
			m.currentIndex = 0
		}
		running := m.isRunningLocked()
		qLen := len(m.queue)
		queueCopy := append([]Track(nil), m.queue...)
		m.mu.Unlock()

		if running && !m.cfg.MockMode {
			m.writeM3U8Playlist(queueCopy)
			for _, item := range added {
				_, _ = m.ipc.SendCommand(ctx, []any{"loadfile", item.Path, "append"})
			}
		}
		return map[string]any{
			"status":       "ok",
			"added_count":  len(added),
			"queue_length": qLen,
			"is_playing":   running,
			"message":      fmt.Sprintf("%d곡을 재생목록에 추가했습니다.", len(added)),
		}, nil
	}

	// replace mode
	m.mu.Lock()
	m.queue = tracks
	if startIndex < 0 {
		startIndex = 0
	} else if startIndex >= len(m.queue) {
		startIndex = len(m.queue) - 1
	}
	m.mu.Unlock()

	ac := m.coordinator()
	autoSwitch := ac != nil && ac.IsAutoSwitchEnabled()
	crossfadeFrom := ""
	if autoSwitch {
		crossfadeFrom = ac.GetActiveSourceForSwitch(ctx, "local")
	}
	if ac != nil {
		if crossfadeFrom != "youtube" {
			ac.StopPlayer(ctx, "youtube")
		}
		if crossfadeFrom != "radio" {
			ac.StopPlayer(ctx, "radio")
		}
	}
	m.Stop(ctx)

	if autoSwitch && crossfadeFrom != "" && ac != nil {
		if !ac.IsSourceStillActive(ctx, crossfadeFrom, false) {
			crossfadeFrom = ""
		}
	}

	if err := m.launchLocalMPV(ctx, startIndex, crossfadeFrom); err != nil {
		return nil, err
	}

	m.mu.Lock()
	var curTrack *Track
	if m.currentIndex >= 0 && m.currentIndex < len(m.queue) {
		cp := m.queue[m.currentIndex]
		curTrack = &cp
	}
	qLen := len(m.queue)
	m.mu.Unlock()

	return map[string]any{
		"status":        "ok",
		"added_count":   len(tracks),
		"queue_length":  qLen,
		"current_track": curTrack,
		"message":       fmt.Sprintf("%d곡 재생을 시작합니다.", qLen),
	}, nil
}

// PauseToggle toggles pause on active local playback.
func (m *Manager) PauseToggle(ctx context.Context) (bool, error) {
	m.mu.Lock()
	if !m.isRunningLocked() {
		m.mu.Unlock()
		return false, platform.ErrBadRequest("재생 중인 로컬 음악이 없습니다.")
	}
	if m.cfg.MockMode {
		m.isPaused = !m.isPaused
		paused := m.isPaused
		m.mu.Unlock()
		return paused, nil
	}
	m.mu.Unlock()

	_, _ = m.ipc.SendCommand(ctx, []any{"cycle", "pause"})
	if v, err := m.ipc.GetProperty(ctx, "pause"); err == nil {
		if b, ok := v.(bool); ok {
			m.mu.Lock()
			m.isPaused = b
			m.mu.Unlock()
			return b, nil
		}
	}
	m.mu.Lock()
	m.isPaused = !m.isPaused
	paused := m.isPaused
	m.mu.Unlock()
	return paused, nil
}

// NextTrack skips to the next track in the local queue.
func (m *Manager) NextTrack(ctx context.Context) (map[string]any, error) {
	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return nil, platform.ErrBadRequest("재생목록이 비어 있습니다.")
	}
	running := m.isRunningLocked()
	nextIdx := (m.currentIndex + 1) % len(m.queue)
	if !running {
		m.mu.Unlock()
		if err := m.launchLocalMPV(ctx, nextIdx, ""); err != nil {
			return nil, err
		}
		m.mu.Lock()
		cp := m.queue[m.currentIndex]
		idx := m.currentIndex
		m.mu.Unlock()
		return map[string]any{"status": "ok", "current_index": idx, "current_track": cp}, nil
	}
	if m.cfg.MockMode {
		m.currentIndex = nextIdx
		m.lastPlayedAt = time.Now().Unix()
		cp := m.queue[nextIdx]
		m.mu.Unlock()
		return map[string]any{"status": "ok", "current_index": nextIdx, "current_track": cp}, nil
	}
	m.mu.Unlock()

	_, _ = m.ipc.SendCommand(ctx, []any{"playlist-next", "force"})
	time.Sleep(150 * time.Millisecond)
	st := m.GetStatus(ctx)
	return map[string]any{"status": "ok", "current_index": st.CurrentIndex, "current_track": st.CurrentTrack}, nil
}

// PrevTrack skips to the previous track in the local queue.
func (m *Manager) PrevTrack(ctx context.Context) (map[string]any, error) {
	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return nil, platform.ErrBadRequest("재생목록이 비어 있습니다.")
	}
	running := m.isRunningLocked()
	prevIdx := (m.currentIndex - 1 + len(m.queue)) % len(m.queue)
	if !running {
		m.mu.Unlock()
		if err := m.launchLocalMPV(ctx, prevIdx, ""); err != nil {
			return nil, err
		}
		m.mu.Lock()
		cp := m.queue[m.currentIndex]
		idx := m.currentIndex
		m.mu.Unlock()
		return map[string]any{"status": "ok", "current_index": idx, "current_track": cp}, nil
	}
	if m.cfg.MockMode {
		m.currentIndex = prevIdx
		m.lastPlayedAt = time.Now().Unix()
		cp := m.queue[prevIdx]
		m.mu.Unlock()
		return map[string]any{"status": "ok", "current_index": prevIdx, "current_track": cp}, nil
	}
	m.mu.Unlock()

	_, _ = m.ipc.SendCommand(ctx, []any{"playlist-prev", "force"})
	time.Sleep(150 * time.Millisecond)
	st := m.GetStatus(ctx)
	return map[string]any{"status": "ok", "current_index": st.CurrentIndex, "current_track": st.CurrentTrack}, nil
}

// JumpQueue jumps to queue index (launching mpv if currently idle).
func (m *Manager) JumpQueue(ctx context.Context, index int) (map[string]any, error) {
	m.mu.Lock()
	if index < 0 || index >= len(m.queue) {
		m.mu.Unlock()
		return nil, platform.ErrBadRequest("재생목록 인덱스가 범위를 벗어났습니다.")
	}
	targetPath := m.queue[index].Path
	running := m.isRunningLocked()
	if running {
		m.currentIndex = index
		cp := m.queue[index]
		m.mu.Unlock()

		if !m.cfg.MockMode {
			mpvIdx := index
			if plVal, err := m.ipc.GetProperty(ctx, "playlist"); err == nil {
				if items, ok := plVal.([]any); ok {
					for i, item := range items {
						if obj, ok := item.(map[string]any); ok && obj["filename"] == targetPath {
							mpvIdx = i
							break
						}
					}
				}
			}
			_ = m.ipc.SetProperty(ctx, "playlist-pos", mpvIdx)
		}
		return map[string]any{"status": "ok", "current_index": index, "current_track": cp}, nil
	}
	m.mu.Unlock()

	ac := m.coordinator()
	autoSwitch := ac != nil && ac.IsAutoSwitchEnabled()
	crossfadeFrom := ""
	if autoSwitch {
		crossfadeFrom = ac.GetActiveSourceForSwitch(ctx, "local")
	}
	if ac != nil {
		if crossfadeFrom != "youtube" {
			ac.StopPlayer(ctx, "youtube")
		}
		if crossfadeFrom != "radio" {
			ac.StopPlayer(ctx, "radio")
		}
	}
	if err := m.launchLocalMPV(ctx, index, crossfadeFrom); err != nil {
		return nil, err
	}

	m.mu.Lock()
	cp := m.queue[m.currentIndex]
	idx := m.currentIndex
	m.mu.Unlock()
	return map[string]any{"status": "ok", "current_index": idx, "current_track": cp}, nil
}

func (m *Manager) handleDevices(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, map[string]any{"devices": m.ListDevices(r.Context())})
}

func (m *Manager) handleMount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dev string `json:"dev"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	dev := strings.TrimSpace(req.Dev)
	if !devNameRegex.MatchString(dev) {
		platform.WriteError(w, platform.ErrBadRequest("유효하지 않은 장치 이름입니다."))
		return
	}
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"devices": m.ListDevices(r.Context()),
		})
		return
	}
	if _, err := os.Stat(m.usbHelperPath); err != nil {
		platform.WriteError(w, platform.ErrInternal(
			"USB 마운트 헬퍼(/usr/local/sbin/music-dashboard-usb-mount)가 설치되지 않았습니다. install.sh를 다시 실행하세요.",
		))
		return
	}
	res := m.runner.Run(r.Context(), []string{"sudo", "-n", m.usbHelperPath, "mount", dev}, platform.CmdOptions{Timeout: 15 * time.Second})
	if res.Code != 0 {
		detail := res.Stderr
		if detail == "" {
			detail = res.Stdout
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("USB 마운트 실패: %s", detail)))
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"mountpoint": strings.TrimSpace(res.Stdout),
		"devices":    m.ListDevices(r.Context()),
	})
}

func (m *Manager) handleUnmount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dev string `json:"dev"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	dev := strings.TrimSpace(req.Dev)
	if !devNameRegex.MatchString(dev) {
		platform.WriteError(w, platform.ErrBadRequest("유효하지 않은 장치 이름입니다."))
		return
	}
	if m.cfg.MockMode {
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"devices": m.ListDevices(r.Context()),
		})
		return
	}
	if _, err := os.Stat(m.usbHelperPath); err != nil {
		platform.WriteError(w, platform.ErrInternal(
			"USB 마운트 헬퍼(/usr/local/sbin/music-dashboard-usb-mount)가 설치되지 않았습니다.",
		))
		return
	}

	devices := m.ListDevices(r.Context())
	mountpoint := ""
	for _, d := range devices {
		if d.Dev == dev && d.Mountpoint != "" {
			mountpoint = resolveRealPath(d.Mountpoint)
			break
		}
	}
	if mountpoint != "" {
		m.mu.Lock()
		stopNeeded := m.isRunningLocked() && m.currentIndex >= 0 && m.currentIndex < len(m.queue) &&
			isUnderRoot(resolveRealPath(m.queue[m.currentIndex].Path), mountpoint)
		m.mu.Unlock()
		if stopNeeded {
			m.Stop(r.Context())
		}
	}

	res := m.runner.Run(r.Context(), []string{"sudo", "-n", m.usbHelperPath, "unmount", dev}, platform.CmdOptions{Timeout: 15 * time.Second})
	if res.Code != 0 {
		detail := res.Stderr
		if detail == "" {
			detail = res.Stdout
		}
		platform.WriteError(w, platform.ErrInternal(fmt.Sprintf("안전 제거(Unmount) 실패: %s", detail)))
		return
	}
	m.pruneQueueTracks(r.Context(), mountpoint)
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"message": fmt.Sprintf("%s 장치를 안전하게 제거했습니다.", dev),
		"devices": m.ListDevices(r.Context()),
	})
}

func (m *Manager) handleBrowse(w http.ResponseWriter, r *http.Request) {
	resp, err := m.Browse(r.Context(), r.URL.Query().Get("path"))
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	platform.WriteJSON(w, http.StatusOK, m.GetStatus(r.Context()))
}

func (m *Manager) handlePlay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths      []string `json:"paths"`
		Mode       string   `json:"mode"`
		StartIndex int      `json:"start_index"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.Play(r.Context(), req.Paths, req.Mode, req.StartIndex)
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
	platform.WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "로컬 음악 재생을 중지했습니다.",
	})
}

func (m *Manager) handleNext(w http.ResponseWriter, r *http.Request) {
	resp, err := m.NextTrack(r.Context())
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handlePrev(w http.ResponseWriter, r *http.Request) {
	resp, err := m.PrevTrack(r.Context())
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleSeek(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Position float64 `json:"position"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	pos := req.Position
	if pos < 0 {
		pos = 0
	}
	if m.cfg.MockMode {
		m.mu.Lock()
		m.mockPosition = pos
		m.mu.Unlock()
	} else {
		_, _ = m.ipc.SendCommand(r.Context(), []any{"seek", pos, "absolute"})
	}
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

func (m *Manager) handleMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Shuffle *bool   `json:"shuffle"`
		Repeat  *string `json:"repeat"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	if req.Repeat != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.Repeat))
		if mode != "off" && mode != "all" && mode != "one" {
			platform.WriteError(w, platform.ErrBadRequest("반복 모드는 off, all, one 중 하나여야 합니다."))
			return
		}
		m.mu.Lock()
		m.repeatMode = mode
		running := m.isRunningLocked()
		m.mu.Unlock()
		if running && !m.cfg.MockMode {
			switch mode {
			case "one":
				_ = m.ipc.SetProperty(r.Context(), "loop-file", "inf")
				_ = m.ipc.SetProperty(r.Context(), "loop-playlist", "no")
			case "all":
				_ = m.ipc.SetProperty(r.Context(), "loop-file", "no")
				_ = m.ipc.SetProperty(r.Context(), "loop-playlist", "inf")
			default:
				_ = m.ipc.SetProperty(r.Context(), "loop-file", "no")
				_ = m.ipc.SetProperty(r.Context(), "loop-playlist", "no")
			}
		}
	}

	if req.Shuffle != nil {
		shuf := *req.Shuffle
		m.mu.Lock()
		m.shuffle = shuf
		running := m.isRunningLocked()
		m.mu.Unlock()
		if running && !m.cfg.MockMode {
			if shuf {
				_, _ = m.ipc.SendCommand(r.Context(), []any{"playlist-shuffle"})
			} else {
				_, _ = m.ipc.SendCommand(r.Context(), []any{"playlist-unshuffle"})
			}
		}
	}

	m.mu.Lock()
	shuf := m.shuffle
	rep := m.repeatMode
	m.mu.Unlock()
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"shuffle": shuf,
		"repeat":  rep,
	})
}

func (m *Manager) handleQueueJump(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int `json:"index"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}
	resp, err := m.JumpQueue(r.Context(), req.Index)
	if err != nil {
		platform.WriteError(w, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, resp)
}

func (m *Manager) handleQueueRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int `json:"index"`
	}
	if err := platform.DecodeJSON(r, &req); err != nil {
		platform.WriteError(w, err)
		return
	}

	m.mu.Lock()
	if req.Index < 0 || req.Index >= len(m.queue) {
		m.mu.Unlock()
		platform.WriteError(w, platform.ErrBadRequest("재생목록 인덱스가 범위를 벗어났습니다."))
		return
	}
	removed := m.queue[req.Index]
	m.queue = append(m.queue[:req.Index], m.queue[req.Index+1:]...)
	running := m.isRunningLocked()
	queueCopy := append([]Track(nil), m.queue...)
	m.mu.Unlock()

	if running && !m.cfg.MockMode {
		if plVal, err := m.ipc.GetProperty(r.Context(), "playlist"); err == nil {
			if items, ok := plVal.([]any); ok {
				for i, item := range items {
					if obj, ok := item.(map[string]any); ok && obj["filename"] == removed.Path {
						_, _ = m.ipc.SendCommand(r.Context(), []any{"playlist-remove", i})
						break
					}
				}
			}
		}
		m.writeM3U8Playlist(queueCopy)
	}

	m.mu.Lock()
	empty := len(m.queue) == 0
	if empty {
		m.currentIndex = -1
	} else if req.Index < m.currentIndex {
		m.currentIndex--
	} else if req.Index == m.currentIndex && m.currentIndex >= len(m.queue) {
		m.currentIndex = len(m.queue) - 1
	}
	curIdx := m.currentIndex
	queueResp := append([]Track(nil), m.queue...)
	m.mu.Unlock()

	if empty {
		m.Stop(r.Context())
	}

	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"queue":         queueResp,
		"current_index": curIdx,
	})
}

func (m *Manager) handleQueueClear(w http.ResponseWriter, r *http.Request) {
	m.Stop(r.Context())
	m.mu.Lock()
	m.queue = []Track{}
	m.currentIndex = -1
	m.mu.Unlock()
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"queue":         []Track{},
		"current_index": -1,
	})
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

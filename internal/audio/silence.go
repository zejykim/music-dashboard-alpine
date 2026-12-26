package audio

import (
	"context"
	"encoding/binary"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

type bluezPlayerInfo struct {
	Path         string
	Iface        string
	Status       string
	Title        string
	Alias        string
	MAC          string
	Controllable bool
}

var (
	bluezDevPathRegex  = regexp.MustCompile(`^/org/bluez/hci\d+/dev_([0-9A-Fa-f_]{17})$`)
	dbusObjPathRegex   = regexp.MustCompile(`object path\s+"([^"]+)"`)
	dbusStringValRegex = regexp.MustCompile(`string\s+"([^"]*)"`)
	dbusBoolValRegex   = regexp.MustCompile(`boolean\s+(true|false)`)
)

// peakFromWAVBytes computes the maximum absolute 16-bit signed PCM amplitude after the 44-byte WAV header.
func peakFromWAVBytes(data []byte) int {
	if len(data) <= 44 {
		return 0
	}
	pcm := data[44:]
	sampleCount := len(pcm) / 2
	peak := 0
	for i := 0; i < sampleCount; i++ {
		s := int(int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2])))
		if s < 0 {
			s = -s
		}
		if s > peak {
			peak = s
		}
	}
	return peak
}

func (e *Engine) sampleNodeAudible(ctx context.Context, objectID string, cache *audibleCache, peakThreshold int) bool {
	if e.cfg.MockMode {
		return true
	}

	cache.mu.Lock()
	if !cache.ts.IsZero() && time.Since(cache.ts) < 2500*time.Millisecond {
		res := cache.audible
		cache.mu.Unlock()
		return res
	}
	cache.mu.Unlock()

	audible := false
	if objectID != "" {
		sampleCtx, cancel := context.WithTimeout(ctx, 550*time.Millisecond)
		cmd := exec.CommandContext(sampleCtx, "pw-record", "--target="+objectID, "-")
		stdout, err := cmd.StdoutPipe()
		if err == nil {
			if startErr := cmd.Start(); startErr == nil {
				buf := make([]byte, 2048)
				n, _ := io.ReadFull(stdout, buf)
				cancel()
				_ = cmd.Wait()
				if n > 44 {
					audible = peakFromWAVBytes(buf[:n]) >= peakThreshold
				}
			} else {
				cancel()
			}
		} else {
			cancel()
		}
	}

	cache.mu.Lock()
	cache.ts = time.Now()
	cache.audible = audible
	cache.mu.Unlock()
	return audible
}

func (e *Engine) isBluetoothStreamAudible(ctx context.Context, objectID string) bool {
	if e.cfg.MockMode {
		return true
	}

	e.btAudibleCache.mu.Lock()
	if !e.btAudibleCache.ts.IsZero() && time.Since(e.btAudibleCache.ts) < 2500*time.Millisecond {
		res := e.btAudibleCache.audible
		e.btAudibleCache.mu.Unlock()
		return res
	}
	e.btAudibleCache.mu.Unlock()

	if btInfo := e.findBluezMediaPlayer(ctx); btInfo != nil && btInfo.Controllable && btInfo.Status == "playing" {
		e.btAudibleCache.mu.Lock()
		e.btAudibleCache.ts = time.Now()
		e.btAudibleCache.audible = true
		e.btAudibleCache.mu.Unlock()
		return true
	}

	return e.sampleNodeAudible(ctx, objectID, &e.btAudibleCache, 25)
}

func (e *Engine) isLineInStreamAudible(ctx context.Context, objectID string) bool {
	if e.cfg.MockMode {
		return false
	}
	return e.sampleNodeAudible(ctx, objectID, &e.lineInAudibleCache, 120)
}

type parsedBluezDev struct {
	path               string
	mac                string
	alias              string
	connected          bool
	mediaCtrlConnected bool
}

type parsedBluezPlayer struct {
	path   string
	status string
	title  string
}

// parseBluezManagedObjects parses `dbus-send --system --print-reply --dest=org.bluez / org.freedesktop.DBus.ObjectManager.GetManagedObjects`.
func parseBluezManagedObjects(out string) *bluezPlayerInfo {
	var devs []parsedBluezDev
	var players []parsedBluezPlayer

	var curPath string
	var curIface string
	var curProp string
	var inTrack bool

	var curDev *parsedBluezDev
	var curPlayer *parsedBluezPlayer

	flush := func() {
		if curDev != nil {
			devs = append(devs, *curDev)
			curDev = nil
		}
		if curPlayer != nil {
			players = append(players, *curPlayer)
			curPlayer = nil
		}
	}

	// Track brace nesting relative to the current dict entry key/value.
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		// New top-level object path in GetManagedObjects output.
		if strings.HasPrefix(line, "object path ") {
			if m := dbusObjPathRegex.FindStringSubmatch(line); len(m) == 2 {
				p := m[1]
				if strings.HasPrefix(p, "/org/bluez/") {
					flush()
					curPath = p
					curIface = ""
					curProp = ""
					inTrack = false
					if dm := bluezDevPathRegex.FindStringSubmatch(p); len(dm) == 2 {
						curDev = &parsedBluezDev{
							path: p,
							mac:  strings.ToUpper(strings.ReplaceAll(dm[1], "_", ":")),
						}
					} else if strings.Contains(p, "/player") {
						curPlayer = &parsedBluezPlayer{
							path:   p,
							status: "stopped",
						}
					}
					continue
				}
			}
		}

		if curPath == "" {
			continue
		}

		// Interface header line: string "org.bluez.Device1"
		if strings.HasPrefix(line, "string \"org.bluez.") {
			if m := dbusStringValRegex.FindStringSubmatch(line); len(m) == 2 {
				curIface = m[1]
				curProp = ""
				inTrack = false
				continue
			}
		}

		// Closing a nested Track dict entry if encountered.
		if inTrack && strings.HasPrefix(line, "string \"") && !strings.HasPrefix(line, "string \"Title\"") {
			if m := dbusStringValRegex.FindStringSubmatch(line); len(m) == 2 {
				switch m[1] {
				case "Status", "Position", "Subtype", "Type", "Browsable", "Searchable", "Playlist", "Device":
					inTrack = false
				}
			}
		}

		if curDev != nil && (curIface == "org.bluez.Device1" || curIface == "org.bluez.MediaControl1") {
			if strings.HasPrefix(line, "string \"") {
				if m := dbusStringValRegex.FindStringSubmatch(line); len(m) == 2 {
					curProp = m[1]
					continue
				}
			}
			if strings.HasPrefix(line, "variant ") {
				switch {
				case curIface == "org.bluez.Device1" && curProp == "Connected":
					if bm := dbusBoolValRegex.FindStringSubmatch(line); len(bm) == 2 {
						curDev.connected = bm[1] == "true"
					}
					curProp = ""
				case curIface == "org.bluez.Device1" && curProp == "Alias":
					if sm := dbusStringValRegex.FindStringSubmatch(line); len(sm) == 2 {
						curDev.alias = strings.TrimSpace(sm[1])
					}
					curProp = ""
				case curIface == "org.bluez.MediaControl1" && curProp == "Connected":
					if bm := dbusBoolValRegex.FindStringSubmatch(line); len(bm) == 2 {
						curDev.mediaCtrlConnected = bm[1] == "true"
					}
					curProp = ""
				}
			}
		}

		if curPlayer != nil && curIface == "org.bluez.MediaPlayer1" {
			if strings.HasPrefix(line, "string \"") {
				if m := dbusStringValRegex.FindStringSubmatch(line); len(m) == 2 {
					if m[1] == "Track" {
						inTrack = true
						curProp = ""
					} else {
						curProp = m[1]
					}
					continue
				}
			}
			if strings.HasPrefix(line, "variant ") {
				if inTrack && curProp == "Title" {
					if sm := dbusStringValRegex.FindStringSubmatch(line); len(sm) == 2 {
						curPlayer.title = strings.TrimSpace(sm[1])
					}
					curProp = ""
				} else if !inTrack && curProp == "Status" {
					if sm := dbusStringValRegex.FindStringSubmatch(line); len(sm) == 2 {
						curPlayer.status = strings.ToLower(strings.TrimSpace(sm[1]))
					}
					curProp = ""
				}
			}
		}
	}
	flush()

	var devAlias, devMAC, mediaCtrlPath string
	for _, d := range devs {
		if d.connected {
			devAlias = d.alias
			devMAC = d.mac
			if d.mediaCtrlConnected {
				mediaCtrlPath = d.path
			}
			break
		}
	}

	if len(players) > 0 {
		pl := players[len(players)-1]
		st := pl.status
		if st == "" {
			st = "stopped"
		}
		return &bluezPlayerInfo{
			Path:         pl.path,
			Iface:        "org.bluez.MediaPlayer1",
			Status:       st,
			Title:        pl.title,
			Alias:        devAlias,
			MAC:          devMAC,
			Controllable: true,
		}
	}

	if mediaCtrlPath != "" {
		return &bluezPlayerInfo{
			Path:         mediaCtrlPath,
			Iface:        "org.bluez.MediaControl1",
			Status:       "playing",
			Alias:        devAlias,
			MAC:          devMAC,
			Controllable: true,
		}
	}

	if devMAC != "" {
		return &bluezPlayerInfo{
			Status:       "playing",
			Alias:        devAlias,
			MAC:          devMAC,
			Controllable: false,
		}
	}
	return nil
}

func (e *Engine) findBluezMediaPlayer(ctx context.Context) *bluezPlayerInfo {
	if e.cfg.MockMode {
		return nil
	}
	res := e.runner.Run(ctx, []string{
		"dbus-send", "--system", "--print-reply", "--dest=org.bluez",
		"/", "org.freedesktop.DBus.ObjectManager.GetManagedObjects",
	}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return nil
	}
	return parseBluezManagedObjects(res.Stdout)
}

func (e *Engine) sendBluezPlayerCmd(ctx context.Context, info *bluezPlayerInfo, method string) bool {
	if e.cfg.MockMode {
		return true
	}
	if info == nil || info.Path == "" || info.Iface == "" {
		return false
	}
	res := e.runner.Run(ctx, []string{
		"dbus-send", "--system", "--print-reply", "--dest=org.bluez",
		info.Path, info.Iface + "." + method,
	}, platform.CmdOptions{Timeout: 3 * time.Second})
	return res.Code == 0
}

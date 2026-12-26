package audio

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/platform"
)

var (
	digitsRegex       = regexp.MustCompile(`(\d+)`)
	hwRateRegex       = regexp.MustCompile(`(?m)^\s*rate:\s*(\d+)`)
	hwFormatRegex     = regexp.MustCompile(`(?m)^\s*format:\s*(\S+)`)
	sampleSpecRegex   = regexp.MustCompile(`(\S+)\s+(\d+)ch\s+(\d+)Hz`)
	volumePctRegex    = regexp.MustCompile(`(\d+)%`)
	wpctlVolRegex     = regexp.MustCompile(`Volume:\s+([\d.]+)`)
	wpctlSinkRegex    = regexp.MustCompile(`^(\*)?\s*(\d+)\.\s+([^\[\n\r]+)`)
	wpctlStripRegex   = regexp.MustCompile(`^[│\s├└─]+`)
	allowedRatesRegex = regexp.MustCompile(`allowed-rates\s*=\s*\[(.*?)\]`)
	propAppNameRegex  = regexp.MustCompile(`application\.name\s*=\s*"(.*?)"`)
	propMediaRegex    = regexp.MustCompile(`media\.name\s*=\s*"(.*?)"`)
	propRoleRegex     = regexp.MustCompile(`media\.role\s*=\s*"(.*?)"`)
	propNodeRegex     = regexp.MustCompile(`node\.name\s*=\s*"(.*?)"`)
	propObjIDRegex    = regexp.MustCompile(`object\.id\s*=\s*"(.*?)"`)
	propDevAPIRegex   = regexp.MustCompile(`device\.api\s*=\s*"(.*?)"`)
	propFactoryRegex  = regexp.MustCompile(`factory\.name\s*=\s*"(.*?)"`)
)

func parseAudioFormat(fmtRaw string) (*int, *string) {
	raw := strings.TrimSpace(fmtRaw)
	if raw == "" {
		return nil, nil
	}
	low := strings.ToLower(raw)
	makeRes := func(bits int, label string) (*int, *string) {
		return &bits, &label
	}
	switch {
	case strings.HasPrefix(low, "float64"):
		return makeRes(64, "64-bit float")
	case strings.HasPrefix(low, "float"):
		return makeRes(32, "32-bit float")
	case strings.HasPrefix(low, "dsd"):
		return makeRes(1, "DSD")
	case strings.HasPrefix(low, "s32"), strings.HasPrefix(low, "u32"):
		return makeRes(32, "32-bit")
	case strings.HasPrefix(low, "s24"), strings.HasPrefix(low, "u24"):
		return makeRes(24, "24-bit")
	case strings.HasPrefix(low, "s16"), strings.HasPrefix(low, "u16"):
		return makeRes(16, "16-bit")
	case strings.HasPrefix(low, "s8"), strings.HasPrefix(low, "u8"):
		return makeRes(8, "8-bit")
	default:
		if m := digitsRegex.FindStringSubmatch(low); len(m) >= 2 {
			if bits, err := strconv.Atoi(m[1]); err == nil {
				return makeRes(bits, fmt.Sprintf("%d-bit", bits))
			}
		}
		return nil, &raw
	}
}

func (e *Engine) getDACPlaybackFormat(ctx context.Context) (*int, *int, *string) {
	if e.cfg.MockMode {
		rate := 44100
		bits := 32
		lbl := "32-bit"
		return &rate, &bits, &lbl
	}

	if paths, err := filepath.Glob(e.hwParamsGlob); err == nil {
		sort.Strings(paths)
		for _, p := range paths {
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			content := strings.TrimSpace(string(raw))
			if content == "" || strings.EqualFold(content, "closed") {
				continue
			}
			mRate := hwRateRegex.FindStringSubmatch(content)
			mFmt := hwFormatRegex.FindStringSubmatch(content)
			if len(mRate) >= 2 || len(mFmt) >= 2 {
				var ratePtr *int
				if len(mRate) >= 2 {
					if r, err := strconv.Atoi(mRate[1]); err == nil {
						ratePtr = &r
					}
				}
				fmtStr := ""
				if len(mFmt) >= 2 {
					fmtStr = mFmt[1]
				}
				bitsPtr, lblPtr := parseAudioFormat(fmtStr)
				return ratePtr, bitsPtr, lblPtr
			}
		}
	}

	res := e.runner.Run(ctx, []string{"pactl", "list", "short", "sinks"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code == 0 && res.Stdout != "" {
		for _, line := range strings.Split(res.Stdout, "\n") {
			parts := strings.Fields(line)
			if len(parts) < 5 {
				continue
			}
			sinkName := strings.TrimSpace(parts[1])
			state := strings.ToUpper(strings.TrimSpace(parts[len(parts)-1]))
			if isVirtualSinkName(sinkName) || state != "RUNNING" {
				continue
			}
			if mSpec := sampleSpecRegex.FindStringSubmatch(line); len(mSpec) >= 4 {
				bitsPtr, lblPtr := parseAudioFormat(mSpec[1])
				var ratePtr *int
				if r, err := strconv.Atoi(mSpec[3]); err == nil {
					ratePtr = &r
				}
				return ratePtr, bitsPtr, lblPtr
			}
		}
	}
	return nil, nil, nil
}

func matchSourceKey(appName, mediaName, nodeName, deviceAPI, factoryName string, isBluez5 bool) string {
	appLow := strings.ToLower(appName)
	mediaLow := strings.ToLower(mediaName)
	nodeLow := strings.ToLower(nodeName)
	apiLow := strings.ToLower(deviceAPI)
	factoryLow := strings.ToLower(factoryName)

	for _, k := range sourceOrder {
		v := defaultSources[k]
		for _, am := range v.AppMatch {
			if strings.Contains(appLow, am) {
				return k
			}
		}
		for _, mm := range v.MediaMatch {
			if strings.Contains(mediaLow, mm) {
				return k
			}
		}
		for _, nm := range v.NodeMatch {
			if strings.Contains(nodeLow, nm) {
				return k
			}
		}
		for _, apm := range v.APIMatch {
			if strings.Contains(apiLow, apm) {
				return k
			}
		}
	}
	if isMPDProperties(appName, mediaName, nodeName) {
		return "dlna"
	}
	if (isBluez5 || strings.Contains(factoryLow, "bluez5")) && !strings.Contains(nodeLow, "bluez_output") {
		return "bluetooth"
	}
	return ""
}

func (e *Engine) findBTAudioSourceFallback(ctx context.Context) *SinkInput {
	resShort := e.runner.Run(ctx, []string{"pactl", "list", "short", "sources"}, platform.CmdOptions{Timeout: 2 * time.Second})
	if resShort.Code != 0 || resShort.Stdout == "" {
		return nil
	}

	targets := make(map[string]struct{})
	for _, line := range strings.Split(resShort.Stdout, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		sname := strings.TrimSpace(parts[1])
		low := strings.ToLower(sname)
		if (strings.HasPrefix(low, "bluez_input.") || strings.HasPrefix(low, "bluez_source.")) && !strings.HasSuffix(low, ".monitor") {
			targets[sname] = struct{}{}
		}
	}
	if len(targets) == 0 {
		return nil
	}

	resSrc := e.runner.Run(ctx, []string{"pactl", "list", "sources"}, platform.CmdOptions{Timeout: 2 * time.Second})
	if resSrc.Code != 0 || resSrc.Stdout == "" {
		return nil
	}

	blocks := strings.Split(resSrc.Stdout, "Source #")
	for _, block := range blocks[1:] {
		lines := strings.Split(block, "\n")
		if len(lines) == 0 {
			continue
		}
		srcID, err := strconv.Atoi(strings.TrimSpace(lines[0]))
		if err != nil {
			continue
		}
		inp := SinkInput{
			ID:          srcID,
			Volume:      100,
			SourceKey:   "bluetooth",
			ControlType: "source",
		}
		srcName := ""
		state := ""
		for _, rawLine := range lines {
			ls := strings.TrimSpace(rawLine)
			switch {
			case strings.HasPrefix(ls, "Name:"):
				srcName = strings.TrimSpace(strings.TrimPrefix(ls, "Name:"))
			case strings.HasPrefix(ls, "State:"):
				state = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(ls, "State:")))
			case strings.HasPrefix(ls, "Mute:"):
				inp.Muted = strings.Contains(strings.ToLower(ls), "yes")
			case strings.HasPrefix(ls, "Sample Specification:"):
				if m := sampleSpecRegex.FindStringSubmatch(ls); len(m) >= 4 {
					inp.BitDepth, inp.FormatLabel = parseAudioFormat(m[1])
					if ch, err := strconv.Atoi(m[2]); err == nil {
						inp.Channels = &ch
					}
					if sr, err := strconv.Atoi(m[3]); err == nil {
						inp.SampleRate = &sr
					}
				}
			case strings.HasPrefix(ls, "Volume:"):
				if m := volumePctRegex.FindStringSubmatch(ls); len(m) >= 2 {
					if v, err := strconv.Atoi(m[1]); err == nil {
						inp.Volume = v
					}
				}
			case strings.Contains(ls, "application.name ="):
				if m := propAppNameRegex.FindStringSubmatch(ls); len(m) >= 2 {
					inp.AppName = m[1]
				}
			case strings.Contains(ls, "media.name ="):
				if m := propMediaRegex.FindStringSubmatch(ls); len(m) >= 2 {
					inp.MediaName = m[1]
				}
			case strings.Contains(ls, "node.name ="):
				if m := propNodeRegex.FindStringSubmatch(ls); len(m) >= 2 {
					inp.NodeName = m[1]
				}
			case strings.Contains(ls, "object.id ="):
				if m := propObjIDRegex.FindStringSubmatch(ls); len(m) >= 2 {
					inp.ObjectID = m[1]
				}
			}
		}
		if _, ok1 := targets[srcName]; !ok1 {
			if _, ok2 := targets[inp.NodeName]; !ok2 {
				continue
			}
		}
		if inp.NodeName == "" {
			inp.NodeName = srcName
		}
		inp.Corked = state == "SUSPENDED"
		inp.Audible = !inp.Muted && !inp.Corked && e.isBluetoothStreamAudible(ctx, inp.ObjectID)
		return &inp
	}
	return nil
}

// GetActiveSinkInputs parses `pactl list sink-inputs` and falls back to Bluetooth PipeWire Sources.
func (e *Engine) GetActiveSinkInputs(ctx context.Context) []SinkInput {
	if e.cfg.MockMode {
		sr := 44100
		bd := 16
		lbl := "16-bit"
		ch := 2
		return []SinkInput{
			{
				ID:          101,
				AppName:     "Shairport Sync",
				MediaName:   "AirPlay Stream",
				Volume:      75,
				Muted:       false,
				SourceKey:   "airplay",
				ControlType: "sink-input",
				Audible:     true,
				SampleRate:  &sr,
				BitDepth:    &bd,
				FormatLabel: &lbl,
				Channels:    &ch,
				Corked:      false,
			},
		}
	}

	res := e.runner.Run(ctx, []string{"pactl", "list", "sink-inputs"}, platform.CmdOptions{Timeout: 3 * time.Second})
	inputs := []SinkInput{}
	hasBT := false

	if res.Code == 0 && res.Stdout != "" {
		blocks := strings.Split(res.Stdout, "Sink Input #")
		for _, b := range blocks[1:] {
			lines := strings.Split(b, "\n")
			if len(lines) == 0 {
				continue
			}
			sid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
			if err != nil {
				continue
			}
			inp := SinkInput{
				ID:          sid,
				Volume:      100,
				ControlType: "sink-input",
				Audible:     true,
			}
			var deviceAPI, factoryName string
			var isBluez5, isVirtual bool

			for _, rawLine := range lines {
				ls := strings.TrimSpace(rawLine)
				switch {
				case strings.HasPrefix(ls, "Mute:"):
					inp.Muted = strings.Contains(strings.ToLower(ls), "yes")
				case strings.HasPrefix(ls, "Corked:"):
					inp.Corked = strings.Contains(strings.ToLower(ls), "yes")
				case strings.HasPrefix(ls, "Sample Specification:"):
					if m := sampleSpecRegex.FindStringSubmatch(ls); len(m) >= 4 {
						inp.BitDepth, inp.FormatLabel = parseAudioFormat(m[1])
						if ch, err := strconv.Atoi(m[2]); err == nil {
							inp.Channels = &ch
						}
						if sr, err := strconv.Atoi(m[3]); err == nil {
							inp.SampleRate = &sr
						}
					}
				case strings.HasPrefix(ls, "Volume:"):
					if m := volumePctRegex.FindStringSubmatch(ls); len(m) >= 2 {
						if v, err := strconv.Atoi(m[1]); err == nil {
							inp.Volume = v
						}
					}
				case strings.Contains(ls, "application.name ="):
					if m := propAppNameRegex.FindStringSubmatch(ls); len(m) >= 2 {
						inp.AppName = m[1]
					}
				case strings.Contains(ls, "media.name ="):
					if m := propMediaRegex.FindStringSubmatch(ls); len(m) >= 2 {
						inp.MediaName = m[1]
					}
				case strings.Contains(ls, "media.role ="):
					if m := propRoleRegex.FindStringSubmatch(ls); len(m) >= 2 {
						inp.MediaRole = m[1]
					}
				case strings.Contains(ls, "node.name ="):
					if m := propNodeRegex.FindStringSubmatch(ls); len(m) >= 2 {
						inp.NodeName = m[1]
					}
				case strings.Contains(ls, "object.id ="):
					if m := propObjIDRegex.FindStringSubmatch(ls); len(m) >= 2 {
						inp.ObjectID = m[1]
					}
				case strings.Contains(ls, "device.api ="):
					if m := propDevAPIRegex.FindStringSubmatch(ls); len(m) >= 2 {
						deviceAPI = m[1]
					}
				case strings.Contains(ls, "factory.name ="):
					if m := propFactoryRegex.FindStringSubmatch(ls); len(m) >= 2 {
						factoryName = m[1]
					}
				case strings.Contains(ls, "node.virtual =") && strings.Contains(strings.ToLower(ls), "true"):
					isVirtual = true
				}
				if strings.Contains(ls, "api.bluez5.") {
					isBluez5 = true
				}
			}

			if isDSPVirtualNode(inp.NodeName, inp.MediaName) {
				continue
			}
			matchedKey := matchSourceKey(inp.AppName, inp.MediaName, inp.NodeName, deviceAPI, factoryName, isBluez5)
			if isVirtual && matchedKey == "" {
				continue
			}
			inp.SourceKey = matchedKey
			if matchedKey == "bluetooth" {
				hasBT = true
				inp.Audible = !inp.Muted && !inp.Corked && e.isBluetoothStreamAudible(ctx, inp.ObjectID)
			} else if matchedKey == "linein" {
				inp.Audible = !inp.Muted && !inp.Corked && e.isLineInStreamAudible(ctx, inp.ObjectID)
			}
			inputs = append(inputs, inp)
		}
	}

	if !hasBT {
		if btSrc := e.findBTAudioSourceFallback(ctx); btSrc != nil {
			inputs = append(inputs, *btSrc)
		}
	}
	return inputs
}

func buildActiveStreams(activeInputs []SinkInput) []ActiveStreamInfo {
	labels := map[string]string{
		"airplay":   "AirPlay (Shairport-Sync)",
		"dlna":      "DLNA / UPnP (GMediaRender)",
		"bluetooth": "블루투스 오디오 (A2DP)",
		"linein":    "외부 입력 (Line-In)",
	}
	items := []ActiveStreamInfo{}
	for _, inp := range activeInputs {
		if (inp.SourceKey == "bluetooth" || inp.SourceKey == "linein") && !inp.Audible {
			continue
		}
		if (inp.SourceKey == "airplay" || inp.SourceKey == "dlna") && inp.Corked {
			continue
		}
		name := ""
		if inp.SourceKey == "dlna" {
			switch {
			case isMPDInput(inp):
				name = "DLNA / UPnP (upmpdcli / MPD)"
			case isGMediaRenderInput(inp):
				name = "DLNA / UPnP (GMediaRender)"
			default:
				name = "DLNA / UPnP"
			}
		} else if lbl, ok := labels[inp.SourceKey]; ok {
			name = lbl
		} else if inp.SourceKey == "mpv" {
			name = inp.MediaName
			if name == "" {
				name = "내장 미디어 (mpv)"
			}
		} else {
			name = inp.AppName
			if name == "" {
				name = inp.MediaName
			}
			if name == "" {
				name = fmt.Sprintf("스트림 #%d", inp.ID)
			}
		}
		items = append(items, ActiveStreamInfo{
			ID:          inp.ID,
			Name:        name,
			SampleRate:  inp.SampleRate,
			BitDepth:    inp.BitDepth,
			FormatLabel: inp.FormatLabel,
			Channels:    inp.Channels,
			Corked:      inp.Corked,
		})
	}
	return items
}

// GetAudioStatus collects master volume, sinks, DSP states, active streams, sources, and unified transport status.
func (e *Engine) GetAudioStatus(ctx context.Context) AudioStatusResponse {
	var wg sync.WaitGroup
	var monoAvail, monoEnabled bool
	var lineInAvail bool
	wg.Add(2)
	go func() { defer wg.Done(); monoAvail, monoEnabled = e.GetMonoState(ctx) }()
	go func() { defer wg.Done(); lineInAvail, _ = e.GetLineInState(ctx) }()
	wg.Wait()

	if e.cfg.MockMode {
		mockSources := []AudioSourceInfo{
			{ID: "airplay", Name: "AirPlay", Description: "Apple AirPlay 오디오 스트리밍 음량", Icon: "music", Volume: 80, Muted: false, Active: false},
			{ID: "dlna", Name: "DLNA / UPnP", Description: "UPnP / DLNA 오디오 스트리밍 음량", Icon: "radio", Volume: 100, Muted: false, Active: false},
			{ID: "bluetooth", Name: "블루투스 오디오", Description: "스마트폰 블루투스 A2DP 음량", Icon: "bluetooth", Volume: 100, Muted: false, Active: false},
			{ID: "mpv", Name: "내장 미디어", Description: "유튜브 음악 및 인터넷 라디오 음량", Icon: "play-circle", Volume: 100, Muted: false, Active: false},
		}
		if lineInAvail {
			mockSources = append(mockSources, AudioSourceInfo{
				ID: "linein", Name: "외부 입력", Description: "아날로그 Line-In 루프백 입력 음량", Icon: "plug", Volume: 100, Muted: false, Active: false,
			})
		}
		dacRate, dacBits, dacFmt := e.getDACPlaybackFormat(ctx)
		activeStreams := buildActiveStreams(e.GetActiveSinkInputs(ctx))
		transport := e.GetTransportStatus(ctx, mockSources)
		defID := 45
		defName := "alsa_output.pci-0000_00_14.2.analog-stereo"
		d1 := "Built-in Audio Analog Stereo"
		d2 := "Mono Downmix Sink"
		return AudioStatusResponse{
			Volume:            65,
			Muted:             false,
			MonoEnabled:       monoEnabled,
			MonoAvailable:     monoAvail,
			AutoSwitchEnabled: e.IsAutoSwitchEnabled(),
			CurrentSampleRate: dacRate,
			CurrentBitDepth:   dacBits,
			CurrentFormat:     dacFmt,
			Sinks: []AudioSink{
				{ID: 45, Name: defName, IsDefault: true, Description: &d1},
				{ID: 78, Name: "mono_downmix", IsDefault: false, Description: &d2},
			},
			DefaultSinkID:   &defID,
			DefaultSinkName: &defName,
			Streams:         []string{"shairport-sync (AirPlay)", "gmediarender (DLNA)"},
			ActiveStreams:   activeStreams,
			BitperfectRates: []int{44100, 48000, 88200, 96000, 192000},
			Sources:         mockSources,
			Transport:       transport,
		}
	}

	volume := 0
	muted := false
	resVol := e.runner.Run(ctx, []string{"wpctl", "get-volume", "@DEFAULT_AUDIO_SINK@"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if resVol.Code == 0 && resVol.Stdout != "" {
		if m := wpctlVolRegex.FindStringSubmatch(resVol.Stdout); len(m) >= 2 {
			if vf, err := strconv.ParseFloat(m[1], 64); err == nil {
				volume = int(math.Round(vf * 100))
			}
		}
		muted = strings.Contains(resVol.Stdout, "[MUTED]")
	}

	sinks := []AudioSink{}
	var defSinkID *int
	var defSinkName *string
	streams := []string{}

	resSt := e.runner.Run(ctx, []string{"wpctl", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if resSt.Code == 0 && resSt.Stdout != "" {
		currentMajor := ""
		currentSection := ""
		for _, line := range strings.Split(resSt.Stdout, "\n") {
			stripped := strings.TrimSpace(line)
			if stripped == "" {
				continue
			}
			cleanLine := strings.TrimSpace(wpctlStripRegex.ReplaceAllString(stripped, ""))
			if stripped == "Audio" || stripped == "Video" || stripped == "Settings" ||
				(!strings.ContainsAny(line, "├└│") && (cleanLine == "Audio" || cleanLine == "Video" || cleanLine == "Settings")) {
				currentMajor = strings.ToLower(cleanLine)
				currentSection = ""
				continue
			}
			if currentMajor != "audio" {
				continue
			}
			switch {
			case strings.Contains(cleanLine, "Sinks:"):
				currentSection = "sinks"
				continue
			case strings.Contains(cleanLine, "Sources:"):
				currentSection = "sources"
				continue
			case strings.Contains(cleanLine, "Streams:"):
				currentSection = "streams"
				continue
			case strings.Contains(cleanLine, "Devices:"):
				currentSection = "devices"
				continue
			case strings.Contains(cleanLine, "Filters:") || strings.Contains(cleanLine, "Sink endpoints:") || strings.Contains(cleanLine, "Source endpoints:"):
				currentSection = "other"
				continue
			}

			if currentSection == "sinks" {
				if m := wpctlSinkRegex.FindStringSubmatch(cleanLine); len(m) >= 4 {
					isDef := m[1] == "*"
					sinkID, err := strconv.Atoi(m[2])
					if err != nil {
						continue
					}
					desc := strings.TrimSpace(m[3])
					if desc == "Mono Downmix Sink" || desc == MonoSinkName {
						continue
					}
					descCopy := desc
					sinks = append(sinks, AudioSink{
						ID:          sinkID,
						Name:        desc,
						IsDefault:   isDef,
						Description: &descCopy,
					})
					if isDef {
						idCopy := sinkID
						nameCopy := desc
						defSinkID = &idCopy
						defSinkName = &nameCopy
					}
				}
			} else if currentSection == "streams" && cleanLine != "" {
				streams = append(streams, cleanLine)
			}
		}
	}

	if monoEnabled && len(sinks) > 0 {
		hasDef := false
		for _, s := range sinks {
			if s.IsDefault {
				hasDef = true
				break
			}
		}
		if !hasDef {
			targetSinkName := e.findActivePhysicalSinkName(ctx, monoEnabled)
			if targetSinkName != "" {
				nodeNames := make([]string, len(sinks))
				var wgN sync.WaitGroup
				for i, s := range sinks {
					wgN.Add(1)
					go func(idx, sid int) {
						defer wgN.Done()
						nodeNames[idx] = e.getWpctlNodeName(ctx, sid)
					}(i, s.ID)
				}
				wgN.Wait()
				for i := range sinks {
					if nodeNames[i] == targetSinkName {
						sinks[i].IsDefault = true
						idCopy := sinks[i].ID
						nameCopy := sinks[i].Name
						if sinks[i].Description != nil {
							nameCopy = *sinks[i].Description
						}
						defSinkID = &idCopy
						defSinkName = &nameCopy
						hasDef = true
						break
					}
				}
			}
			if !hasDef && len(sinks) == 1 {
				sinks[0].IsDefault = true
				idCopy := sinks[0].ID
				nameCopy := sinks[0].Name
				defSinkID = &idCopy
				defSinkName = &nameCopy
			}
		}
	}

	rates := []int{44100, 48000, 88200, 96000, 192000}
	if e.rateConfPath != "" {
		if raw, err := os.ReadFile(e.rateConfPath); err == nil {
			if m := allowedRatesRegex.FindStringSubmatch(string(raw)); len(m) >= 2 {
				var parsed []int
				for _, tok := range strings.Fields(m[1]) {
					if n, err := strconv.Atoi(tok); err == nil {
						parsed = append(parsed, n)
					}
				}
				if len(parsed) > 0 {
					rates = parsed
				}
			}
		}
	}

	var activeInputs []SinkInput
	var dacRate, dacBits *int
	var dacFmt *string
	var wg2 sync.WaitGroup
	wg2.Add(2)
	go func() { defer wg2.Done(); activeInputs = e.GetActiveSinkInputs(ctx) }()
	go func() { defer wg2.Done(); dacRate, dacBits, dacFmt = e.getDACPlaybackFormat(ctx) }()
	wg2.Wait()

	sources := e.GetSourceVolumesInfo(ctx, activeInputs, &lineInAvail)
	activeStreams := buildActiveStreams(activeInputs)
	if len(activeStreams) > 0 {
		streams = make([]string, 0, len(activeStreams))
		for _, s := range activeStreams {
			var parts []string
			if s.FormatLabel != nil && *s.FormatLabel != "" {
				parts = append(parts, *s.FormatLabel)
			}
			if s.SampleRate != nil && *s.SampleRate > 0 {
				parts = append(parts, fmt.Sprintf("%g kHz", float64(*s.SampleRate)/1000.0))
			}
			if len(parts) > 0 {
				streams = append(streams, fmt.Sprintf("%s (%s)", s.Name, strings.Join(parts, " · ")))
			} else {
				streams = append(streams, s.Name)
			}
		}
	}
	transport := e.GetTransportStatus(ctx, sources)

	return AudioStatusResponse{
		Volume:            volume,
		Muted:             muted,
		MonoEnabled:       monoEnabled,
		MonoAvailable:     monoAvail,
		AutoSwitchEnabled: e.IsAutoSwitchEnabled(),
		CurrentSampleRate: dacRate,
		CurrentBitDepth:   dacBits,
		CurrentFormat:     dacFmt,
		Sinks:             sinks,
		DefaultSinkID:     defSinkID,
		DefaultSinkName:   defSinkName,
		Streams:           streams,
		ActiveStreams:     activeStreams,
		BitperfectRates:   rates,
		Sources:           sources,
		Transport:         transport,
	}
}

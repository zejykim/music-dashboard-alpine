package audio

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

type audioSettingsData struct {
	AutoSwitch *bool `json:"auto_switch"`
}

type SourceVolumeRecord struct {
	Volume int  `json:"volume"`
	Muted  bool `json:"muted"`
}

// IsAutoSwitchEnabled reports whether 2-second crossfade auto-switching is enabled (default true).
func (e *Engine) IsAutoSwitchEnabled() bool {
	data, exists, err := e.settingsCache.Load()
	if err != nil || !exists || data.AutoSwitch == nil {
		return true
	}
	return *data.AutoSwitch
}

// SetAutoSwitchEnabled persists the auto_switch setting atomically.
func (e *Engine) SetAutoSwitchEnabled(enabled bool) error {
	e.volMu.Lock()
	defer e.volMu.Unlock()

	cur, exists, err := e.settingsCache.Load()
	if err != nil || !exists {
		cur = audioSettingsData{}
	}
	v := enabled
	cur.AutoSwitch = &v
	if err := platform.WriteJSONAtomic(e.audioSetFile, cur, 0o644); err != nil {
		return err
	}
	e.settingsCache.Invalidate()
	return nil
}

// IsSourceFading reports whether sourceKey (or its shared "mpv" backend) is currently crossfading.
func (e *Engine) IsSourceFading(sourceKey string) bool {
	return e.isSourceFading(sourceKey)
}

func (e *Engine) isSourceFading(sourceKey string) bool {
	e.crossfadeMu.Lock()
	defer e.crossfadeMu.Unlock()
	if _, ok := e.fadingSources[sourceKey]; ok {
		return true
	}
	if sourceKey == "mpv" {
		_, yt := e.fadingSources["youtube"]
		_, rad := e.fadingSources["radio"]
		_, loc := e.fadingSources["local"]
		return yt || rad || loc
	}
	return false
}

// LoadSourceVolumes loads source_volumes.json or initializes defaults atomically.
func (e *Engine) LoadSourceVolumes() map[string]SourceVolumeRecord {
	e.volMu.Lock()
	defer e.volMu.Unlock()
	return e.loadSourceVolumesLocked()
}

func (e *Engine) loadSourceVolumesLocked() map[string]SourceVolumeRecord {
	if raw, err := os.ReadFile(e.sourceVolFile); err == nil {
		var parsed map[string]SourceVolumeRecord
		if err := json.Unmarshal(raw, &parsed); err == nil && parsed != nil {
			return parsed
		}
	}
	defaults := make(map[string]SourceVolumeRecord, len(defaultSources))
	for k, v := range defaultSources {
		defaults[k] = SourceVolumeRecord{Volume: v.DefaultVolume, Muted: v.DefaultMuted}
	}
	_ = platform.WriteJSONAtomic(e.sourceVolFile, defaults, 0o644)
	return defaults
}

// SaveSourceVolumes writes source_volumes.json atomically.
func (e *Engine) SaveSourceVolumes(data map[string]SourceVolumeRecord) error {
	e.volMu.Lock()
	defer e.volMu.Unlock()
	return platform.WriteJSONAtomic(e.sourceVolFile, data, 0o644)
}

// IsMPVMuted reports whether the stored "mpv" source is muted.
func (e *Engine) IsMPVMuted() bool {
	saved := e.LoadSourceVolumes()
	return saved["mpv"].Muted
}

var (
	wpVolRegex     = regexp.MustCompile(`"volume":\s*[\d.]+`)
	wpMuteRegex    = regexp.MustCompile(`"mute":\s*(?:true|false)`)
	wpChanVolRegex = regexp.MustCompile(`"channelVolumes":\s*\[[^\]]+\]`)
)

func (e *Engine) updateStreamPropsFile(matchStr string, volumePercent int, muted, appendIfMissing bool) bool {
	if e.streamPropsFile == "" {
		return false
	}
	raw, err := os.ReadFile(e.streamPropsFile)
	if err != nil {
		return false
	}

	volFloat := float64(volumePercent) / 100.0
	muteStr := "false"
	if muted {
		muteStr = "true"
	}

	lines := strings.Split(string(raw), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	matched := false
	for i, line := range lines {
		if strings.Contains(line, matchStr) {
			line = wpVolRegex.ReplaceAllString(line, fmt.Sprintf(`"volume":%.6f`, volFloat))
			line = wpMuteRegex.ReplaceAllString(line, fmt.Sprintf(`"mute":%s`, muteStr))
			line = wpChanVolRegex.ReplaceAllString(line, fmt.Sprintf(`"channelVolumes":[%.6f, %.6f]`, volFloat, volFloat))
			lines[i] = line
			matched = true
		}
	}

	if !matched && appendIfMissing {
		lines = append(lines, fmt.Sprintf(
			`%s={"channelMap":["FL", "FR"], "channelVolumes":[%.6f, %.6f], "mute":%s, "volume":%.6f}`,
			matchStr, volFloat, volFloat, muteStr, volFloat,
		))
	}

	if matched || appendIfMissing {
		content := strings.Join(lines, "\n") + "\n"
		_ = platform.WriteFileAtomic(e.streamPropsFile, []byte(content), 0o644)
	}
	return matched
}

func (e *Engine) syncWirePlumberSourceProperties(sourceID string, volumePercent int, muted bool, activeInputs []SinkInput) {
	spec, ok := defaultSources[sourceID]
	if !ok {
		return
	}
	if sourceID == "dlna" {
		hasMPDStream := false
		hasGMRStream := false
		for _, inp := range activeInputs {
			if inp.SourceKey != "dlna" {
				continue
			}
			if isMPDInput(inp) {
				hasMPDStream = true
			}
			if isGMediaRenderInput(inp) {
				hasGMRStream = true
			}
		}
		hasMPDBin := e.hasCmd("mpd") || e.hasCmd("upmpdcli")
		if !hasMPDBin {
			if _, err := os.Stat("/usr/bin/mpd"); err == nil {
				hasMPDBin = true
			} else if _, err := os.Stat("/usr/bin/upmpdcli"); err == nil {
				hasMPDBin = true
			}
		}
		hasGMRBin := e.hasCmd("gmediarender")
		if !hasGMRBin {
			if _, err := os.Stat("/usr/bin/gmediarender"); err == nil {
				hasGMRBin = true
			}
		}
		e.updateStreamPropsFile(spec.WirePlumberKey, volumePercent, muted, hasGMRStream || hasGMRBin || (!hasMPDStream && !hasMPDBin))
		e.updateStreamPropsFile(`Output/Audio:application.name:Music\sPlayer\sDaemon`, volumePercent, muted, hasMPDStream || hasMPDBin)
		e.updateStreamPropsFile(`Output/Audio:application.name:ALSA\splug-in\s\ompd\c`, volumePercent, muted, false)
		return
	}
	if sourceID != "bluetooth" {
		e.updateStreamPropsFile(spec.WirePlumberKey, volumePercent, muted, true)
		return
	}

	e.updateStreamPropsFile("bluez_input", volumePercent, muted, false)

	hasBluealsaStream := false
	for _, inp := range activeInputs {
		if inp.SourceKey == "bluetooth" && (strings.Contains(strings.ToLower(inp.AppName), "bluealsa") ||
			strings.Contains(strings.ToLower(inp.MediaName), "bluealsa") ||
			strings.Contains(strings.ToLower(inp.NodeName), "bluealsa")) {
			hasBluealsaStream = true
			break
		}
	}
	hasBluealsaBin := e.hasCmd("bluealsa-aplay")
	if !hasBluealsaBin {
		if _, err := os.Stat("/usr/bin/bluealsa-aplay"); err == nil {
			hasBluealsaBin = true
		}
	}
	e.updateStreamPropsFile(spec.WirePlumberKey, volumePercent, muted, hasBluealsaStream || hasBluealsaBin)
}

// GetSourceVolumesInfo returns current volume, mute, and active states for all known and extra sources.
func (e *Engine) GetSourceVolumesInfo(ctx context.Context, activeInputs []SinkInput, lineinAvailable *bool) []AudioSourceInfo {
	saved := e.LoadSourceVolumes()
	if activeInputs == nil {
		activeInputs = e.GetActiveSinkInputs(ctx)
	}
	liAvail := false
	if lineinAvailable != nil {
		liAvail = *lineinAvailable
	} else {
		liAvail, _ = e.GetLineInState(ctx)
	}

	activeMap := make(map[string]SinkInput)
	var extra []SinkInput
	for _, inp := range activeInputs {
		if inp.SourceKey != "" {
			if _, known := defaultSources[inp.SourceKey]; known {
				if _, exists := activeMap[inp.SourceKey]; !exists {
					activeMap[inp.SourceKey] = inp
				}
				continue
			}
		}
		if inp.SourceKey == "" {
			extra = append(extra, inp)
		}
	}

	yt, rad, loc := e.getPlayers()
	e.lineInMu.Lock()
	liAutoPaused := e.lineInAutoPaused
	e.lineInMu.Unlock()

	results := make([]AudioSourceInfo, 0, len(sourceOrder)+len(extra))
	for _, k := range sourceOrder {
		spec := defaultSources[k]
		if k == "linein" && !liAvail {
			continue
		}

		userCfg, ok := saved[k]
		if !ok {
			userCfg = SourceVolumeRecord{Volume: spec.DefaultVolume, Muted: spec.DefaultMuted}
		}

		if act, found := activeMap[k]; found {
			if !e.isSourceFading(k) && (userCfg.Volume != act.Volume || userCfg.Muted != act.Muted) {
				userCfg.Volume = act.Volume
				userCfg.Muted = act.Muted
				saved[k] = userCfg

				e.volMu.Lock()
				shouldSave := time.Since(e.lastVolAutosave) >= time.Second
				if shouldSave {
					_ = platform.WriteJSONAtomic(e.sourceVolFile, saved, 0o644)
					e.lastVolAutosave = time.Now()
				}
				e.volMu.Unlock()
			}

			isActive := act.Audible
			if (k == "airplay" || k == "dlna") && act.Corked {
				isActive = false
			}
			idCopy := act.ID
			results = append(results, AudioSourceInfo{
				ID:          k,
				Name:        spec.Name,
				Description: spec.Description,
				Icon:        spec.Icon,
				Volume:      act.Volume,
				Muted:       act.Muted,
				Active:      isActive,
				SinkInputID: &idCopy,
			})
		} else {
			isInternalActive := false
			if k == "mpv" {
				isInternalActive = (yt != nil && yt.IsPlaying()) || (rad != nil && rad.IsPlaying()) || (loc != nil && loc.IsPlaying())
			}
			results = append(results, AudioSourceInfo{
				ID:          k,
				Name:        spec.Name,
				Description: spec.Description,
				Icon:        spec.Icon,
				Volume:      userCfg.Volume,
				Muted:       userCfg.Muted,
				Active:      isInternalActive,
				AutoPaused:  k == "linein" && liAutoPaused,
				SinkInputID: nil,
			})
		}
	}

	for _, ex := range extra {
		exName := ex.AppName
		if exName == "" {
			exName = ex.MediaName
		}
		if exName == "" {
			exName = fmt.Sprintf("스트림 #%d", ex.ID)
		}
		idCopy := ex.ID
		results = append(results, AudioSourceInfo{
			ID:          fmt.Sprintf("stream_%d", ex.ID),
			Name:        exName,
			Description: "외부 애플리케이션 오디오 스트림",
			Icon:        "radio",
			Volume:      ex.Volume,
			Muted:       ex.Muted,
			Active:      true,
			SinkInputID: &idCopy,
		})
	}
	return results
}

// SetSourceVolume updates and persists volume (0..150) for sourceID.
func (e *Engine) SetSourceVolume(ctx context.Context, sourceID string, volume int) map[string]any {
	volClamped := clampInt(volume, 0, 150)
	if e.cfg.MockMode {
		return map[string]any{"status": "ok", "source_id": sourceID, "volume": volClamped}
	}

	activeInputs := e.GetActiveSinkInputs(ctx)
	saved := e.LoadSourceVolumes()
	if _, known := defaultSources[sourceID]; known {
		rec := saved[sourceID]
		rec.Volume = volClamped
		saved[sourceID] = rec
		_ = e.SaveSourceVolumes(saved)
		e.syncWirePlumberSourceProperties(sourceID, volClamped, rec.Muted, activeInputs)
	}

	matched := false
	for _, inp := range activeInputs {
		if inp.SourceKey == sourceID || fmt.Sprintf("stream_%d", inp.ID) == sourceID {
			if inp.ControlType == "source" {
				e.runner.Run(ctx, []string{"pactl", "set-source-volume", fmt.Sprintf("%d", inp.ID), fmt.Sprintf("%d%%", volClamped)}, platform.CmdOptions{Timeout: 2 * time.Second})
			} else {
				e.runner.Run(ctx, []string{"pactl", "set-sink-input-volume", fmt.Sprintf("%d", inp.ID), fmt.Sprintf("%d%%", volClamped)}, platform.CmdOptions{Timeout: 2 * time.Second})
			}
			matched = true
		}
	}

	if sourceID == "mpv" && !matched {
		ipcVol := clampInt(volClamped, 0, 100)
		yt, rad, loc := e.getPlayers()
		if yt != nil {
			yt.SetVolumeProperty(ctx, ipcVol)
		}
		if rad != nil {
			rad.SetVolumeProperty(ctx, ipcVol)
		}
		if loc != nil {
			loc.SetVolumeProperty(ctx, ipcVol)
		}
	}

	return map[string]any{"status": "ok", "source_id": sourceID, "volume": volClamped}
}

// SetSourceMute updates or toggles mute for sourceID.
func (e *Engine) SetSourceMute(ctx context.Context, sourceID string, muted *bool) map[string]any {
	saved := e.LoadSourceVolumes()
	curMute := saved[sourceID].Muted
	targetMute := !curMute
	if muted != nil {
		targetMute = *muted
	}

	if e.cfg.MockMode {
		return map[string]any{"status": "ok", "source_id": sourceID, "muted": targetMute}
	}

	activeInputs := e.GetActiveSinkInputs(ctx)
	if _, known := defaultSources[sourceID]; known {
		rec := saved[sourceID]
		rec.Muted = targetMute
		if rec.Volume == 0 && !known {
			rec.Volume = 100
		}
		saved[sourceID] = rec
		_ = e.SaveSourceVolumes(saved)
		volVal := rec.Volume
		if volVal == 0 {
			volVal = defaultSources[sourceID].DefaultVolume
		}
		e.syncWirePlumberSourceProperties(sourceID, volVal, targetMute, activeInputs)
	}

	muteArg := "0"
	if targetMute {
		muteArg = "1"
	}
	for _, inp := range activeInputs {
		if inp.SourceKey == sourceID || fmt.Sprintf("stream_%d", inp.ID) == sourceID {
			if inp.ControlType == "source" {
				e.runner.Run(ctx, []string{"pactl", "set-source-mute", fmt.Sprintf("%d", inp.ID), muteArg}, platform.CmdOptions{Timeout: 2 * time.Second})
			} else {
				e.runner.Run(ctx, []string{"pactl", "set-sink-input-mute", fmt.Sprintf("%d", inp.ID), muteArg}, platform.CmdOptions{Timeout: 2 * time.Second})
			}
		}
	}

	if sourceID == "mpv" {
		yt, rad, _ := e.getPlayers()
		if yt != nil {
			yt.SetMuteProperty(ctx, targetMute)
		}
		if rad != nil {
			rad.SetMuteProperty(ctx, targetMute)
		}
	} else if sourceID == "linein" {
		e.lineInAudibleCache.mu.Lock()
		e.lineInAudibleCache.ts = time.Time{}
		e.lineInAudibleCache.audible = false
		e.lineInAudibleCache.mu.Unlock()
	}

	return map[string]any{"status": "ok", "source_id": sourceID, "muted": targetMute}
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

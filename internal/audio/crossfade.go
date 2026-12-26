package audio

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/platform"
)

// SetCurrentCrossfadeTarget records the target source of an in-progress crossfade.
func (e *Engine) SetCurrentCrossfadeTarget(target string) {
	e.crossfadeMu.Lock()
	defer e.crossfadeMu.Unlock()
	e.currentCrossfadeTgt = target
}

// GetActiveSourcesForSwitch returns currently active non-notification audio source IDs.
func (e *Engine) GetActiveSourcesForSwitch(ctx context.Context, activeInputs []SinkInput) []string {
	if e.activeSourcesFn != nil {
		return e.activeSourcesFn(ctx, activeInputs)
	}

	var active []string
	yt, rad, loc := e.getPlayers()
	if yt != nil && yt.IsPlaying() && !yt.IsPaused() {
		active = append(active, "youtube")
	}
	if rad != nil && rad.IsPlaying() && !rad.IsPaused() {
		active = append(active, "radio")
	}
	if loc != nil && loc.IsPlaying() && !loc.IsPaused() {
		active = append(active, "local")
	}

	if e.cfg.MockMode {
		return active
	}

	if activeInputs == nil {
		activeInputs = e.GetActiveSinkInputs(ctx)
	}
	addUnique := func(sk string) {
		for _, s := range active {
			if s == sk {
				return
			}
		}
		active = append(active, sk)
	}

	for _, inp := range activeInputs {
		role := strings.ToLower(strings.TrimSpace(inp.MediaRole))
		if _, isNotif := notificationMediaRoles[role]; isNotif {
			continue
		}
		switch inp.SourceKey {
		case "airplay", "dlna":
			if !inp.Corked && !inp.Muted {
				addUnique(inp.SourceKey)
			}
		case "bluetooth", "linein":
			if inp.Audible {
				addUnique(inp.SourceKey)
			}
		}
	}
	return active
}

// GetActiveSourceForSwitch returns one active source ID other than exclude.
func (e *Engine) GetActiveSourceForSwitch(ctx context.Context, exclude string) string {
	for _, s := range e.GetActiveSourcesForSwitch(ctx, nil) {
		if s != exclude {
			return s
		}
	}
	return ""
}

// IsSourceStillActive checks whether sourceID is still actively outputting audio.
func (e *Engine) IsSourceStillActive(ctx context.Context, sourceID string, freshAudible bool) bool {
	if e.stillActiveFn != nil {
		return e.stillActiveFn(ctx, sourceID, freshAudible)
	}
	if freshAudible && (sourceID == "bluetooth" || sourceID == "linein") {
		if sourceID == "bluetooth" {
			e.btAudibleCache.mu.Lock()
			e.btAudibleCache.ts = time.Time{}
			e.btAudibleCache.mu.Unlock()
		} else {
			e.lineInAudibleCache.mu.Lock()
			e.lineInAudibleCache.ts = time.Time{}
			e.lineInAudibleCache.mu.Unlock()
		}
	}
	if sourceID == "youtube" || sourceID == "radio" || sourceID == "local" {
		for _, s := range e.GetActiveSourcesForSwitch(ctx, []SinkInput{}) {
			if s == sourceID {
				return true
			}
		}
		return false
	}
	for _, s := range e.GetActiveSourcesForSwitch(ctx, nil) {
		if s == sourceID {
			return true
		}
	}
	return false
}

func (e *Engine) getLiveSourceVolume(ctx context.Context, sourceID string, activeInputs []SinkInput) int {
	if e.liveGetVolFn != nil {
		return e.liveGetVolFn(ctx, sourceID)
	}
	yt, rad, loc := e.getPlayers()
	switch sourceID {
	case "youtube":
		if yt != nil {
			return clampInt(yt.Volume(), 0, 100)
		}
	case "radio":
		if rad != nil {
			return clampInt(rad.Volume(), 0, 100)
		}
	case "local":
		if loc != nil {
			return clampInt(loc.Volume(), 0, 100)
		}
	}

	if !e.cfg.MockMode {
		if activeInputs == nil {
			activeInputs = e.GetActiveSinkInputs(ctx)
		}
		for _, inp := range activeInputs {
			if inp.SourceKey == sourceID {
				return clampInt(inp.Volume, 0, 100)
			}
		}
	}
	saved := e.LoadSourceVolumes()
	if rec, ok := saved[sourceID]; ok {
		return clampInt(rec.Volume, 0, 100)
	}
	return 100
}

func (e *Engine) setLiveSourceVolume(ctx context.Context, sourceID string, vol int, activeInputs []SinkInput) {
	if e.liveSetVolFn != nil {
		e.liveSetVolFn(ctx, sourceID, vol, activeInputs)
		return
	}
	clamped := clampInt(vol, 0, 100)
	if e.cfg.MockMode {
		return
	}
	yt, rad, loc := e.getPlayers()
	switch sourceID {
	case "youtube":
		if yt != nil {
			yt.SetLiveVolume(ctx, clamped)
		}
		return
	case "radio":
		if rad != nil {
			rad.SetLiveVolume(ctx, clamped)
		}
		return
	case "local":
		if loc != nil {
			loc.SetLiveVolume(ctx, clamped)
		}
		return
	}

	if activeInputs == nil {
		activeInputs = e.GetActiveSinkInputs(ctx)
	}
	for _, inp := range activeInputs {
		if inp.SourceKey == sourceID {
			if inp.ControlType == "source" {
				e.runner.Run(ctx, []string{"pactl", "set-source-volume", fmt.Sprintf("%d", inp.ID), fmt.Sprintf("%d%%", clamped)}, platform.CmdOptions{Timeout: 2 * time.Second})
			} else {
				e.runner.Run(ctx, []string{"pactl", "set-sink-input-volume", fmt.Sprintf("%d", inp.ID), fmt.Sprintf("%d%%", clamped)}, platform.CmdOptions{Timeout: 2 * time.Second})
			}
		}
	}
}

func (e *Engine) restoreSourceVolumeRecord(ctx context.Context, sourceID string, vol int) {
	storageKey := sourceID
	if sourceID == "youtube" || sourceID == "radio" || sourceID == "local" {
		storageKey = "mpv"
	}
	spec, ok := defaultSources[storageKey]
	if !ok {
		return
	}
	saved := e.LoadSourceVolumes()
	rec, exists := saved[storageKey]
	if !exists {
		rec = SourceVolumeRecord{Volume: spec.DefaultVolume, Muted: false}
	}
	rec.Volume = clampInt(vol, 0, 100)
	saved[storageKey] = rec
	_ = e.SaveSourceVolumes(saved)
	if !e.cfg.MockMode {
		e.syncWirePlumberSourceProperties(storageKey, rec.Volume, rec.Muted, nil)
	}
}

func (e *Engine) stopSourceForSwitch(ctx context.Context, sourceID string) {
	if e.stopSourceFn != nil {
		e.stopSourceFn(ctx, sourceID)
		return
	}
	switch sourceID {
	case "youtube", "radio", "local":
		e.StopPlayer(ctx, sourceID)
	case "airplay":
		if !e.cfg.MockMode {
			e.runner.Run(ctx, []string{"rc-service", "--user", "shairport-sync", "restart"}, platform.CmdOptions{Timeout: 6 * time.Second})
		}
	case "dlna":
		e.stopDLNASource(ctx)
	case "bluetooth":
		btInfo := e.findBluezMediaPlayer(ctx)
		if btInfo != nil && btInfo.Controllable {
			e.sendBluezPlayerCmd(ctx, btInfo, "Pause")
		} else if !e.cfg.MockMode {
			for _, inp := range e.GetActiveSinkInputs(ctx) {
				if inp.SourceKey == "bluetooth" {
					if inp.ControlType == "source" {
						e.runner.Run(ctx, []string{"pactl", "set-source-mute", fmt.Sprintf("%d", inp.ID), "1"}, platform.CmdOptions{Timeout: 2 * time.Second})
					} else {
						e.runner.Run(ctx, []string{"pactl", "set-sink-input-mute", fmt.Sprintf("%d", inp.ID), "1"}, platform.CmdOptions{Timeout: 2 * time.Second})
					}
				}
			}
		}
	case "linein":
		e.SuspendLineInForDigital(ctx, false)
	}
}

func (e *Engine) restoreRestartedSourceVolume(ctx context.Context, sourceID string, vol int) {
	if e.cfg.MockMode {
		return
	}
	foundRounds := 0
	for i := 0; i < 20; i++ {
		inputs := e.GetActiveSinkInputs(ctx)
		var targets []SinkInput
		for _, inp := range inputs {
			if inp.SourceKey == sourceID {
				targets = append(targets, inp)
			}
		}
		if len(targets) > 0 {
			for _, inp := range targets {
				if inp.Volume != vol {
					e.setLiveSourceVolume(ctx, sourceID, vol, []SinkInput{inp})
				}
			}
			foundRounds++
			if foundRounds >= 3 {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func isInternalPlayer(sourceID string) bool {
	return sourceID == "youtube" || sourceID == "radio" || sourceID == "local"
}

func (e *Engine) ensureMPVPlaybackVolume(ctx context.Context, newSource string, newTargetVol, savedMPVVol int) {
	if e.cfg.MockMode || savedMPVVol <= 0 {
		return
	}
	okRounds := 0
	for i := 0; i < 12; i++ {
		if ctx.Err() != nil {
			return
		}
		if newTargetVol > 0 {
			e.setLiveSourceVolume(ctx, newSource, newTargetVol, nil)
		}
		inputs := e.GetActiveSinkInputs(ctx)
		allMatched := true
		foundMPV := false
		for _, inp := range inputs {
			if inp.SourceKey == "mpv" {
				foundMPV = true
				if inp.Volume != savedMPVVol {
					allMatched = false
					e.runner.Run(ctx, []string{"pactl", "set-sink-input-volume", fmt.Sprintf("%d", inp.ID), fmt.Sprintf("%d%%", savedMPVVol)}, platform.CmdOptions{Timeout: 2 * time.Second})
				}
			}
		}
		if foundMPV && allMatched {
			okRounds++
			if okRounds >= 2 {
				return
			}
		} else {
			okRounds = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// RunCrossfadeSwitch executes the 2-second 20-step crossfade from oldSource to newSource with early-abort rollback.
func (e *Engine) RunCrossfadeSwitch(ctx context.Context, oldSource, newSource string, fadeInNew bool, newTargetVol int) {
	fadingKeys := []string{oldSource, newSource}
	if isInternalPlayer(oldSource) || isInternalPlayer(newSource) {
		fadingKeys = append(fadingKeys, "mpv")
	}

	savedMPVVol := 100
	if isInternalPlayer(oldSource) || isInternalPlayer(newSource) {
		if v := e.LoadSourceVolumes()["mpv"].Volume; v > 0 {
			savedMPVVol = clampInt(v, 1, 150)
		}
	}

	e.crossfadeMu.Lock()
	for _, k := range fadingKeys {
		e.fadingSources[k] = struct{}{}
	}
	e.crossfadeMu.Unlock()

	oldVol := 100
	curOldVol := 100
	completed := false

	defer func() {
		if !completed && ctx.Err() != nil {
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			e.setLiveSourceVolume(bgCtx, oldSource, oldVol, nil)
			cancel()
		}
		e.crossfadeMu.Lock()
		for _, k := range fadingKeys {
			delete(e.fadingSources, k)
		}
		e.crossfadeMu.Unlock()
	}()

	e.logger.Info("crossfade start", "from", oldSource, "to", newSource, "fade_in_new", fadeInNew)
	oldVol = e.getLiveSourceVolume(ctx, oldSource, nil)
	if oldVol <= 0 {
		oldVol = 100
	}
	curOldVol = oldVol

	if !fadeInNew && (newSource == "airplay" || newSource == "dlna" || newSource == "bluetooth" || newSource == "linein") {
		newLive := e.getLiveSourceVolume(ctx, newSource, nil)
		savedNew := e.LoadSourceVolumes()[newSource].Volume
		if newLive <= 0 && savedNew > 0 {
			e.setLiveSourceVolume(ctx, newSource, savedNew, nil)
		}
	}

	steps := e.crossfadeSteps
	if steps <= 0 {
		steps = DefaultCrossfadeSteps
	}
	dur := e.crossfadeDuration
	if dur <= 0 {
		dur = DefaultCrossfadeDuration
	}
	stepDt := dur / time.Duration(steps)
	fadeStart := time.Now()
	var lastExtCheck time.Time

	for step := 1; step <= steps; step++ {
		if ctx.Err() != nil {
			return
		}
		fresh := step == steps
		isInternal := newSource == "youtube" || newSource == "radio" || newSource == "local"
		shouldCheck := fresh || isInternal || lastExtCheck.IsZero() || time.Since(lastExtCheck) >= 250*time.Millisecond
		if shouldCheck {
			lastExtCheck = time.Now()
			if !e.IsSourceStillActive(ctx, newSource, fresh) {
				e.logger.Info("crossfade aborted early, restoring old source", "new_source", newSource, "old_source", oldSource)
				for rb := 1; rb <= 5; rb++ {
					rbVol := int(math.Round(float64(curOldVol) + float64(oldVol-curOldVol)*(float64(rb)/5.0)))
					e.setLiveSourceVolume(ctx, oldSource, rbVol, nil)
					if e.rollbackStepDelay > 0 {
						select {
						case <-ctx.Done():
							return
						case <-time.After(e.rollbackStepDelay):
						}
					}
				}
				e.setLiveSourceVolume(ctx, oldSource, oldVol, nil)
				if fadeInNew && newTargetVol >= 0 {
					e.setLiveSourceVolume(ctx, newSource, newTargetVol, nil)
				}
				return
			}
		}

		ratio := float64(step) / float64(steps)
		curOldVol = int(math.Round(float64(oldVol) * (1.0 - ratio)))

		if fadeInNew && newTargetVol >= 0 {
			curNewVol := int(math.Round(float64(newTargetVol) * ratio))
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); e.setLiveSourceVolume(ctx, oldSource, curOldVol, nil) }()
			go func() { defer wg.Done(); e.setLiveSourceVolume(ctx, newSource, curNewVol, nil) }()
			wg.Wait()
		} else {
			e.setLiveSourceVolume(ctx, oldSource, curOldVol, nil)
		}

		targetT := fadeStart.Add(time.Duration(step) * stepDt)
		if rem := time.Until(targetT); rem > 0 {
			timer := time.NewTimer(rem)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}

	if !e.IsSourceStillActive(ctx, newSource, true) {
		e.setLiveSourceVolume(ctx, oldSource, oldVol, nil)
		if fadeInNew && newTargetVol >= 0 {
			e.setLiveSourceVolume(ctx, newSource, newTargetVol, nil)
		}
		return
	}

	if fadeInNew && newTargetVol >= 0 {
		e.setLiveSourceVolume(ctx, newSource, newTargetVol, nil)
	}

	e.stopSourceForSwitch(ctx, oldSource)

	if fadeInNew && newTargetVol >= 0 {
		e.setLiveSourceVolume(ctx, newSource, newTargetVol, nil)
	}

	if isInternalPlayer(oldSource) || isInternalPlayer(newSource) {
		e.restoreSourceVolumeRecord(ctx, "mpv", savedMPVVol)
		if isInternalPlayer(newSource) && !e.cfg.MockMode {
			e.ensureMPVPlaybackVolume(ctx, newSource, newTargetVol, savedMPVVol)
		}
	}

	if !isInternalPlayer(oldSource) {
		e.restoreSourceVolumeRecord(ctx, oldSource, oldVol)
		if oldSource == "airplay" || oldSource == "dlna" {
			e.restoreRestartedSourceVolume(ctx, oldSource, oldVol)
		} else if oldSource == "bluetooth" || oldSource == "linein" {
			e.setLiveSourceVolume(ctx, oldSource, oldVol, nil)
		}
	}

	known := e.GetActiveSourcesForSwitch(ctx, nil)
	e.crossfadeMu.Lock()
	e.knownActiveSources = known
	e.crossfadeMu.Unlock()
	completed = true
}

// StartCrossfadeSwitch cancels any active crossfade and launches a new crossfade goroutine.
func (e *Engine) StartCrossfadeSwitch(ctx context.Context, oldSource, newSource string, fadeInNew bool, newTargetVol int) {
	e.crossfadeMu.Lock()
	prevCancel := e.activeCrossfadeCancel
	prevDone := e.activeCrossfadeDone
	e.crossfadeMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if prevDone != nil {
		<-prevDone
	}

	e.crossfadeMu.Lock()
	cfCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	e.activeCrossfadeCancel = cancel
	e.activeCrossfadeDone = done
	e.currentCrossfadeTgt = newSource

	hasNew := false
	for _, s := range e.knownActiveSources {
		if s == newSource {
			hasNew = true
			break
		}
	}
	if !hasNew {
		e.knownActiveSources = append(e.knownActiveSources, newSource)
	}
	e.crossfadeMu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			e.crossfadeMu.Lock()
			if e.currentCrossfadeTgt == newSource {
				e.currentCrossfadeTgt = ""
			}
			e.crossfadeMu.Unlock()
		}()
		e.RunCrossfadeSwitch(cfCtx, oldSource, newSource, fadeInNew, newTargetVol)
	}()
}

// SetAutoSwitchMode toggles or sets auto-switch mode and cancels any active crossfade when disabled.
func (e *Engine) SetAutoSwitchMode(enabled *bool) (bool, error) {
	target := !e.IsAutoSwitchEnabled()
	if enabled != nil {
		target = *enabled
	}
	if err := e.SetAutoSwitchEnabled(target); err != nil {
		return false, err
	}
	if !target {
		e.crossfadeMu.Lock()
		cancel := e.activeCrossfadeCancel
		done := e.activeCrossfadeDone
		e.crossfadeMu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
	}
	return target, nil
}

// AutoSwitchWatcherLoop watches `pactl subscribe` for newly arriving external audio inputs and triggers crossfade.
func (e *Engine) AutoSwitchWatcherLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if !e.IsAutoSwitchEnabled() {
			known := e.GetActiveSourcesForSwitch(ctx, nil)
			e.crossfadeMu.Lock()
			e.knownActiveSources = known
			e.crossfadeMu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		if e.cfg.MockMode {
			known := e.GetActiveSourcesForSwitch(ctx, nil)
			e.crossfadeMu.Lock()
			e.knownActiveSources = known
			e.crossfadeMu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
				continue
			}
		}

		known := e.GetActiveSourcesForSwitch(ctx, nil)
		e.crossfadeMu.Lock()
		e.knownActiveSources = known
		e.crossfadeMu.Unlock()

		cmd := exec.CommandContext(ctx, "pactl", "subscribe")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}
		if err := cmd.Start(); err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		events := make(chan string, 32)
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				select {
				case events <- strings.ToLower(scanner.Text()):
				case <-ctx.Done():
					return
				}
			}
		}()

		ticker := time.NewTicker(1 * time.Second)
	subLoop:
		for e.IsAutoSwitchEnabled() {
			triggered := false
			select {
			case <-ctx.Done():
				ticker.Stop()
				_ = cmd.Wait()
				return
			case line, ok := <-events:
				if !ok {
					break subLoop
				}
				if strings.Contains(line, "sink-input") || strings.Contains(line, " on source ") {
					triggered = true
				}
			case <-ticker.C:
				triggered = true
			}
			if !triggered {
				continue
			}

			current := e.GetActiveSourcesForSwitch(ctx, nil)
			if e.isCrossfadeRunning() {
				e.crossfadeMu.Lock()
				e.knownActiveSources = current
				e.crossfadeMu.Unlock()
				continue
			}

			e.crossfadeMu.Lock()
			prevKnown := append([]string(nil), e.knownActiveSources...)
			curTgt := e.currentCrossfadeTgt
			e.crossfadeMu.Unlock()

			var newlyEntered []string
			for _, s := range current {
				if s == curTgt {
					continue
				}
				wasKnown := false
				for _, k := range prevKnown {
					if k == s {
						wasKnown = true
						break
					}
				}
				if !wasKnown {
					newlyEntered = append(newlyEntered, s)
				}
			}

			if len(newlyEntered) > 0 && len(prevKnown) > 0 {
				newSrc := newlyEntered[0]
				oldSrc := ""
				for _, s := range prevKnown {
					if s == newSrc {
						continue
					}
					for _, c := range current {
						if c == s {
							oldSrc = s
							break
						}
					}
					if oldSrc != "" {
						break
					}
				}
				if oldSrc == "" {
					for _, s := range prevKnown {
						if s != newSrc {
							oldSrc = s
							break
						}
					}
				}
				if oldSrc != "" {
					e.StartCrossfadeSwitch(ctx, oldSrc, newSrc, false, 0)
				}
			}

			e.crossfadeMu.Lock()
			e.knownActiveSources = current
			e.crossfadeMu.Unlock()
		}
		ticker.Stop()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-readDone
		_ = cmd.Wait()
	}
}

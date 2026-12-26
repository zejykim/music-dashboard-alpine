package audio

import (
	"context"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

// NotifyLineInManualControl synchronizes auto-pause state when pipewire_patchbay.service is manually controlled.
func (e *Engine) NotifyLineInManualControl(action string) {
	act := strings.ToLower(strings.TrimSpace(action))
	e.lineInMu.Lock()
	defer e.lineInMu.Unlock()
	switch act {
	case "stop", "disable":
		e.lineInAutoPaused = false
		e.lineInManualOverride = false
		e.digitalInactiveSince = time.Time{}
	case "start", "restart":
		e.lineInAutoPaused = false
		e.lineInManualOverride = true
		e.digitalInactiveSince = time.Time{}
	}
}

func (e *Engine) hasActiveDigitalPlayback(ctx context.Context, activeInputs []SinkInput) bool {
	yt, rad, loc := e.getPlayers()
	if yt != nil {
		loading, _ := yt.IsLoading()
		if loading || yt.IsPlaying() {
			return true
		}
	}
	if (rad != nil && rad.IsPlaying()) || (loc != nil && loc.IsPlaying()) {
		return true
	}

	if activeInputs == nil {
		activeInputs = e.GetActiveSinkInputs(ctx)
	}
	for _, inp := range activeInputs {
		switch inp.SourceKey {
		case "airplay", "dlna", "mpv":
			if !inp.Corked {
				return true
			}
		case "bluetooth":
			if inp.Audible {
				return true
			}
		}
	}
	return false
}

func (e *Engine) stopLineInServiceAndWait(ctx context.Context, waitIdle bool) bool {
	res := e.runner.Run(ctx, []string{"rc-service", "--user", LineInServiceName, "stop"}, platform.CmdOptions{Timeout: 5 * time.Second})
	if res.Code != 0 {
		return false
	}
	e.lineInAudibleCache.mu.Lock()
	e.lineInAudibleCache.ts = time.Time{}
	e.lineInAudibleCache.audible = false
	e.lineInAudibleCache.mu.Unlock()

	if waitIdle {
		for i := 0; i < 15; i++ {
			rawInputs := e.listAllSinkInputsRaw(ctx)
			found := false
			for _, inp := range rawInputs {
				if inp.NodeName == "playback.line_in_loopback" {
					found = true
					break
				}
			}
			if !found {
				break
			}
			select {
			case <-ctx.Done():
				return true
			case <-time.After(100 * time.Millisecond):
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	return true
}

// SuspendLineInForDigital pauses Line-In loopback before digital playback starts to allow Bitperfect clock switching.
func (e *Engine) SuspendLineInForDigital(ctx context.Context, waitIdle bool) bool {
	if e.cfg.MockMode {
		return false
	}
	e.lineInMu.Lock()
	defer e.lineInMu.Unlock()

	e.digitalInactiveSince = time.Time{}
	if e.lineInManualOverride {
		return false
	}
	available, active := e.GetLineInState(ctx)
	if !available || !active {
		return false
	}
	if e.stopLineInServiceAndWait(ctx, waitIdle) {
		e.lineInAutoPaused = true
		return true
	}
	return false
}

func (e *Engine) isCrossfadeRunning() bool {
	e.crossfadeMu.Lock()
	done := e.activeCrossfadeDone
	e.crossfadeMu.Unlock()
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// ReconcileLineInAutoPauseOnce checks digital playback activity and suspends or resumes Line-In after 5s idle.
func (e *Engine) ReconcileLineInAutoPauseOnce(ctx context.Context) bool {
	if e.cfg.MockMode {
		return false
	}
	e.lineInMu.Lock()
	defer e.lineInMu.Unlock()

	available, active := e.GetLineInState(ctx)
	if !available {
		e.lineInAutoPaused = false
		e.lineInManualOverride = false
		e.digitalInactiveSince = time.Time{}
		return false
	}

	if e.hasActiveDigitalPlayback(ctx, nil) {
		e.digitalInactiveSince = time.Time{}
		if e.isCrossfadeRunning() {
			return true
		}
		if active && !e.lineInManualOverride {
			if e.stopLineInServiceAndWait(ctx, false) {
				e.lineInAutoPaused = true
			}
		}
	} else {
		e.lineInManualOverride = false
		if e.lineInAutoPaused {
			if active {
				e.lineInAutoPaused = false
				e.digitalInactiveSince = time.Time{}
			} else if e.digitalInactiveSince.IsZero() {
				e.digitalInactiveSince = time.Now()
			} else if time.Since(e.digitalInactiveSince) >= LineInResumeGrace {
				res := e.runner.Run(ctx, []string{"rc-service", "--user", LineInServiceName, "start"}, platform.CmdOptions{Timeout: 5 * time.Second})
				if res.Code == 0 {
					e.lineInAutoPaused = false
				}
				e.digitalInactiveSince = time.Time{}
			}
		}
	}
	return true
}

// LineInAutoPauseLoop runs background Line-In auto-pause reconciliation until ctx is canceled.
func (e *Engine) LineInAutoPauseLoop(ctx context.Context) {
	for {
		interval := 15 * time.Second
		if e.ReconcileLineInAutoPauseOnce(ctx) {
			interval = 1500 * time.Millisecond
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

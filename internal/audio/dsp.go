package audio

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"music-dashboard/internal/platform"
)

var wpctlNodeNameRegex = regexp.MustCompile(`node\.name\s*=\s*"([^"]+)"`)

type pactlSink struct {
	ID   int
	Name string
}

type rawSinkInput struct {
	ID        int
	ObjectID  string
	SinkID    *int
	NodeName  string
	MediaName string
}

func isVirtualSinkName(name string) bool {
	return name == MonoSinkName
}

func isDSPVirtualNode(nodeName, mediaName string) bool {
	return strings.Contains(nodeName, MonoPlaybackNode) ||
		strings.Contains(mediaName, "Mono Downmix Sink") ||
		nodeName == MonoSinkName
}

func (e *Engine) getUserServiceState(ctx context.Context, serviceName string) (bool, bool) {
	res := e.runner.Run(ctx, []string{"rc-service", "--user", serviceName, "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
	combined := strings.ToLower(res.Stdout + " " + res.Stderr)
	if strings.Contains(combined, "does not exist") || strings.Contains(combined, "not found") {
		return false, false
	}
	stdoutLow := strings.ToLower(res.Stdout)
	if res.Code == 0 || strings.Contains(stdoutLow, "status: started") {
		return true, true
	}
	if res.Code == 3 || strings.Contains(stdoutLow, "status: stopped") || strings.Contains(stdoutLow, "status: crashed") || strings.Contains(stdoutLow, "status: inactive") {
		return true, false
	}
	if res.Code != 0 && strings.TrimSpace(res.Stdout) == "" {
		return false, false
	}
	return true, false
}

func (e *Engine) GetMonoState(ctx context.Context) (bool, bool) {
	if e.cfg.MockMode {
		e.dspMu.Lock()
		defer e.dspMu.Unlock()
		return true, e.mockMonoEnabled
	}
	return e.getUserServiceState(ctx, MonoServiceName)
}

func (e *Engine) GetLineInState(ctx context.Context) (bool, bool) {
	if e.cfg.MockMode {
		return true, true
	}
	return e.getUserServiceState(ctx, LineInServiceName)
}

func (e *Engine) getDefaultSinkVolMute(ctx context.Context) (*int, *bool) {
	res := e.runner.Run(ctx, []string{"wpctl", "get-volume", "@DEFAULT_AUDIO_SINK@"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return nil, nil
	}
	var volPtr *int
	if m := wpctlVolRegex.FindStringSubmatch(res.Stdout); len(m) >= 2 {
		if vf, err := strconv.ParseFloat(m[1], 64); err == nil {
			v := int(math.Round(vf * 100))
			volPtr = &v
		}
	}
	muted := strings.Contains(res.Stdout, "[MUTED]")
	return volPtr, &muted
}

func (e *Engine) listPactlSinks(ctx context.Context) []pactlSink {
	res := e.runner.Run(ctx, []string{"pactl", "list", "short", "sinks"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return nil
	}
	var items []pactlSink
	for _, line := range strings.Split(res.Stdout, "\n") {
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			if id, err := strconv.Atoi(parts[0]); err == nil {
				items = append(items, pactlSink{ID: id, Name: strings.TrimSpace(parts[1])})
			}
		}
	}
	return items
}

func (e *Engine) getPactlDefaultSinkName(ctx context.Context) string {
	res := e.runner.Run(ctx, []string{"pactl", "get-default-sink"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code == 0 {
		return strings.TrimSpace(res.Stdout)
	}
	return ""
}

func (e *Engine) listAllSinkInputsRaw(ctx context.Context) []rawSinkInput {
	res := e.runner.Run(ctx, []string{"pactl", "list", "sink-inputs"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return nil
	}
	var items []rawSinkInput
	for _, block := range strings.Split(res.Stdout, "Sink Input #")[1:] {
		lines := strings.Split(block, "\n")
		if len(lines) == 0 {
			continue
		}
		sid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
		if err != nil {
			continue
		}
		item := rawSinkInput{ID: sid}
		for _, rawLine := range lines {
			ls := strings.TrimSpace(rawLine)
			switch {
			case strings.HasPrefix(ls, "Sink:"):
				if val, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(ls, "Sink:"))); err == nil {
					item.SinkID = &val
				}
			case strings.Contains(ls, "object.id ="):
				if m := propObjIDRegex.FindStringSubmatch(ls); len(m) >= 2 {
					item.ObjectID = m[1]
				}
			case strings.Contains(ls, "node.name ="):
				if m := propNodeRegex.FindStringSubmatch(ls); len(m) >= 2 {
					item.NodeName = m[1]
				}
			case strings.Contains(ls, "media.name ="):
				if m := propMediaRegex.FindStringSubmatch(ls); len(m) >= 2 {
					item.MediaName = m[1]
				}
			}
		}
		items = append(items, item)
	}
	return items
}

func (e *Engine) getWpctlNodeName(ctx context.Context, objID int) string {
	res := e.runner.Run(ctx, []string{"wpctl", "inspect", fmt.Sprintf("%d", objID)}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 || res.Stdout == "" {
		return ""
	}
	if m := wpctlNodeNameRegex.FindStringSubmatch(res.Stdout); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func (e *Engine) setSinkVolMuteByName(ctx context.Context, sinkName string, vol *int, muted *bool) {
	if sinkName == "" {
		return
	}
	if vol != nil {
		clamped := clampInt(*vol, 0, 150)
		e.runner.Run(ctx, []string{"pactl", "set-sink-volume", sinkName, fmt.Sprintf("%d%%", clamped)}, platform.CmdOptions{Timeout: 3 * time.Second})
	}
	if muted != nil {
		arg := "0"
		if *muted {
			arg = "1"
		}
		e.runner.Run(ctx, []string{"pactl", "set-sink-mute", sinkName, arg}, platform.CmdOptions{Timeout: 3 * time.Second})
	}
}

func (e *Engine) findActivePhysicalSinkName(ctx context.Context, monoEnabled bool) string {
	var rawInputs []rawSinkInput
	var sinks []pactlSink
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); rawInputs = e.listAllSinkInputsRaw(ctx) }()
	go func() { defer wg.Done(); sinks = e.listPactlSinks(ctx) }()
	wg.Wait()

	if monoEnabled {
		for _, inp := range rawInputs {
			if inp.NodeName == MonoPlaybackNode && inp.SinkID != nil {
				for _, ps := range sinks {
					if ps.ID == *inp.SinkID && !isVirtualSinkName(ps.Name) {
						return ps.Name
					}
				}
			}
		}
	}
	if curDef := e.getPactlDefaultSinkName(ctx); curDef != "" && !isVirtualSinkName(curDef) {
		return curDef
	}
	for _, ps := range sinks {
		if !isVirtualSinkName(ps.Name) {
			return ps.Name
		}
	}
	return ""
}

func (e *Engine) waitForSink(ctx context.Context, sinkName string, present bool, attempts int, interval time.Duration) bool {
	for i := 0; i < attempts; i++ {
		sinks := e.listPactlSinks(ctx)
		exists := false
		for _, s := range sinks {
			if s.Name == sinkName {
				exists = true
				break
			}
		}
		if exists == present {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interval):
		}
	}
	return false
}

func (e *Engine) moveAppStreamsToSink(ctx context.Context, targetSink string) {
	if targetSink == "" {
		return
	}
	for _, inp := range e.listAllSinkInputsRaw(ctx) {
		if isDSPVirtualNode(inp.NodeName, inp.MediaName) {
			continue
		}
		e.runner.Run(ctx, []string{"pactl", "move-sink-input", fmt.Sprintf("%d", inp.ID), targetSink}, platform.CmdOptions{Timeout: 3 * time.Second})
	}
}

func (e *Engine) finalizeDSPHead(ctx context.Context, monoEnabled bool, physSink string, vol *int, muted *bool) {
	fullVol := 100
	unmuted := false
	headSink := physSink

	if monoEnabled {
		e.setSinkVolMuteByName(ctx, physSink, &fullVol, &unmuted)
		headSink = MonoSinkName
	}

	if headSink != "" {
		e.runner.Run(ctx, []string{"pactl", "set-default-sink", headSink}, platform.CmdOptions{Timeout: 3 * time.Second})
		e.setSinkVolMuteByName(ctx, headSink, vol, muted)
		e.moveAppStreamsToSink(ctx, headSink)
	}
}

// SetVolume sets master sink volume (0..150).
func (e *Engine) SetVolume(ctx context.Context, volume int) (int, error) {
	clamped := clampInt(volume, 0, 150)
	if e.cfg.MockMode {
		return clamped, nil
	}
	res := e.runner.Run(ctx, []string{"wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", fmt.Sprintf("%d%%", clamped)}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 {
		return 0, platform.ErrInternal(fmt.Sprintf("볼륨 설정 실패: %s", res.Stderr))
	}
	return clamped, nil
}

// ToggleMute sets or toggles master sink mute.
func (e *Engine) ToggleMute(ctx context.Context, muted *bool) error {
	if e.cfg.MockMode {
		return nil
	}
	arg := "toggle"
	if muted != nil {
		if *muted {
			arg = "1"
		} else {
			arg = "0"
		}
	}
	res := e.runner.Run(ctx, []string{"wpctl", "set-mute", "@DEFAULT_AUDIO_SINK@", arg}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 {
		return platform.ErrInternal(fmt.Sprintf("음소거 설정 실패: %s", res.Stderr))
	}
	return nil
}

// SetMonoMode toggles mono-audio while maintaining mono_downmix -> physical DAC order.
func (e *Engine) SetMonoMode(ctx context.Context, enabled *bool) (map[string]any, error) {
	e.dspMu.Lock()
	defer e.dspMu.Unlock()

	if e.cfg.MockMode {
		if enabled == nil {
			e.mockMonoEnabled = !e.mockMonoEnabled
		} else {
			e.mockMonoEnabled = *enabled
		}
		msg := "스테레오 모드로 전환되었습니다. (mock)"
		if e.mockMonoEnabled {
			msg = "모노 모드로 전환되었습니다. (mock)"
		}
		return map[string]any{"status": "ok", "mono_enabled": e.mockMonoEnabled, "message": msg}, nil
	}

	available, curEnabled := e.getUserServiceState(ctx, MonoServiceName)
	if !available {
		return nil, platform.ErrNotFound("mono-audio 서비스가 설치되어 있지 않습니다.")
	}
	target := !curEnabled
	if enabled != nil {
		target = *enabled
	}
	if target == curEnabled {
		return map[string]any{"status": "ok", "mono_enabled": target, "message": "이미 요청한 오디오 출력 모드입니다."}, nil
	}

	prevVol, prevMute := e.getDefaultSinkVolMute(ctx)
	physSink := e.findActivePhysicalSinkName(ctx, curEnabled)

	if target {
		if physSink != "" {
			e.runner.Run(ctx, []string{"pactl", "set-default-sink", physSink}, platform.CmdOptions{Timeout: 3 * time.Second})
		}
		e.runner.Run(ctx, []string{"rc-update", "--user", "add", MonoServiceName, "default"}, platform.CmdOptions{Timeout: 5 * time.Second})
		res := e.runner.Run(ctx, []string{"rc-service", "--user", MonoServiceName, "start"}, platform.CmdOptions{Timeout: 10 * time.Second})
		if res.Code != 0 {
			return nil, platform.ErrInternal(fmt.Sprintf("모노 모드 활성화 실패: %s", res.Stderr))
		}
		if !e.waitForSink(ctx, MonoSinkName, true, 25, 200*time.Millisecond) {
			return nil, platform.ErrInternal("mono_downmix 가상 싱크가 생성되지 않았습니다.")
		}
		e.finalizeDSPHead(ctx, true, physSink, prevVol, prevMute)
	} else {
		res := e.runner.Run(ctx, []string{"rc-service", "--user", MonoServiceName, "stop"}, platform.CmdOptions{Timeout: 10 * time.Second})
		if res.Code != 0 {
			return nil, platform.ErrInternal(fmt.Sprintf("스테레오 모드 전환 실패: %s", res.Stderr))
		}
		e.runner.Run(ctx, []string{"rc-update", "--user", "del", MonoServiceName, "default"}, platform.CmdOptions{Timeout: 5 * time.Second})
		e.waitForSink(ctx, MonoSinkName, false, 15, 200*time.Millisecond)
		e.finalizeDSPHead(ctx, false, physSink, prevVol, prevMute)
	}

	msg := "스테레오 모드로 전환되었습니다."
	if target {
		msg = "모노 모드가 활성화되었습니다."
	}
	return map[string]any{"status": "ok", "mono_enabled": target, "message": msg}, nil
}

// SetDefaultSink switches the active DAC output sink while preserving mono_downmix if active.
func (e *Engine) SetDefaultSink(ctx context.Context, id int) (map[string]any, error) {
	if e.cfg.MockMode {
		return map[string]any{"status": "ok", "id": id}, nil
	}

	e.dspMu.Lock()
	defer e.dspMu.Unlock()

	_, monoEnabled := e.getUserServiceState(ctx, MonoServiceName)
	if monoEnabled {
		targetNode := e.getWpctlNodeName(ctx, id)
		if targetNode != "" && !isVirtualSinkName(targetNode) {
			prevVol, prevMute := e.getDefaultSinkVolMute(ctx)
			e.runner.Run(ctx, []string{"pactl", "set-default-sink", targetNode}, platform.CmdOptions{Timeout: 3 * time.Second})
			resM := e.runner.Run(ctx, []string{"rc-service", "--user", MonoServiceName, "restart"}, platform.CmdOptions{Timeout: 10 * time.Second})
			if resM.Code != 0 {
				return nil, platform.ErrInternal(fmt.Sprintf("모노 출력 장치 이동 실패: %s", resM.Stderr))
			}
			e.waitForSink(ctx, MonoSinkName, true, 25, 200*time.Millisecond)
			e.finalizeDSPHead(ctx, true, targetNode, prevVol, prevMute)
			return map[string]any{
				"status":         "ok",
				"id":             id,
				"mono_preserved": true,
			}, nil
		}
	}

	res := e.runner.Run(ctx, []string{"wpctl", "set-default", fmt.Sprintf("%d", id)}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 {
		return nil, platform.ErrInternal(fmt.Sprintf("기본 싱크 설정 실패: %s", res.Stderr))
	}
	return map[string]any{"status": "ok", "id": id}, nil
}

// GetPatchbay returns active PipeWire links from `pw-link -l`.
func (e *Engine) GetPatchbay(ctx context.Context) map[string]any {
	if e.cfg.MockMode {
		return map[string]any{"links": []string{"alsa_input -> alsa_output", "shairport-sync -> mono_downmix"}}
	}
	res := e.runner.Run(ctx, []string{"pw-link", "-l"}, platform.CmdOptions{Timeout: 3 * time.Second})
	if res.Code != 0 {
		return map[string]any{"links": []string{}, "raw": res.Stderr}
	}
	links := []string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			links = append(links, s)
		}
	}
	return map[string]any{"links": links, "raw": res.Stdout}
}

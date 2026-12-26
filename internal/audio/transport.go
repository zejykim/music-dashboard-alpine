package audio

import (
	"context"
	"fmt"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

// GetTransportStatus returns unified playback state across YouTube, Radio, Local, AirPlay, DLNA, Bluetooth, Line-In, and Idle.
func (e *Engine) GetTransportStatus(ctx context.Context, sources []AudioSourceInfo) TransportStatus {
	yt, rad, loc := e.getPlayers()

	// 0. Loading banners
	if yt != nil {
		if loading, lt := yt.IsLoading(); loading {
			msg := "유튜브 오디오를 추출하고 있습니다. 잠시만 기다려주세요..."
			if lt != "" {
				msg = fmt.Sprintf("'%s' 오디오를 추출하고 있습니다. 잠시만 기다려주세요...", lt)
			}
			return TransportStatus{
				ActiveSource: "youtube",
				SourceLabel:  "유튜브 음악 · 추출 중",
				Title:        msg,
				State:        "loading",
			}
		}
	}
	if rad != nil {
		if loading, lc := rad.IsLoading(); loading {
			if lc == "" {
				lc = "라디오"
			}
			return TransportStatus{
				ActiveSource: "radio",
				SourceLabel:  "라디오 · 연결 중",
				Title:        fmt.Sprintf("'%s' 스트림에 연결하고 있습니다. 잠시만 기다려주세요...", lc),
				State:        "loading",
			}
		}
	}

	// 1. YouTube
	if yt != nil && yt.IsPlaying() && yt.CurrentTitle() != "" {
		paused := yt.IsPaused()
		st := "playing"
		if paused {
			st = "paused"
		}
		return TransportStatus{
			ActiveSource: "youtube",
			SourceLabel:  "유튜브 음악",
			Title:        yt.CurrentTitle(),
			State:        st,
			CanPlay:      paused,
			CanPause:     !paused,
			CanStop:      true,
		}
	}

	// 2. Radio
	if rad != nil && rad.IsPlaying() && rad.CurrentChannelID() != "" {
		paused := rad.IsPaused()
		st := "playing"
		if paused {
			st = "paused"
		}
		return TransportStatus{
			ActiveSource: "radio",
			SourceLabel:  "라디오",
			Title:        rad.ChannelName(rad.CurrentChannelID()),
			State:        st,
			CanPlay:      paused,
			CanPause:     !paused,
			CanStop:      true,
		}
	}

	// 2.5. Local USB Music
	if loc != nil && loc.IsPlaying() && loc.CurrentTrackName() != "" {
		paused := loc.IsPaused()
		st := "playing"
		if paused {
			st = "paused"
		}
		return TransportStatus{
			ActiveSource: "local",
			SourceLabel:  "로컬 음악",
			Title:        loc.CurrentTrackName(),
			State:        st,
			CanPlay:      paused,
			CanPause:     !paused,
			CanStop:      true,
		}
	}

	findActive := func(id string) *AudioSourceInfo {
		for i := range sources {
			if sources[i].ID == id && sources[i].Active {
				return &sources[i]
			}
		}
		return nil
	}

	// 3. AirPlay
	if findActive("airplay") != nil {
		return TransportStatus{
			ActiveSource: "airplay",
			SourceLabel:  "AirPlay",
			Title:        "AirPlay 오디오 스트리밍 중",
			State:        "playing",
			CanStop:      true,
		}
	}

	// 4. DLNA
	if findActive("dlna") != nil {
		if !e.cfg.MockMode && (e.isMPDAvailable() || e.mpdAddrExplicit) {
			if mpdSt, ok := e.queryMPDStatus(ctx); ok && (mpdSt.State == "play" || mpdSt.State == "pause") {
				state := "playing"
				if mpdSt.State == "pause" {
					state = "paused"
				}
				title := mpdSt.DisplayTitle()
				if title == "" {
					title = "DLNA 오디오 스트리밍 중"
				}
				return TransportStatus{
					ActiveSource: "dlna",
					SourceLabel:  "DLNA / UPnP",
					Title:        title,
					State:        state,
					CanPlay:      state == "paused",
					CanPause:     state == "playing",
					CanStop:      true,
				}
			}
		}
		return TransportStatus{
			ActiveSource: "dlna",
			SourceLabel:  "DLNA / UPnP",
			Title:        "DLNA 오디오 스트리밍 중",
			State:        "playing",
			CanStop:      true,
		}
	} else if !e.cfg.MockMode && e.isMPDAvailable() {
		if mpdSt, ok := e.queryMPDStatus(ctx); ok && mpdSt.State == "pause" {
			title := mpdSt.DisplayTitle()
			if title == "" {
				title = "DLNA 일시정지됨"
			}
			return TransportStatus{
				ActiveSource: "dlna",
				SourceLabel:  "DLNA / UPnP",
				Title:        title,
				State:        "paused",
				CanPlay:      true,
				CanPause:     false,
				CanStop:      true,
			}
		}
	}

	// 5. Bluetooth A2DP / AVRCP with 6-second grace window
	btSrc := findActive("bluetooth")
	btInfo := e.findBluezMediaPlayer(ctx)
	btCtrl := btInfo != nil && btInfo.Controllable
	btRawStatus := ""
	if btInfo != nil {
		btRawStatus = btInfo.Status
	}

	e.btGraceMu.Lock()
	now := time.Now()
	if btSrc != nil {
		e.btLastAudibleTS = now
	}
	btRecent := !e.btLastAudibleTS.IsZero() && now.Sub(e.btLastAudibleTS) <= BTTransportGrace
	e.btGraceMu.Unlock()

	if btSrc != nil || (btCtrl && (btRawStatus == "playing" || btRawStatus == "paused") && btRecent) {
		btState := btRawStatus
		if !btCtrl {
			btState = "playing"
		}
		if btState != "playing" && btState != "paused" && btState != "stopped" {
			if btSrc != nil {
				btState = "playing"
			} else {
				btState = "stopped"
			}
		}
		btAlias := ""
		btTrack := ""
		if btInfo != nil {
			btAlias = btInfo.Alias
			btTrack = btInfo.Title
		}
		btTitle := "블루투스 오디오 연결됨"
		switch {
		case btTrack != "" && btAlias != "":
			btTitle = fmt.Sprintf("%s - %s", btAlias, btTrack)
		case btTrack != "":
			btTitle = btTrack
		case btAlias != "":
			btTitle = fmt.Sprintf("%s (블루투스 오디오 연결됨)", btAlias)
		}
		return TransportStatus{
			ActiveSource: "bluetooth",
			SourceLabel:  "블루투스",
			Title:        btTitle,
			State:        btState,
			CanPlay:      btCtrl && btState != "playing",
			CanPause:     btCtrl && btState == "playing",
			CanStop:      btCtrl || btSrc != nil,
		}
	}

	// 5.5. Line-In
	if findActive("linein") != nil {
		return TransportStatus{
			ActiveSource: "linein",
			SourceLabel:  "Line-In",
			Title:        "외부 아날로그 오디오 입력 중",
			State:        "playing",
			CanStop:      true,
		}
	}

	// 6. Idle resumable hint
	var lastYT, lastRad, lastLoc int64
	if yt != nil {
		lastYT = yt.LastPlayedAt()
	}
	if rad != nil {
		lastRad = rad.LastPlayedAt()
	}
	if loc != nil {
		lastLoc = loc.LastPlayedAt()
		if ok, name, _ := loc.HasResumableQueue(); ok && lastLoc > lastYT && lastLoc > lastRad {
			return TransportStatus{
				ActiveSource: "none",
				SourceLabel:  "대기 중 (로컬 음악)",
				Title:        fmt.Sprintf("다시 재생 가능: %s", name),
				State:        "stopped",
				CanPlay:      true,
			}
		}
	}
	if yt != nil && lastYT >= lastRad && lastYT > 0 {
		if recentTitle := yt.LatestRecentTitle(); recentTitle != "" {
			return TransportStatus{
				ActiveSource: "none",
				SourceLabel:  "대기 중 (유튜브)",
				Title:        fmt.Sprintf("다시 재생 가능: %s", recentTitle),
				State:        "stopped",
				CanPlay:      true,
			}
		}
	}
	if rad != nil && rad.LastChannelID() != "" {
		return TransportStatus{
			ActiveSource: "none",
			SourceLabel:  "대기 중 (라디오)",
			Title:        fmt.Sprintf("다시 재생 가능: %s", rad.ChannelName(rad.LastChannelID())),
			State:        "stopped",
			CanPlay:      true,
		}
	}

	return TransportStatus{
		ActiveSource: "none",
		SourceLabel:  "대기 중",
		Title:        "재생 버튼을 누르면 최근 음악 또는 라디오를 재생합니다",
		State:        "stopped",
		CanPlay:      true,
	}
}

// ControlTransport handles unified play / pause / stop across all audio sources.
func (e *Engine) ControlTransport(ctx context.Context, rawAction string) (map[string]any, error) {
	action := strings.ToLower(strings.TrimSpace(rawAction))
	if action != "play" && action != "pause" && action != "stop" {
		return nil, platform.ErrBadRequest("유효하지 않은 제어 명령입니다. (play, pause, stop)")
	}

	yt, rad, loc := e.getPlayers()
	sources := e.GetSourceVolumesInfo(ctx, nil, nil)
	status := e.GetTransportStatus(ctx, sources)
	src := status.ActiveSource

	switch src {
	case "youtube":
		if action == "play" {
			if yt != nil && yt.IsPaused() {
				_, _ = yt.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "youtube", "action": "play"}, nil
		}
		if action == "pause" {
			if yt != nil && !yt.IsPaused() {
				_, _ = yt.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "youtube", "action": "pause"}, nil
		}
		if yt != nil {
			yt.Stop(ctx)
		}
		return map[string]any{"status": "ok", "source": "youtube", "action": "stop"}, nil

	case "radio":
		if action == "play" {
			if rad != nil && rad.IsPaused() {
				_, _ = rad.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "radio", "action": "play"}, nil
		}
		if action == "pause" {
			if rad != nil && !rad.IsPaused() {
				_, _ = rad.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "radio", "action": "pause"}, nil
		}
		if rad != nil {
			rad.Stop(ctx)
		}
		return map[string]any{"status": "ok", "source": "radio", "action": "stop"}, nil

	case "local":
		if action == "play" {
			if loc != nil && loc.IsPaused() {
				_, _ = loc.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "local", "action": "play"}, nil
		}
		if action == "pause" {
			if loc != nil && !loc.IsPaused() {
				_, _ = loc.PauseToggle(ctx)
			}
			return map[string]any{"status": "ok", "source": "local", "action": "pause"}, nil
		}
		if loc != nil {
			loc.Stop(ctx)
		}
		return map[string]any{"status": "ok", "source": "local", "action": "stop"}, nil

	case "bluetooth":
		btInfo := e.findBluezMediaPlayer(ctx)
		if action == "play" || action == "pause" {
			if btInfo == nil || !btInfo.Controllable {
				return nil, platform.ErrBadRequest("연결된 기기가 AVRCP 원격 제어를 지원하지 않습니다.")
			}
			method := "Pause"
			if action == "play" {
				method = "Play"
			}
			if !e.sendBluezPlayerCmd(ctx, btInfo, method) {
				return nil, platform.ErrInternal(fmt.Sprintf("블루투스 원격 %s 전송 실패", action))
			}
			return map[string]any{"status": "ok", "source": "bluetooth", "action": action}, nil
		}
		if btInfo != nil && btInfo.Controllable {
			e.sendBluezPlayerCmd(ctx, btInfo, "Pause")
			e.sendBluezPlayerCmd(ctx, btInfo, "Stop")
		} else if !e.cfg.MockMode {
			mTrue := true
			e.SetSourceMute(ctx, "bluetooth", &mTrue)
		}
		return map[string]any{"status": "ok", "source": "bluetooth", "action": "stop"}, nil

	case "airplay":
		if action == "play" || action == "pause" {
			return nil, platform.ErrBadRequest("AirPlay는 송출 기기에서만 재생/일시정지를 제어할 수 있습니다. (중지는 가능)")
		}
		if !e.cfg.MockMode {
			e.runner.Run(ctx, []string{"rc-service", "--user", "shairport-sync", "restart"}, platform.CmdOptions{Timeout: 6 * time.Second})
		}
		return map[string]any{"status": "ok", "source": "airplay", "action": "stop"}, nil

	case "dlna":
		if action == "play" || action == "pause" {
			if !e.cfg.MockMode {
				mpdCmd := "play"
				if action == "pause" {
					mpdCmd = "pause 1"
				}
				if e.sendMPDCommand(ctx, mpdCmd) {
					return map[string]any{"status": "ok", "source": "dlna", "action": action}, nil
				}
			}
			return nil, platform.ErrBadRequest("DLNA는 컨트롤러 앱에서만 재생/일시정지를 제어할 수 있습니다. (중지는 가능)")
		}
		e.stopDLNASource(ctx)
		return map[string]any{"status": "ok", "source": "dlna", "action": "stop"}, nil

	case "linein":
		if action == "play" || action == "pause" {
			return nil, platform.ErrBadRequest("Line-In은 외부 입력 기기에서만 재생/일시정지를 제어할 수 있습니다. (중지 시 음소거)")
		}
		mTrue := true
		e.SetSourceMute(ctx, "linein", &mTrue)
		return map[string]any{"status": "ok", "source": "linein", "action": "stop"}, nil

	default: // "none"
		if action == "stop" {
			if yt != nil {
				yt.Stop(ctx)
			}
			if rad != nil {
				rad.Stop(ctx)
			}
			if loc != nil {
				loc.Stop(ctx)
			}
			return map[string]any{"status": "ok", "source": "none", "action": "stop"}, nil
		}
		if action == "pause" {
			return map[string]any{"status": "ok", "source": "none", "action": "pause"}, nil
		}

		var lastYT, lastRad, lastLoc int64
		if yt != nil {
			lastYT = yt.LastPlayedAt()
		}
		if rad != nil {
			lastRad = rad.LastPlayedAt()
		}
		if loc != nil {
			lastLoc = loc.LastPlayedAt()
			if ok, _, idx := loc.HasResumableQueue(); ok && lastLoc > lastYT && lastLoc > lastRad {
				if _, err := loc.JumpQueue(ctx, idx); err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "source": "local", "action": "play"}, nil
			}
		}
		if yt != nil && lastYT >= lastRad && lastYT > 0 {
			if u := yt.LatestRecentURL(); u != "" {
				if _, err := yt.Play(ctx, u, ""); err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "source": "youtube", "action": "play"}, nil
			}
		}
		if rad != nil && rad.LastChannelID() != "" {
			if _, err := rad.Play(ctx, rad.LastChannelID()); err != nil {
				return nil, err
			}
			return map[string]any{"status": "ok", "source": "radio", "action": "play"}, nil
		}
		if yt != nil {
			if u := yt.LatestRecentURL(); u != "" {
				if _, err := yt.Play(ctx, u, ""); err != nil {
					return nil, err
				}
				return map[string]any{"status": "ok", "source": "youtube", "action": "play"}, nil
			}
		}
		if rad != nil {
			if _, err := rad.Play(ctx, "cbs_music"); err != nil {
				return nil, err
			}
			return map[string]any{"status": "ok", "source": "radio", "action": "play"}, nil
		}
		return map[string]any{"status": "ok", "source": "none", "action": "play"}, nil
	}
}

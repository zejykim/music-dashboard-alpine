package audio

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"path"
	"strings"
	"time"

	"music-dashboard/internal/platform"
)

type mpdTrackStatus struct {
	State  string
	Artist string
	Title  string
	Name   string
	File   string
}

func (s mpdTrackStatus) DisplayTitle() string {
	artist := strings.TrimSpace(s.Artist)
	title := strings.TrimSpace(s.Title)
	name := strings.TrimSpace(s.Name)
	file := strings.TrimSpace(s.File)

	switch {
	case artist != "" && title != "":
		return artist + " - " + title
	case title != "":
		return title
	case name != "":
		return name
	case file != "" && !strings.HasPrefix(strings.ToLower(file), "http://") && !strings.HasPrefix(strings.ToLower(file), "https://"):
		base := path.Base(file)
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return ""
}

func (e *Engine) isMPDAvailable() bool {
	if e.mpdAddr == "" {
		return false
	}
	if e.mpdAddrExplicit {
		return true
	}
	if e.hasCmd == nil {
		return false
	}
	return e.hasCmd("mpd") || e.hasCmd("upmpdcli")
}

func (e *Engine) mpdExec(ctx context.Context, cmds ...string) (map[string]string, error) {
	if len(cmds) == 0 {
		return nil, fmt.Errorf("no MPD command provided")
	}
	timeout := 800 * time.Millisecond
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", e.mpdAddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	reader := bufio.NewReader(conn)
	greeting, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(strings.TrimSpace(greeting), "OK MPD") {
		return nil, fmt.Errorf("unexpected MPD greeting: %q", strings.TrimSpace(greeting))
	}

	var payload strings.Builder
	if len(cmds) == 1 {
		payload.WriteString(cmds[0])
		payload.WriteByte('\n')
	} else {
		payload.WriteString("command_list_begin\n")
		for _, c := range cmds {
			payload.WriteString(c)
			payload.WriteByte('\n')
		}
		payload.WriteString("command_list_end\n")
	}
	if _, err := conn.Write([]byte(payload.String())); err != nil {
		return nil, err
	}

	kv := make(map[string]string)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "OK" {
			return kv, nil
		}
		if strings.HasPrefix(trimmed, "ACK ") {
			return nil, fmt.Errorf("MPD error: %s", trimmed)
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			k := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
			v := strings.TrimSpace(trimmed[idx+1:])
			if _, exists := kv[k]; !exists {
				kv[k] = v
			}
		}
	}
}

func (e *Engine) queryMPDStatus(ctx context.Context) (*mpdTrackStatus, bool) {
	if e.cfg.MockMode || e.mpdAddr == "" {
		return nil, false
	}
	kv, err := e.mpdExec(ctx, "status", "currentsong")
	if err != nil {
		return nil, false
	}
	return &mpdTrackStatus{
		State:  strings.ToLower(strings.TrimSpace(kv["state"])),
		Artist: kv["artist"],
		Title:  kv["title"],
		Name:   kv["name"],
		File:   kv["file"],
	}, true
}

func (e *Engine) sendMPDCommand(ctx context.Context, cmd string) bool {
	if e.cfg.MockMode || e.mpdAddr == "" {
		return false
	}
	_, err := e.mpdExec(ctx, cmd)
	return err == nil
}

func isMPDProperties(appName, mediaName, nodeName string) bool {
	appLow := strings.ToLower(strings.TrimSpace(appName))
	mediaLow := strings.ToLower(strings.TrimSpace(mediaName))
	nodeLow := strings.ToLower(strings.TrimSpace(nodeName))

	return appLow == "mpd" ||
		strings.Contains(appLow, "music player daemon") ||
		strings.Contains(appLow, "[mpd]") ||
		nodeLow == "mpd" ||
		strings.HasPrefix(nodeLow, "mpd.") ||
		strings.Contains(mediaLow, "music player daemon")
}

func isMPDInput(inp SinkInput) bool {
	return isMPDProperties(inp.AppName, inp.MediaName, inp.NodeName)
}

func isGMediaRenderInput(inp SinkInput) bool {
	return strings.Contains(strings.ToLower(inp.AppName), "gmediarender") ||
		strings.Contains(strings.ToLower(inp.MediaName), "gmediarender") ||
		strings.Contains(strings.ToLower(inp.NodeName), "gmediarender")
}

func (e *Engine) stopDLNASource(ctx context.Context) bool {
	if e.cfg.MockMode {
		return false
	}

	activeInputs := e.GetActiveSinkInputs(ctx)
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

	mpdStopped := false
	if hasMPDStream || e.isMPDAvailable() {
		mpdStopped = e.sendMPDCommand(ctx, "stop")
	}

	restartedService := false
	if hasGMRStream || !mpdStopped {
		mpdUnitActive := false
		if !mpdStopped {
			rMPD := e.runner.Run(ctx, []string{"rc-service", "--user", "mpd", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
			mpdUnitActive = rMPD.Code == 0
		}

		if hasGMRStream {
			e.runner.Run(ctx, []string{"rc-service", "--user", "gmediarender", "restart"}, platform.CmdOptions{Timeout: 6 * time.Second})
			restartedService = true
		} else if !mpdStopped && !mpdUnitActive {
			rGMR := e.runner.Run(ctx, []string{"rc-service", "--user", "gmediarender", "status"}, platform.CmdOptions{Timeout: 3 * time.Second})
			if rGMR.Code == 0 {
				e.runner.Run(ctx, []string{"rc-service", "--user", "gmediarender", "restart"}, platform.CmdOptions{Timeout: 6 * time.Second})
				restartedService = true
			}
		}

		if !mpdStopped && mpdUnitActive {
			e.runner.Run(ctx, []string{"rc-service", "--user", "mpd", "restart"}, platform.CmdOptions{Timeout: 6 * time.Second})
			restartedService = true
		}
	}
	return restartedService
}

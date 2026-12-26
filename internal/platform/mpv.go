package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"
)

const DefaultMpvIPCTimeout = 1500 * time.Millisecond

// MpvIPC provides thread-safe JSON IPC communication over a Unix domain socket with mpv.
type MpvIPC struct {
	SocketPath string
	Timeout    time.Duration
	MockMode   bool
	seq        atomic.Int64
}

// NewMpvIPC constructs an MpvIPC client for socketPath.
func NewMpvIPC(socketPath string, mockMode bool) *MpvIPC {
	return &MpvIPC{
		SocketPath: socketPath,
		Timeout:    DefaultMpvIPCTimeout,
		MockMode:   mockMode,
	}
}

func (m *MpvIPC) effectiveTimeout() time.Duration {
	if m.Timeout > 0 {
		return m.Timeout
	}
	return DefaultMpvIPCTimeout
}

// SendCommand sends an mpv JSON IPC command with a unique request_id and waits for the matching reply.
func (m *MpvIPC) SendCommand(ctx context.Context, command []any) (map[string]any, error) {
	if m.MockMode {
		return map[string]any{"error": "success"}, nil
	}
	if m.SocketPath == "" {
		return nil, errors.New("mpv socket path is empty")
	}
	if _, err := os.Stat(m.SocketPath); err != nil {
		return nil, err
	}

	timeout := m.effectiveTimeout()
	reqID := m.seq.Add(1)
	if reqID >= 1_000_000 {
		m.seq.Store(0)
	}

	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "unix", m.SocketPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}

	payload := map[string]any{
		"command":    command,
		"request_id": reqID,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if _, err := conn.Write(raw); err != nil {
		return nil, err
	}

	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var msg map[string]any
			if jErr := json.Unmarshal(line, &msg); jErr == nil {
				if idFloat, ok := msg["request_id"].(float64); ok && int64(idFloat) == reqID {
					return msg, nil
				}
			}
		}
		if err != nil {
			return nil, err
		}
	}
}

// GetProperty fetches an mpv property value via get_property.
func (m *MpvIPC) GetProperty(ctx context.Context, name string) (any, error) {
	resp, err := m.SendCommand(ctx, []any{"get_property", name})
	if err != nil {
		return nil, err
	}
	if errStr, ok := resp["error"].(string); ok && errStr != "" && errStr != "success" {
		return nil, fmt.Errorf("mpv error: %s", errStr)
	}
	return resp["data"], nil
}

// SetProperty updates an mpv property via set_property.
func (m *MpvIPC) SetProperty(ctx context.Context, name string, value any) error {
	resp, err := m.SendCommand(ctx, []any{"set_property", name, value})
	if err != nil {
		return err
	}
	if errStr, ok := resp["error"].(string); ok && errStr != "" && errStr != "success" {
		return fmt.Errorf("mpv error: %s", errStr)
	}
	return nil
}

// Quit asks mpv to exit cleanly via IPC.
func (m *MpvIPC) Quit(ctx context.Context) error {
	_, err := m.SendCommand(ctx, []any{"quit"})
	return err
}

// CleanupSocket removes the IPC socket file if it exists.
func (m *MpvIPC) CleanupSocket() {
	if m.SocketPath == "" {
		return
	}
	_ = os.Remove(m.SocketPath)
}

// StopProcess terminates a running mpv process gracefully, kills after timeout, cleans orphans, and removes the socket.
func (m *MpvIPC) StopProcess(ctx context.Context, proc *exec.Cmd, waitDone <-chan error, runner CmdRunner, pkillPattern string) {
	_ = m.Quit(ctx)

	if proc != nil && proc.Process != nil {
		_ = terminateProcess(proc.Process)
		if waitDone != nil {
			timer := time.NewTimer(1500 * time.Millisecond)
			select {
			case <-waitDone:
				timer.Stop()
			case <-timer.C:
				_ = proc.Process.Kill()
				<-waitDone
			}
		} else {
			_ = proc.Process.Kill()
		}
	}

	if !m.MockMode && runtime.GOOS != "windows" && runner != nil && pkillPattern != "" {
		runner.Run(ctx, []string{"pkill", "-9", "-f", pkillPattern}, CmdOptions{Timeout: 2 * time.Second})
	}
	m.CleanupSocket()
}

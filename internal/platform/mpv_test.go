package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMpvIPCMockMode(t *testing.T) {
	ipc := NewMpvIPC("/tmp/nonexistent-mock.sock", true)
	resp, err := ipc.SendCommand(context.Background(), []any{"get_property", "volume"})
	if err != nil {
		t.Fatalf("unexpected mock error: %v", err)
	}
	if resp["error"] != "success" {
		t.Fatalf("expected mock success, got %#v", resp)
	}
}

func TestMpvIPCRequestIDMatchingAndAsyncEvents(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "mpv-test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix domain sockets unsupported in this environment: %v", err)
	}
	defer ln.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		reader := bufio.NewReader(conn)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var req map[string]any
		if err := json.Unmarshal(line, &req); err != nil {
			return
		}
		// Interleave unsolicited mpv events and stale request_id before the matching reply.
		_, _ = conn.Write([]byte(`{"event":"playback-restart"}` + "\n"))
		_, _ = conn.Write([]byte(`{"request_id":999999,"data":0,"error":"success"}` + "\n"))
		reply, _ := json.Marshal(map[string]any{
			"request_id": req["request_id"],
			"data":       42.5,
			"error":      "success",
		})
		_, _ = conn.Write(append(reply, '\n'))
	}()

	ipc := NewMpvIPC(sockPath, false)
	ipc.Timeout = 1 * time.Second
	val, err := ipc.GetProperty(context.Background(), "time-pos")
	if err != nil {
		t.Fatalf("GetProperty failed: %v", err)
	}
	if val != 42.5 {
		t.Fatalf("expected 42.5, got %#v", val)
	}
	<-done

	ipc.CleanupSocket()
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected socket to be cleaned up, stat err=%v", err)
	}
}

func TestMpvIPCTimeout(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "mpv-timeout.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix domain sockets unsupported in this environment: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		time.Sleep(500 * time.Millisecond)
	}()

	ipc := NewMpvIPC(sockPath, false)
	ipc.Timeout = 100 * time.Millisecond
	_, err = ipc.SendCommand(context.Background(), []any{"get_property", "pause"})
	if err == nil {
		t.Fatal("expected timeout error")
	}
	_ = fmt.Sprint(err)
}

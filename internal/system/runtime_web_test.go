package system

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"music-dashboard/internal/config"
	"music-dashboard/internal/platform"
)

type fakeCmdRunner struct {
	fn func(ctx context.Context, argv []string, opts platform.CmdOptions) platform.CmdResult
}

func (f fakeCmdRunner) Run(ctx context.Context, argv []string, opts platform.CmdOptions) platform.CmdResult {
	return f.fn(ctx, argv, opts)
}

func (f fakeCmdRunner) RunShell(ctx context.Context, command string, opts platform.CmdOptions) platform.CmdResult {
	return f.fn(ctx, []string{command}, opts)
}

func (f fakeCmdRunner) Stream(ctx context.Context, command string, opts platform.CmdOptions, _ func(line string) error) (int, error) {
	res := f.fn(ctx, []string{command}, opts)
	return res.Code, nil
}

func TestWriteWebEnvPort(t *testing.T) {
	dir := t.TempDir()
	if _, err := WriteWebEnvPort(dir, 80); err == nil {
		t.Fatal("expected error for privileged port 80")
	}
	if _, err := WriteWebEnvPort("", 8080); err == nil {
		t.Fatal("expected error for empty configDir")
	}
	p, err := WriteWebEnvPort(dir, 8088)
	if err != nil {
		t.Fatalf("WriteWebEnvPort failed: %v", err)
	}
	if p != filepath.Join(dir, "web.env") {
		t.Fatalf("unexpected path: %q", p)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "APP_PORT=8088\n" {
		t.Fatalf("unexpected web.env content: %q", string(raw))
	}
}

func TestHandleWebPort(t *testing.T) {
	dir := t.TempDir()
	var restartCalls int32
	restartCh := make(chan struct{}, 1)

	logger := config.SetupLogger("ERROR", &bytes.Buffer{})
	cfg := config.Config{
		Host:         "127.0.0.1",
		Port:         8000,
		BaseDir:      dir,
		ConfigDir:    dir,
		MockMode:     false,
		Mode:         config.ModeDedicated,
		Capabilities: config.DefaultCapabilities(config.ModeDedicated),
	}
	auth := platform.NewAuthManagerWithOptions(platform.AuthOptions{ConfigDir: dir, DisableFailureDelay: true, Logger: logger})
	runner := fakeCmdRunner{fn: func(_ context.Context, _ []string, _ platform.CmdOptions) platform.CmdResult {
		return platform.CmdResult{Code: 0}
	}}
	mgr := NewManager(cfg, auth, runner, nil, "", logger)
	mgr.restartDelay = 10 * time.Millisecond
	mgr.restartService = func(context.Context) {
		atomic.AddInt32(&restartCalls, 1)
		select {
		case restartCh <- struct{}{}:
		default:
		}
	}

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	rec401 := httptest.NewRecorder()
	mux.ServeHTTP(rec401, httptest.NewRequest(http.MethodPost, "/api/system/port", bytes.NewBufferString(`{"port":8099}`)))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec401.Code)
	}

	tok, err := auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	doPort := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/system/port", bytes.NewBufferString(body))
		req.Header.Set("X-Admin-Token", tok)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, body := range []string{`{"port":80}`, `{"port":1023}`, `{"port":65536}`, `{"port":8000}`} {
		rec := doPort(body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: expected 400, got %d (%s)", body, rec.Code, rec.Body.String())
		}
	}

	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busyLn.Close()
	busyPort := busyLn.Addr().(*net.TCPAddr).Port
	rec409 := doPort(`{"port":` + itoa(busyPort) + `}`)
	if rec409.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict for busy port %d, got %d (%s)", busyPort, rec409.Code, rec409.Body.String())
	}

	freeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := freeLn.Addr().(*net.TCPAddr).Port
	_ = freeLn.Close()

	recOK := doPort(`{"port":` + itoa(freePort) + `}`)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for free port %d, got %d (%s)", freePort, recOK.Code, recOK.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(recOK.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if int(resp["port"].(float64)) != freePort || int(resp["previous_port"].(float64)) != 8000 || resp["restarting"] != true {
		t.Fatalf("unexpected response payload: %+v", resp)
	}

	if gotPort, ok := config.ReadWebEnvPort(dir); !ok || gotPort != freePort {
		t.Fatalf("ReadWebEnvPort returned (%d, %v), want (%d, true)", gotPort, ok, freePort)
	}

	select {
	case <-restartCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async service restart callback")
	}
	if atomic.LoadInt32(&restartCalls) != 1 {
		t.Fatalf("expected 1 restart call, got %d", atomic.LoadInt32(&restartCalls))
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" && i+1 < len(args) {
			switch args[i+1] {
			case "sleep":
				time.Sleep(3 * time.Second)
				os.Exit(0)
			case "write-after-delay":
				if i+2 < len(args) {
					time.Sleep(150 * time.Millisecond)
					_, _ = fmt.Fprintln(os.Stdout, "detached output")
					_ = os.WriteFile(args[i+2], []byte("ok"), 0o600)
				}
				os.Exit(0)
			}
		}
	}
	os.Exit(0)
}

func TestExecRunnerRunAndStdin(t *testing.T) {
	r := NewExecRunner()
	ctx := context.Background()

	var res CmdResult
	if runtime.GOOS == "windows" {
		res = r.RunShell(ctx, "more", CmdOptions{Input: []byte("hello-stdin\r\n")})
	} else {
		res = r.Run(ctx, []string{"cat"}, CmdOptions{Input: []byte("hello-stdin\n")})
	}
	if res.Code != 0 {
		t.Fatalf("expected code 0, got %d (stderr=%q)", res.Code, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "hello-stdin") {
		t.Fatalf("expected stdout to contain hello-stdin, got %q", res.Stdout)
	}
}

func TestExecRunnerNonZeroExitCode(t *testing.T) {
	r := NewExecRunner()
	res := r.RunShell(context.Background(), "exit 7", CmdOptions{})
	if res.Code != 7 {
		t.Fatalf("expected exit code 7, got %d", res.Code)
	}
}

func TestExecRunnerTimeout(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewExecRunner()
	res := r.Run(
		context.Background(),
		[]string{exe, "-test.run=^TestHelperProcess$", "--", "sleep"},
		CmdOptions{
			Env:     []string{"GO_WANT_HELPER_PROCESS=1"},
			Timeout: 120 * time.Millisecond,
		},
	)
	if res.Code != -1 {
		t.Fatalf("expected timeout code -1, got %d (stderr=%q)", res.Code, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "Timeout") {
		t.Fatalf("expected Timeout stderr, got %q", res.Stderr)
	}
}

func TestExecRunnerStreamAndCancel(t *testing.T) {
	r := NewExecRunner()
	var lines []string
	var cmd string
	if runtime.GOOS == "windows" {
		cmd = "echo line1 & echo line2"
	} else {
		cmd = "printf 'line1\\nline2\\n'"
	}
	code, err := r.Stream(context.Background(), cmd, CmdOptions{}, func(line string) error {
		lines = append(lines, strings.TrimSpace(line))
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected stream error: %v", err)
	}
	if code != 0 {
		t.Fatalf("expected code 0, got %d", code)
	}
	if len(lines) < 2 || lines[0] != "line1" || lines[1] != "line2" {
		t.Fatalf("unexpected streamed lines: %#v", lines)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	var slowCmd string
	if runtime.GOOS == "windows" {
		if strings.Contains(exe, " ") {
			slowCmd = "powershell -NoProfile -Command Start-Sleep -Seconds 3"
		} else {
			slowCmd = fmt.Sprintf("%s -test.run=TestHelperProcess -- sleep", exe)
		}
	} else {
		slowCmd = fmt.Sprintf(`"%s" -test.run=TestHelperProcess -- sleep`, exe)
	}
	var cancelLines []string
	codeCancel, errCancel := r.Stream(
		ctx,
		slowCmd,
		CmdOptions{Env: []string{"GO_WANT_HELPER_PROCESS=1"}},
		func(line string) error {
			cancelLines = append(cancelLines, line)
			return nil
		},
	)
	if errCancel == nil || codeCancel != -1 {
		t.Fatalf("expected canceled stream error, got code=%d err=%v lines=%#v", codeCancel, errCancel, cancelLines)
	}
}

func TestExecRunnerDetached(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "detached.ok")
	r := NewExecRunner()

	// 1. Detached command returns immediately and survives caller context cancellation.
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	res := r.Run(
		ctx,
		[]string{exe, "-test.run=^TestHelperProcess$", "--", "write-after-delay", marker},
		CmdOptions{
			Env:      []string{"GO_WANT_HELPER_PROCESS=1"},
			Detached: true,
		},
	)
	cancel()
	elapsed := time.Since(start)
	if res.Code != 0 {
		t.Fatalf("expected detached start code 0, got %d (stderr=%q)", res.Code, res.Stderr)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("expected detached Run to return immediately, took %v", elapsed)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if data, readErr := os.ReadFile(marker); readErr == nil && string(data) == "ok" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if data, readErr := os.ReadFile(marker); readErr != nil || string(data) != "ok" {
		t.Fatalf("expected detached child to write marker file after ctx cancel, err=%v data=%q", readErr, string(data))
	}

	// 2. Nonexistent detached command fails with code -1.
	bad := r.Run(context.Background(), []string{"nonexistent-binary-for-detached-test-12345"}, CmdOptions{Detached: true})
	if bad.Code != -1 {
		t.Fatalf("expected -1 for nonexistent detached command, got %d", bad.Code)
	}
}

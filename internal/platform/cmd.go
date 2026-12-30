package platform

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const DefaultCmdTimeout = 30 * time.Second

// CmdResult represents the result of a completed external command invocation.
type CmdResult struct {
	Code   int
	Stdout string
	Stderr string
}

// CmdOptions configures command execution behavior.
type CmdOptions struct {
	Timeout  time.Duration // 0 uses DefaultCmdTimeout; < 0 disables extra timeout
	Input    []byte
	Env      []string
	Dir      string
	Detached bool // runs the command in its own session (Setsid) so self-restarts survive
}

// CmdRunner abstracts external command execution so domain packages stay testable.
type CmdRunner interface {
	Run(ctx context.Context, args []string, opts CmdOptions) CmdResult
	RunShell(ctx context.Context, command string, opts CmdOptions) CmdResult
	Stream(ctx context.Context, command string, opts CmdOptions, onLine func(line string) error) (int, error)
}

// ExecRunner executes OS commands using os/exec.
type ExecRunner struct{}

// NewExecRunner creates a new ExecRunner.
func NewExecRunner() *ExecRunner {
	return &ExecRunner{}
}

// Run executes args directly without a shell.
func (r *ExecRunner) Run(ctx context.Context, args []string, opts CmdOptions) CmdResult {
	if len(args) == 0 {
		return CmdResult{Code: -1, Stderr: "empty command"}
	}
	if opts.Detached {
		return r.startDetached(exec.Command(args[0], args[1:]...), opts)
	}
	runCtx, cancel := withOptionalTimeout(ctx, opts.Timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, args[0], args[1:]...)
	return r.execute(runCtx, cmd, opts)
}

// RunShell executes command inside a platform shell (sh -c on Unix, cmd /C on Windows).
func (r *ExecRunner) RunShell(ctx context.Context, command string, opts CmdOptions) CmdResult {
	if strings.TrimSpace(command) == "" {
		return CmdResult{Code: -1, Stderr: "empty command"}
	}
	if opts.Detached {
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.Command("cmd", "/C", command)
		} else {
			cmd = exec.Command("sh", "-c", command)
		}
		return r.startDetached(cmd, opts)
	}
	runCtx, cancel := withOptionalTimeout(ctx, opts.Timeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(runCtx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", command)
	}
	return r.execute(runCtx, cmd, opts)
}

// startDetached launches cmd in its own session with stdin/stdout/stderr detached from parent pipes
// so self-restart commands (e.g. rc-service --user music-dashboard restart) never receive SIGPIPE
// or context cancellation when the parent process stops.
func (r *ExecRunner) startDetached(cmd *exec.Cmd, opts CmdOptions) CmdResult {
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	setDetachedProcAttr(cmd)
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	if len(opts.Input) > 0 {
		cmd.Stdin = bytes.NewReader(opts.Input)
	}
	// Leaving Stdout/Stderr nil connects them to os.DevNull with no parent pipes.
	cmd.Stdout = nil
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		return CmdResult{
			Code:   -1,
			Stderr: err.Error(),
		}
	}
	go func() {
		_ = cmd.Wait()
	}()
	return CmdResult{Code: 0}
}

func (r *ExecRunner) execute(ctx context.Context, cmd *exec.Cmd, opts CmdOptions) CmdResult {
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}
	if opts.Detached {
		setDetachedProcAttr(cmd)
	}
	if len(opts.Env) > 0 {
		cmd.Env = append(os.Environ(), opts.Env...)
	}
	if len(opts.Input) > 0 {
		cmd.Stdin = bytes.NewReader(opts.Input)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	if err == nil {
		return CmdResult{
			Code:   0,
			Stdout: stdoutBuf.String(),
			Stderr: stderrBuf.String(),
		}
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return CmdResult{
			Code:   -1,
			Stdout: stdoutBuf.String(),
			Stderr: "명령어 실행 시간 초과 (Timeout)",
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return CmdResult{
			Code:   -1,
			Stdout: stdoutBuf.String(),
			Stderr: "명령어 실행이 취소되었습니다.",
		}
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return CmdResult{
			Code:   exitErr.ExitCode(),
			Stdout: stdoutBuf.String(),
			Stderr: stderrBuf.String(),
		}
	}

	return CmdResult{
		Code:   -1,
		Stdout: stdoutBuf.String(),
		Stderr: err.Error(),
	}
}

// Stream executes command via shell and invokes onLine for each merged stdout/stderr line.
func (r *ExecRunner) Stream(ctx context.Context, command string, opts CmdOptions, onLine func(line string) error) (int, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if opts.Timeout > 0 {
		var timeoutCancel context.CancelFunc
		runCtx, timeoutCancel = context.WithTimeout(runCtx, opts.Timeout)
		defer timeoutCancel()
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(runCtx, "cmd", "/C", command)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", command)
	}
	if opts.Dir != "" {
		cmd.Dir = opts.Dir
	}

	env := append(os.Environ(), "PYTHONUNBUFFERED=1")
	if len(opts.Env) > 0 {
		env = append(env, opts.Env...)
	}
	cmd.Env = env

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return -1, err
	}

	waitCh := make(chan error, 1)
	go func() {
		waitErr := cmd.Wait()
		_ = pw.Close()
		waitCh <- waitErr
	}()

	reader := bufio.NewReader(pr)
	var callbackErr error
	for {
		line, readErr := reader.ReadString('\n')
		if line != "" && onLine != nil && callbackErr == nil {
			if cbErr := onLine(line); cbErr != nil {
				callbackErr = cbErr
				cancel()
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && callbackErr == nil {
				callbackErr = readErr
			}
			break
		}
	}
	_ = pr.Close()

	waitErr := <-waitCh
	if callbackErr != nil {
		return -1, callbackErr
	}
	if runCtx.Err() != nil {
		return -1, runCtx.Err()
	}
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, waitErr
}

func withOptionalTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout == 0 {
		return context.WithTimeout(ctx, DefaultCmdTimeout)
	}
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

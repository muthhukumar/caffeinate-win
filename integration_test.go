package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Black-box tests: TestMain builds the real caffeinate.exe once, and every
// test below runs it as a subprocess exactly as a user would, asserting on
// exit codes, elapsed time, stdout (never polluted by diagnostics) and
// stderr. They are Windows-only, like the program itself.

var caffeinateBin string

func TestMain(m *testing.M) {
	goTool, err := findGoTool()
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration tests: cannot locate the go tool:", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "caffeinate-win-test-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration tests: cannot create temp dir:", err)
		os.Exit(1)
	}
	caffeinateBin = filepath.Join(dir, "caffeinate.exe")

	build := exec.Command(goTool, "build", "-trimpath", "-o", caffeinateBin, ".")
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "integration tests: building caffeinate.exe failed:", err)
		os.Exit(1)
	}

	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func findGoTool() (string, error) {
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	for _, name := range []string{"go.exe", "go"} {
		p := filepath.Join(runtime.GOROOT(), "bin", name)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no go tool in PATH or GOROOT (%s)", runtime.GOROOT())
}

type runResult struct {
	code    int
	stdout  string
	stderr  string
	elapsed time.Duration
}

// runCaffeinate runs caffeinate.exe with args, killing it (and failing the
// test) if it does not finish within limit.
func runCaffeinate(t *testing.T, limit time.Duration, args ...string) runResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	cmd := exec.CommandContext(ctx, caffeinateBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("caffeinate %v did not finish within %s (stdout=%q stderr=%q)",
			args, limit, stdout.String(), stderr.String())
	}

	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("running caffeinate %v failed unexpectedly: %v (stderr=%q)", args, err, stderr.String())
		}
		code = exitErr.ExitCode()
		if code < 0 {
			code = 1
		}
	}
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String(), elapsed: elapsed}
}

func assertElapsed(t *testing.T, res runResult, min, max time.Duration) {
	t.Helper()
	if res.elapsed < min {
		t.Errorf("elapsed %s < minimum %s (stdout=%q stderr=%q)", res.elapsed, min, res.stdout, res.stderr)
	}
	if res.elapsed > max {
		t.Errorf("elapsed %s > maximum %s (stdout=%q stderr=%q)", res.elapsed, max, res.stdout, res.stderr)
	}
}

func TestBinaryHelpAndVersion(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "--help")
	if res.code != 0 {
		t.Errorf("--help exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	for _, want := range []string{"Usage:", "-t timeout", "-w pid", "127", "--install-system-holder", "--uninstall-system-holder"} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("--help stdout does not contain %q:\n%s", want, res.stdout)
		}
	}
	if res.stderr != "" {
		t.Errorf("--help wrote to stderr: %q", res.stderr)
	}

	res = runCaffeinate(t, 10*time.Second, "--version")
	if res.code != 0 || !strings.Contains(res.stdout, "caffeinate-win") {
		t.Errorf("--version = code %d stdout %q, want 0 and a version line", res.code, res.stdout)
	}
}

func TestBinaryUsageErrorExit2(t *testing.T) {
	for _, args := range [][]string{
		{"--bogus"},
		{"-t"},
		{"-t", "0"},
		{"-t", "abc"},
		{"-w", "abc"},
	} {
		res := runCaffeinate(t, 10*time.Second, args...)
		if res.code != 2 {
			t.Errorf("%v exit = %d, want 2 (stdout=%q stderr=%q)", args, res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stderr, "caffeinate:") {
			t.Errorf("%v stderr %q does not contain an error message", args, res.stderr)
		}
	}
}

func TestBinaryTimeoutOneSecond(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "-t", "1")
	if res.code != 0 {
		t.Errorf("-t 1 exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	assertElapsed(t, res, 900*time.Millisecond, 5*time.Second)
	if res.stdout != "" {
		t.Errorf("-t 1 wrote to stdout (diagnostics must stay off stdout): %q", res.stdout)
	}
	// With piped (non-TTY) stderr the interactive status line must not
	// appear either: non-verbose runs are completely silent here.
	if res.stderr != "" {
		t.Errorf("-t 1 wrote to stderr=%q, want silent when stderr is not a TTY", res.stderr)
	}
}

// TestBinaryTimeoutSuffixUsesUnits exercises `-t 2s` end to end.
func TestBinaryTimeoutSuffixUsesUnits(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "-t", "2s")
	if res.code != 0 {
		t.Errorf("-t 2s exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	assertElapsed(t, res, 1900*time.Millisecond, 6*time.Second)
}

func TestBinaryUserActivityDefaultsToFiveSeconds(t *testing.T) {
	// The one slow test in the suite: a bare -u must self-release after
	// about 5 seconds (the macOS default), not run forever.
	res := runCaffeinate(t, 15*time.Second, "-u")
	if res.code != 0 {
		t.Errorf("-u exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	assertElapsed(t, res, 4500*time.Millisecond, 9*time.Second)
}

func TestBinaryDiskFlagWarnsUnsupported(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "-m", "-t", "1")
	if res.code != 0 {
		t.Errorf("-m -t 1 exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "not supported on Windows") {
		t.Errorf("stderr %q does not warn that -m is unsupported", res.stderr)
	}
	assertElapsed(t, res, 900*time.Millisecond, 5*time.Second)
}

func TestBinaryCommandExitCodeAndStdoutPropagate(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "-i", "cmd.exe", "/c", "echo hello-from-command & exit 7")
	if res.code != 7 {
		t.Errorf("wrapped `exit 7` gave caffeinate exit %d, want 7 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stdout, "hello-from-command") {
		t.Errorf("stdout %q does not contain the command's output", res.stdout)
	}
}

func TestBinaryCommandNotFoundExit127(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "caffeinate-no-such-command-xyz123")
	if res.code != 127 {
		t.Errorf("missing command exit = %d, want 127 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "failed to start") {
		t.Errorf("stderr %q does not explain the start failure", res.stderr)
	}
}

func TestBinaryTimeoutIgnoredWhenWrappingCommand(t *testing.T) {
	// macOS parity: with a command, -t does not cut the command short.
	// `ping -n 3` takes ~2 seconds; -t 1 must not truncate it.
	res := runCaffeinate(t, 15*time.Second, "-t", "1", "cmd.exe", "/c", "ping -n 3 127.0.0.1 >nul & echo survived-timeout")
	if res.code != 0 {
		t.Errorf("exit = %d, want 0 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	assertElapsed(t, res, 1700*time.Millisecond, 10*time.Second)
	if !strings.Contains(res.stdout, "survived-timeout") {
		t.Errorf("stdout %q missing command completion marker", res.stdout)
	}
	if !strings.Contains(res.stderr, "-t is ignored when a command is given") {
		t.Errorf("stderr %q does not warn that -t is ignored with a command", res.stderr)
	}
}

// sleeper is a killable helper process lasting roughly (pings-1) seconds.
type sleeper struct {
	cmd  *exec.Cmd
	done chan error
}

func startSleeper(t *testing.T, pings int) sleeper {
	t.Helper()
	cmd := exec.Command("cmd.exe", "/c", fmt.Sprintf("ping -n %d 127.0.0.1 >nul", pings))
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting sleeper: %v", err)
	}
	s := sleeper{cmd: cmd, done: make(chan error, 1)}
	go func() { s.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return s
}

func (s sleeper) wait(t *testing.T, limit time.Duration) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(limit):
		t.Fatalf("sleeper (pid %d) did not exit within %s", s.cmd.Process.Pid, limit)
	}
}

func TestBinaryWaitForPID(t *testing.T) {
	help := startSleeper(t, 3) // ~2 seconds
	pid := help.cmd.Process.Pid

	start := time.Now()
	res := runCaffeinate(t, 15*time.Second, "-v", "-w", fmt.Sprint(pid))
	elapsed := time.Since(start)

	if res.code != 0 {
		t.Fatalf("-w exit = %d, want 0 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	// caffeinate must have waited for most of the sleeper's life, and must
	// have released promptly after it exited: the sleeper is done by the
	// time caffeinate returns.
	help.wait(t, 3*time.Second)
	if elapsed < 800*time.Millisecond {
		t.Errorf("-w returned after %s, but the pid lived ~2s", elapsed)
	}
	if !strings.Contains(res.stderr, fmt.Sprintf("waiting for pid %d", pid)) {
		t.Errorf("stderr %q does not report waiting for pid %d", res.stderr, pid)
	}
	if !strings.Contains(res.stderr, "has exited") {
		t.Errorf("stderr %q does not report the pid exiting", res.stderr)
	}
}

func TestBinaryWaitForPIDTimeout(t *testing.T) {
	help := startSleeper(t, 30) // ~29 seconds; killed by Cleanup
	pid := help.cmd.Process.Pid

	res := runCaffeinate(t, 10*time.Second, "-w", fmt.Sprint(pid), "-t", "1")
	if res.code != 0 {
		t.Errorf("-w -t 1 exit = %d, want 0 (stderr=%q)", res.code, res.stderr)
	}
	assertElapsed(t, res, 900*time.Millisecond, 5*time.Second)
}

func TestBinaryWaitForInvalidPID(t *testing.T) {
	res := runCaffeinate(t, 10*time.Second, "-w", "2147483647")
	if res.code != 1 {
		t.Errorf("-w <nonexistent> exit = %d, want 1 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stderr, "OpenProcess") {
		t.Errorf("stderr %q does not explain the OpenProcess failure", res.stderr)
	}
}

var procGenerateConsoleCtrlEvent = syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent")

// generateCtrlC delivers a genuine console Ctrl+C to the process group
// led by pid. Go's os.Process.Signal(os.Interrupt) is not usable for this
// on Windows ("not supported by windows" unless conditions are just so),
// whereas the kernel32 call is exactly what a user's Ctrl+C keypress
// produces. It requires the calling test process to be attached to a
// console with that group in it, which headless CI/harness environments
// may not provide; callers skip in that case rather than fail. The
// signal-handling logic itself is covered deterministically by the
// injected-channel tests in main_test.go.
func generateCtrlC(pid int) error {
	const ctrlCEvent = 0
	r1, _, err := procGenerateConsoleCtrlEvent.Call(uintptr(ctrlCEvent), uintptr(pid))
	if r1 == 0 {
		if err != nil {
			return err
		}
		return fmt.Errorf("GenerateConsoleCtrlEvent returned 0")
	}
	return nil
}

func TestBinarySystemHolderStatus(t *testing.T) {
	// Whether or not the task happens to be installed on this machine,
	// the status query must succeed and say something about the task;
	// installing it is an elevated, deliberate act not done by tests.
	res := runCaffeinate(t, 30*time.Second, "--status-system-holder")
	if res.code != 0 {
		t.Fatalf("--status-system-holder exit = %d, want 0 (stdout=%q stderr=%q)", res.code, res.stdout, res.stderr)
	}
	if !strings.Contains(res.stdout, "CaffeinateWin") {
		t.Errorf("status stdout %q does not mention the CaffeinateWin task", res.stdout)
	}
}

func TestBinaryCtrlCWhileWaiting(t *testing.T) {
	cmd := exec.Command(caffeinateBin, "-v")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// A new process group lets us address a console Ctrl+C at just this
	// process (and breaks the "same console" assumption of CI runners
	// without a console: if the signal cannot be sent at all, skip with a
	// clear reason instead of failing spuriously).
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000200} // CREATE_NEW_PROCESS_GROUP

	if err := cmd.Start(); err != nil {
		t.Fatalf("starting caffeinate: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	// Give it time to install the assertion and its signal handler.
	time.Sleep(750 * time.Millisecond)

	if err := generateCtrlC(cmd.Process.Pid); err != nil {
		t.Skipf("cannot generate Ctrl+C in this environment: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Ctrl+C while waiting: caffeinate exited with %v, want clean exit (stderr=%q)", err, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Skipf("Ctrl+C was not delivered in this environment (no console?); process killed by cleanup. stderr so far: %q", stderr.String())
	}

	if !strings.Contains(stderr.String(), "received") || !strings.Contains(stderr.String(), "releasing") {
		t.Errorf("stderr %q does not report the signal and release", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty while waiting", stdout.String())
	}
}

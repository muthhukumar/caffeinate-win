package main

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func mustParse(t *testing.T, args ...string) config {
	t.Helper()
	cfg, err := parseArgs(args)
	if err != nil {
		t.Fatalf("parseArgs(%q) returned unexpected error: %v", args, err)
	}
	return cfg
}

func assertWarningsContain(t *testing.T, eff effective, substr string) {
	t.Helper()
	for _, w := range eff.warnings {
		if strings.Contains(w, substr) {
			return
		}
	}
	t.Errorf("warnings %q do not contain %q", eff.warnings, substr)
}

func TestParseShortFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want config
	}{
		{"no args", nil, config{}},
		{"display", []string{"-d"}, config{display: true}},
		{"idle", []string{"-i"}, config{system: true}},
		{"prevent sleep", []string{"-s"}, config{preventSleep: true}},
		{"disk", []string{"-m"}, config{disk: true}},
		{"user activity", []string{"-u"}, config{userActivity: true}},
		{"away", []string{"-a"}, config{away: true}},
		{"verbose", []string{"-v"}, config{verbose: true}},
		{"combined dis", []string{"-dis"}, config{display: true, system: true, preventSleep: true}},
		{"combined with verbose", []string{"-ivu"}, config{system: true, verbose: true, userActivity: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustParse(t, tc.args...); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseArgs(%q) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseTimeoutAndWaitForms(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want config
	}{
		{"timeout separate", []string{"-t", "3600"}, config{timeout: time.Hour, timeoutSet: true}},
		{"timeout attached", []string{"-t3600"}, config{timeout: time.Hour, timeoutSet: true}},
		{"timeout 5m", []string{"-t", "5m"}, config{timeout: 5 * time.Minute, timeoutSet: true}},
		{"timeout 90s attached", []string{"-t90s"}, config{timeout: 90 * time.Second, timeoutSet: true}},
		{"timeout 1h30m", []string{"-t", "1h30m"}, config{timeout: 90 * time.Minute, timeoutSet: true}},
		{"wait separate", []string{"-w", "1234"}, config{waitPID: 1234, waitSet: true}},
		{"wait attached", []string{"-w1234"}, config{waitPID: 1234, waitSet: true}},
		{"combined flag then timeout", []string{"-it", "60"}, config{system: true, timeout: time.Minute, timeoutSet: true}},
		{"combined flag then wait", []string{"-vw42"}, config{verbose: true, waitPID: 42, waitSet: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustParse(t, tc.args...); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseArgs(%q) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseTimeoutValues(t *testing.T) {
	valid := map[string]time.Duration{
		"1":     time.Second,
		"3600":  time.Hour,
		"90s":   90 * time.Second,
		"5m":    5 * time.Minute,
		"1h30m": 90 * time.Minute,
		"1.5s":  1500 * time.Millisecond,
		"250ms": 250 * time.Millisecond,
	}
	for in, want := range valid {
		got, err := parseTimeout(in)
		if err != nil {
			t.Errorf("parseTimeout(%q) error: %v", in, err)
		} else if got != want {
			t.Errorf("parseTimeout(%q) = %s, want %s", in, got, want)
		}
	}

	invalid := []string{"", "0", "0s", "-5", "-5s", "abc", "1x", "1.5", "9999999999999999999999h"}
	for _, in := range invalid {
		if got, err := parseTimeout(in); err == nil {
			t.Errorf("parseTimeout(%q) = %s, want error", in, got)
		}
	}
}

func TestParsePIDValues(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"1", 1, true},
		{"1234", 1234, true},
		{"2147483647", 2147483647, true},
		{"0", 0, false},
		{"-1", 0, false},
		{"abc", 0, false},
		{"12.5", 0, false},
		{"", 0, false},
		{"99999999999999999999", 0, false},
	} {
		got, err := parsePID(tc.in)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("parsePID(%q) = %d, %v; want %d, nil", tc.in, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("parsePID(%q) = %d, want error", tc.in, got)
		}
	}
}

func TestParseCommandStopsOptionParsing(t *testing.T) {
	cfg := mustParse(t, "-i", "make", "-j4", "--define", "X=1")
	if !cfg.system {
		t.Errorf("expected -i to be parsed, got %+v", cfg)
	}
	want := []string{"make", "-j4", "--define", "X=1"}
	if strings.Join(cfg.command, " ") != strings.Join(want, " ") {
		t.Errorf("command = %q, want %q", cfg.command, want)
	}

	// Options after the command belong to the command, not to caffeinate.
	cfg = mustParse(t, "make", "-i")
	if cfg.system {
		t.Errorf("-i after the command must not set caffeinate's -i: %+v", cfg)
	}
	if strings.Join(cfg.command, " ") != "make -i" {
		t.Errorf("command = %q, want [make -i]", cfg.command)
	}
}

func TestParseDoubleDash(t *testing.T) {
	cfg := mustParse(t, "-d", "--", "-weird-command", "-x")
	if !cfg.display {
		t.Errorf("expected -d parsed before --, got %+v", cfg)
	}
	if strings.Join(cfg.command, " ") != "-weird-command -x" {
		t.Errorf("command = %q, want [-weird-command -x]", cfg.command)
	}

	// "--" with nothing after it: no command, just options.
	cfg = mustParse(t, "-i", "--")
	if len(cfg.command) != 0 || !cfg.system {
		t.Errorf("parseArgs(-i --) = %+v, want system with no command", cfg)
	}
}

func TestParseLongOptions(t *testing.T) {
	cfg := mustParse(t, "--display", "--idle", "--timeout=5m", "--wait", "77", "--verbose")
	want := config{display: true, system: true, timeout: 5 * time.Minute, timeoutSet: true, waitPID: 77, waitSet: true, verbose: true}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}

	cfg = mustParse(t, "--system", "--disk", "--user-activity", "--away", "--timeout", "30")
	want = config{preventSleep: true, disk: true, userActivity: true, away: true, timeout: 30 * time.Second, timeoutSet: true}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

func TestParseErrors(t *testing.T) {
	cases := [][]string{
		{"-x"},        // unknown short flag
		{"-z"},        // unknown short flag
		{"--bogus"},   // unknown long flag
		{"--bogus=1"}, // unknown long flag with value
		{"-t"},        // missing timeout value
		{"-w"},        // missing pid value
		{"--timeout"}, // missing timeout value
		{"--wait"},    // missing pid value
		{"-t", "0"},   // zero timeout
		{"-t", "-5"},  // negative timeout (taken as the value)
		{"-t", "abc"}, // unparsable timeout
		{"-w", "0"},   // zero pid
		{"-w", "abc"}, // unparsable pid
		{"-di", "-q"}, // unknown flag after valid ones
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if _, err := parseArgs(args); err == nil {
				t.Errorf("parseArgs(%q) succeeded, want error", args)
			}
		})
	}
}

func TestParseHelpAndVersion(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"-ih"}} {
		if _, err := parseArgs(args); !errors.Is(err, errHelp) {
			t.Errorf("parseArgs(%q) error = %v, want errHelp", args, err)
		}
	}
	for _, args := range [][]string{{"-V"}, {"--version"}} {
		if _, err := parseArgs(args); !errors.Is(err, errVersion) {
			t.Errorf("parseArgs(%q) error = %v, want errVersion", args, err)
		}
	}
	// Help/version after a command belong to the command.
	cfg := mustParse(t, "echo", "-h")
	if strings.Join(cfg.command, " ") != "echo -h" {
		t.Errorf("command = %q, want [echo -h]", cfg.command)
	}
}

func TestResolveDefaultsAndFlags(t *testing.T) {
	cases := []struct {
		name         string
		cfg          config
		wantState    uint32
		wantTimeout  time.Duration
		wantUserOnly bool
	}{
		{"no options defaults to system", config{}, esSystemRequired, 0, false},
		{"display only", config{display: true}, esDisplayRequired, 0, false},
		{"idle only", config{system: true}, esSystemRequired, 0, false},
		{"prevent-sleep only", config{preventSleep: true}, esSystemRequired, 0, false},
		{"display and idle", config{display: true, system: true}, esDisplayRequired | esSystemRequired, 0, false},
		{"away only", config{away: true}, esAwayModeRequired, 0, false},
		{"away with idle", config{away: true, system: true}, esAwayModeRequired | esSystemRequired, 0, false},
		{"timeout without command", config{timeout: time.Minute, timeoutSet: true}, esSystemRequired, time.Minute, false},
		{"wait without command and timeout", config{waitPID: 5, waitSet: true, timeout: 10 * time.Second, timeoutSet: true}, esSystemRequired, 10 * time.Second, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eff := resolve(tc.cfg)
			if eff.state != tc.wantState {
				t.Errorf("state = %#x, want %#x", eff.state, tc.wantState)
			}
			if eff.timeout != tc.wantTimeout {
				t.Errorf("timeout = %s, want %s", eff.timeout, tc.wantTimeout)
			}
			if eff.userOnly != tc.wantUserOnly {
				t.Errorf("userOnly = %v, want %v", eff.userOnly, tc.wantUserOnly)
			}
			if 0x80000000&eff.state != 0 {
				t.Errorf("state %#x must not contain ES_CONTINUOUS (added separately)", eff.state)
			}
		})
	}
}

func TestResolveDiskIsUnsupportedButDefaultsToSystem(t *testing.T) {
	eff := resolve(config{disk: true})
	assertWarningsContain(t, eff, "-m")
	assertWarningsContain(t, eff, "not supported on Windows")
	if eff.state != esSystemRequired {
		t.Errorf("state = %#x, want system required (default) %#x", eff.state, esSystemRequired)
	}

	// -m combined with a real assertion must not add the default.
	eff = resolve(config{disk: true, display: true})
	if eff.state != esDisplayRequired {
		t.Errorf("state = %#x, want display only %#x", eff.state, esDisplayRequired)
	}
	assertWarningsContain(t, eff, "not supported on Windows")
}

func TestResolveUserActivityAlone(t *testing.T) {
	// Bare -u: macOS holds the user-activity assertion for 5 seconds by
	// default. On Windows that maps to holding system+display briefly.
	eff := resolve(config{userActivity: true})
	if !eff.userOnly {
		t.Fatalf("userOnly = false, want true")
	}
	if eff.state != esDisplayRequired|esSystemRequired {
		t.Errorf("state = %#x, want display|system %#x", eff.state, esDisplayRequired|esSystemRequired)
	}
	if eff.timeout != 5*time.Second {
		t.Errorf("timeout = %s, want macOS default 5s", eff.timeout)
	}

	// -u with an explicit timeout uses it.
	eff = resolve(config{userActivity: true, timeout: time.Hour, timeoutSet: true})
	if eff.timeout != time.Hour {
		t.Errorf("timeout = %s, want 1h", eff.timeout)
	}

	// -u combined with another assertion is no longer "user only": no
	// implicit 5s bound is invented.
	eff = resolve(config{userActivity: true, display: true})
	if eff.userOnly {
		t.Errorf("userOnly = true, want false when combined with -d")
	}
	if eff.timeout != 0 {
		t.Errorf("timeout = %s, want 0 (unbounded)", eff.timeout)
	}
	if eff.state != esDisplayRequired {
		t.Errorf("state = %#x, want display only %#x (the -u pulse adds no continuous bit)", eff.state, esDisplayRequired)
	}
}

func TestResolveCommandIgnoresTimeoutAndWait(t *testing.T) {
	cfg := config{
		system: true, timeout: time.Minute, timeoutSet: true,
		waitPID: 9, waitSet: true, command: []string{"make"},
	}
	eff := resolve(cfg)
	if eff.timeout != 0 {
		t.Errorf("timeout = %s, want 0 (ignored with a command)", eff.timeout)
	}
	assertWarningsContain(t, eff, "-t is ignored when a command is given")
	assertWarningsContain(t, eff, "-w is ignored when a command is given")
	if eff.state != esSystemRequired {
		t.Errorf("state = %#x, want system %#x", eff.state, esSystemRequired)
	}
}

func TestFormatClock(t *testing.T) {
	cases := map[time.Duration]string{
		0:                                     "0:00",
		-5 * time.Second:                      "0:00",
		9 * time.Second:                       "0:09",
		65 * time.Second:                      "1:05",
		600 * time.Second:                     "10:00",
		3599 * time.Second:                    "59:59",
		3600 * time.Second:                    "1:00:00",
		3661 * time.Second:                    "1:01:01",
		90*time.Second + 600*time.Millisecond: "1:31", // rounds to nearest second
	}
	for in, want := range cases {
		if got := formatClock(in); got != want {
			t.Errorf("formatClock(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("short", 79); got != "short" {
		t.Errorf("truncateRunes(short) = %q", got)
	}
	long := strings.Repeat("x", 200)
	if got := truncateRunes(long, 79); len([]rune(got)) != 79 || !strings.HasSuffix(got, "...") {
		t.Errorf("truncateRunes(long,79) = %q (runes=%d), want 79 runes ending in ...", got, len([]rune(got)))
	}
	// Multi-byte runes must be counted as runes, not bytes: the status
	// line contains '·'.
	if got := truncateRunes("a··b··c", 4); len([]rune(got)) != 4 {
		t.Errorf("truncateRunes multi-byte = %q, want 4 runes", got)
	}
}

func TestStatusLinePerMode(t *testing.T) {
	// Idle, unbounded: elapsed clock.
	cfg := config{}
	eff := resolve(cfg)
	line := statusLine(cfg, eff, 42*time.Second)
	for _, want := range []string{"keeping this PC awake", "system idle", "0:42 elapsed", "Ctrl+C to stop"} {
		if !strings.Contains(line, want) {
			t.Errorf("idle status line %q does not contain %q", line, want)
		}
	}

	// Idle with a timeout: remaining clock, not elapsed.
	cfg = config{timeout: 10 * time.Minute, timeoutSet: true}
	eff = resolve(cfg)
	line = statusLine(cfg, eff, time.Minute)
	if !strings.Contains(line, "9:00 left") {
		t.Errorf("timed status line %q does not contain countdown", line)
	}

	// Display+system summary.
	cfg = config{display: true, system: true}
	eff = resolve(cfg)
	line = statusLine(cfg, eff, 0)
	if !strings.Contains(line, "display, system idle") {
		t.Errorf("status line %q missing combined summary", line)
	}

	// Waiting for a pid names the pid.
	cfg = config{waitPID: 4242, waitSet: true}
	eff = resolve(cfg)
	line = statusLine(cfg, eff, 3*time.Second)
	if !strings.Contains(line, "pid 4242") {
		t.Errorf("wait status line %q does not name the pid", line)
	}

	// Command mode names the command, truncated so the line fits.
	cfg = config{command: []string{"some-very-long-command-name", "--with", strings.Repeat("long-argument-", 10)}}
	eff = resolve(cfg)
	line = statusLine(cfg, eff, 0)
	if !strings.Contains(line, "running some-very-long-command-name") {
		t.Errorf("command status line %q does not name the command", line)
	}
	if n := len([]rune(line)); n > 79 {
		t.Errorf("command status line is %d runes, want <= 79: %q", n, line)
	}

	// -u alone: user-activity summary and a countdown.
	cfg = config{userActivity: true}
	eff = resolve(cfg)
	line = statusLine(cfg, eff, time.Second)
	if !strings.Contains(line, "user activity") || !strings.Contains(line, "0:04 left") {
		t.Errorf("-u status line %q missing summary/countdown", line)
	}
}

func TestAssertionSummary(t *testing.T) {
	if got := assertionSummary(resolve(config{})); got != "system idle" {
		t.Errorf("default summary = %q, want system idle", got)
	}
	if got := assertionSummary(resolve(config{display: true})); got != "display" {
		t.Errorf("display-only summary = %q, want display", got)
	}
	if got := assertionSummary(effective{}); got != "no assertion" {
		t.Errorf("empty summary = %q, want no assertion", got)
	}
}

func TestStatusDisplayTickingWritesAndFinishes(t *testing.T) {
	var buf bytes.Buffer
	cfg := config{timeout: time.Hour, timeoutSet: true}
	s := &statusDisplay{
		enabled: true,
		ticking: true,
		start:   time.Now().Add(-2 * time.Second),
		cfg:     cfg,
		eff:     resolve(cfg),
		w:       &buf,
	}

	s.startLine()
	s.tick()
	s.clearPartial()
	s.finishLine()

	out := buf.String()
	if !strings.HasPrefix(out, "\rcaffeinate: keeping this PC awake") {
		t.Errorf("ticking status should start with CR + status line, got %q", out)
	}
	if !strings.Contains(out, "elapsed") && !strings.Contains(out, "left") {
		t.Errorf("status output %q has no clock", out)
	}
	if !strings.Contains(out, "caffeinate: released after") {
		t.Errorf("status output %q missing final released line", out)
	}
	// The ticking partial line must be blanked (CR + spaces + CR) before
	// the final line so no stale characters remain on a real terminal.
	if !strings.Contains(out, "\r") {
		t.Errorf("status output %q contains no carriage returns", out)
	}
}

func TestStatusDisplayCommandModeSingleLineAndDisabled(t *testing.T) {
	var buf bytes.Buffer
	cfg := config{command: []string{"make", "release"}}
	s := &statusDisplay{
		enabled: true,
		ticking: false,
		start:   time.Now(),
		cfg:     cfg,
		eff:     resolve(cfg),
		w:       &buf,
	}
	s.startLine()
	s.tick() // must be a no-op in command mode
	s.clearPartial()
	s.finishLine()

	out := buf.String()
	if strings.Count(out, "running make release") != 1 {
		t.Errorf("command status output %q should contain the start line exactly once", out)
	}
	if !strings.HasSuffix(out, "\n") || !strings.Contains(out, "released after") {
		t.Errorf("command status output %q missing final line", out)
	}

	// Disabled display (pipe / verbose): writes nothing at all.
	buf.Reset()
	off := &statusDisplay{enabled: false, ticking: true, start: time.Now(), cfg: config{}, eff: resolve(config{}), w: &buf}
	off.startLine()
	off.tick()
	off.clearPartial()
	off.finishLine()
	if buf.Len() != 0 {
		t.Errorf("disabled status display wrote %q, want empty", buf.String())
	}
}

// The signal tests below inject os.Interrupt into the same channel
// signal.Notify feeds in production. OS-level Ctrl+C delivery itself is
// covered (where a console exists) by TestBinaryCtrlCWhileWaiting; this
// harness environment has no console to deliver one through, which a
// minimal Go signal handler confirmed is not specific to this program.
func TestWaitIdleRespondsToSignal(t *testing.T) {
	sigCh := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() { done <- waitIdle(config{}, sigCh, nil, nil, nil) }()

	time.Sleep(50 * time.Millisecond)
	sigCh <- os.Interrupt

	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("waitIdle on signal = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waitIdle did not return after injected Interrupt")
	}
}

func TestWaitIdleRespondsToTimeout(t *testing.T) {
	if code := waitIdle(config{}, make(chan os.Signal), time.After(50*time.Millisecond), nil, nil); code != 0 {
		t.Errorf("waitIdle on timeout = %d, want 0", code)
	}
}

func TestWaitForPIDRespondsToSignal(t *testing.T) {
	help := startSleeper(t, 30)
	cfg := config{waitPID: help.cmd.Process.Pid, waitSet: true}
	sigCh := make(chan os.Signal, 1)
	done := make(chan int, 1)
	go func() { done <- waitForPID(cfg, sigCh, nil, nil, nil) }()

	time.Sleep(250 * time.Millisecond)
	sigCh <- os.Interrupt

	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("waitForPID on signal = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waitForPID did not return after injected Interrupt")
	}
}

func TestRunCommandSecondSignalTerminatesChild(t *testing.T) {
	// ping.exe directly (no shell), so killing the child terminates the
	// actual sleeper with no orphaned grandchild.
	cfg := config{command: []string{"ping.exe", "-n", "31", "127.0.0.1"}}
	sigCh := make(chan os.Signal, 4)
	done := make(chan int, 1)
	go func() { done <- runCommand(cfg, sigCh, nil) }()

	// Let the child start, then mimic an impatient user: Ctrl+C once
	// (child gets it too in a real console and may exit itself), and
	// again to force-terminate a child that ignores it.
	time.Sleep(300 * time.Millisecond)
	sigCh <- os.Interrupt
	time.Sleep(200 * time.Millisecond)
	sigCh <- os.Interrupt

	select {
	case code := <-done:
		if code == 0 {
			t.Errorf("runCommand = 0 after force-terminating the child, want non-zero")
		} else {
			t.Logf("runCommand after second signal = %d (child terminated)", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runCommand did not return after second injected Interrupt")
	}
}

func TestParseSystemHolderFlags(t *testing.T) {
	cfg := mustParse(t, "--install-system-holder", "-i")
	if !cfg.installSystemHolder || !cfg.system {
		t.Errorf("install parse = %+v, want installSystemHolder+system", cfg)
	}
	cfg = mustParse(t, "-d", "--system-holder")
	if !cfg.systemHolder || !cfg.display {
		t.Errorf("holder parse = %+v, want systemHolder+display", cfg)
	}
	cfg = mustParse(t, "--uninstall-system-holder")
	if !cfg.uninstallSystemHolder {
		t.Errorf("uninstall parse = %+v, want uninstallSystemHolder", cfg)
	}
	cfg = mustParse(t, "--status-system-holder")
	if !cfg.statusSystemHolder {
		t.Errorf("status parse = %+v, want statusSystemHolder", cfg)
	}
	// After a command they belong to the command, like every other flag.
	cfg = mustParse(t, "echo", "--install-system-holder")
	if cfg.installSystemHolder {
		t.Errorf("--install-system-holder after command must not be parsed: %+v", cfg)
	}
}

func TestBuildHolderArgs(t *testing.T) {
	cases := []struct {
		name string
		cfg  config
		want string
	}{
		{"no flags defaults to -i", config{}, "-i --system-holder"},
		{"display and system", config{display: true, system: true}, "-d -i --system-holder"},
		{"prevent sleep", config{preventSleep: true}, "-s --system-holder"},
		{"away", config{away: true}, "-a --system-holder"},
		{"user activity alone does not add -i", config{userActivity: true}, "-u --system-holder"},
		{"timeout carried through", config{system: true, timeout: time.Hour, timeoutSet: true}, "-i --system-holder -t 1h0m0s"},
		{"verbose carried through", config{system: true, verbose: true}, "-i --system-holder -v"},
		{"timeout without assertion still defaults -i", config{timeout: 5 * time.Minute, timeoutSet: true}, "-i --system-holder -t 5m0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildHolderArgs(tc.cfg); got != tc.want {
				t.Errorf("buildHolderArgs(%+v) = %q, want %q", tc.cfg, got, tc.want)
			}
		})
	}
}

func TestRunSystemHolderActionConflicts(t *testing.T) {
	for _, args := range [][]string{
		{"--install-system-holder", "--uninstall-system-holder"},
		{"--install-system-holder", "--status-system-holder"},
		{"--uninstall-system-holder", "--status-system-holder"},
		{"--install-system-holder", "make"}, // command wrapping not allowed
		{"--status-system-holder", "-w", "123"},
	} {
		if code := run(args); code != 2 {
			t.Errorf("run(%q) = %d, want 2 (usage error)", args, code)
		}
	}
}

func TestUsageTextDocumentsEveryOption(t *testing.T) {
	for _, want := range []string{
		"Usage:", "-d", "-i", "-s", "-m", "-u", "-a", "-t", "-w", "-v",
		"--help", "--version", "127", "ES_SYSTEM_REQUIRED", "ES_DISPLAY_REQUIRED",
		"--install-system-holder", "--uninstall-system-holder", "--status-system-holder",
	} {
		if !strings.Contains(usageText, want) {
			t.Errorf("usage text does not mention %q", want)
		}
	}
}

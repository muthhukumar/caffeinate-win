// caffeinate-win is a Windows port of macOS caffeinate.
//
// It uses SetThreadExecutionState (kernel32) with ES_CONTINUOUS to hold
// system/display idle assertions for as long as it runs: indefinitely, for a
// timeout, while waiting for a pid (-w), or while a wrapped command runs.
//
// The execution state is per OS thread, and Go goroutines migrate between OS
// threads, so main locks itself to one OS thread (runtime.LockOSThread) for
// its whole lifetime. The set, the wait, and the clear all happen on that
// thread. If the process is killed outright, Windows releases the state
// automatically when the thread dies.
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// version is overridden at release-build time with
// -ldflags "-X main.version=<ver>".
var version = "0.2.0"

// reapplyInterval is how often the held assertions are re-applied. Windows
// can drop execution-state and power requests across a resume or an AC/DC
// transition, so periodic re-application makes the hold self-healing
// instead of silently lapsing (the bug class behind several PowerToys
// Awake regressions). Re-applying SetThreadExecutionState is idempotent;
// the power-request backend clears before re-setting for the same reason.
const reapplyInterval = 30 * time.Second

var (
	errHelp    = errors.New("help requested")
	errVersion = errors.New("version requested")
)

const usageText = `caffeinate-win - prevent Windows from sleeping on behalf of a command
Windows port of macOS caffeinate, implemented with SetThreadExecutionState.

Usage:
  caffeinate [options] [command [arguments...]]
  caffeinate [options] -- command [arguments...]

Options (short forms match macOS caffeinate):
  -d            Prevent the display from sleeping (ES_DISPLAY_REQUIRED)
  -i            Prevent the system from idle sleeping (ES_SYSTEM_REQUIRED)
  -s            Prevent the system from sleeping. On Windows this is the same
                as -i; there is no AC-power-only variant of the API.
  -m            Prevent the disk from idle sleeping. NOT supported on Windows
                (no such execution-state flag exists); warns and is ignored.
  -u            Declare user activity. Turns the display on, and holds the
                display/system assertion. Alone it lasts 5 seconds unless
                -t is given (same default as macOS).
  -a            Windows only: enable away mode (ES_AWAYMODE_REQUIRED). The
                machine appears to sleep while background work continues.
  -t timeout    Stop after timeout. Seconds as a plain number (3600), or a
                Go duration such as 30s, 5m, 1h30m. Ignored when a command
                is given (macOS parity): the assertion then lasts for the
                whole command.
  -w pid        Wait until the process with pid exits, then release the
                assertion. Ignored when a command is given (macOS parity).
  -v            Verbose: report assertions and state changes on stderr.
  -h, --help    Show this help.
  -V, --version Show version.

SYSTEM holder (screen off, work continues):
  --install-system-holder
                Register and start a scheduled task "CaffeinateWin" running
                caffeinate as SYSTEM (session 0) with the assertion flags
                given here (default -i). Its power requests survive the
                display turning off and session lock, unlike a normal
                user-session caffeinate on Modern Standby. Requires an
                elevated terminal. The display may turn off as usual;
                background work keeps running.
  --uninstall-system-holder
                Stop and delete the CaffeinateWin task (elevated).
  --status-system-holder
                Show the CaffeinateWin task status (schtasks query).
  --system-holder
                Internal marker recorded in the task action; running with
                it behaves exactly like a normal caffeinate invocation.

Long forms --display, --idle, --system, --disk, --user-activity, --away,
--timeout, --wait and --verbose are also accepted.

If no assertion option is given, -i is assumed (prevent idle system sleep).
The first non-option argument starts the command; everything after it is
passed to the command untouched. Use -- to run a command starting with '-'.

Examples:
  caffeinate                          Keep this PC awake until Ctrl+C
  caffeinate -d                       Keep the display on (and system awake)
  caffeinate -t 3600                  Keep awake for one hour
  caffeinate -u                       Wiggle for 5 seconds (turn display on)
  caffeinate -i make release          Build, keeping the system awake
  caffeinate -w 1234                  Keep awake until process 1234 exits
  caffeinate -- cmd /c build.bat      Wrap a batch file

Exit status:
  0     Success, timeout expired, or Ctrl+C while only waiting.
  1     An assertion or process-wait call failed, or the command failed
        to start for a reason other than "not found".
  2     Usage error (unknown option, bad -t/-w value).
  127   The wrapped command was not found.
  *     When wrapping a command, the command's own exit code is propagated.

Terminal output:
  In an interactive terminal (stderr is a TTY, and -v is not given) a
  one-line status is shown on stderr and, while only waiting, updated
  once a second with elapsed/remaining time. When stderr is a pipe or
  file, or when -v is given, caffeinate is silent apart from warnings
  and verbose logs. Diagnostics never go to stdout.

Notes/limitations (Windows, by design):
  - Closing the lid, pressing the power button, or an explicit user sleep
    request still sleep the PC. SetThreadExecutionState cannot override them.
  - The API does not stop the screen saver from starting.
  - Modern Standby (S0): a user-session hold (-i alone) does NOT survive
    the display turning off. Windows still enters Modern Standby at the
    display timeout even with system/execution power requests held
    (verified via powercfg /requests). For a reliable user-session hold
    also keep the display on (-d). To let the display turn off while work
    continues in the background, use --install-system-holder (elevated),
    which holds requests as SYSTEM. On battery, Windows also terminates
    system/execution requests 5 minutes after the sleep timeout on S0.
    Holding awake drains battery; assertions are released on exit.
  - -m (disk idle) has no Windows equivalent and is ignored with a warning.
`

// config is the parsed command line, before macOS-parity resolution.
type config struct {
	display      bool // -d
	system       bool // -i
	preventSleep bool // -s (same bit as -i on Windows)
	disk         bool // -m (unsupported on Windows)
	userActivity bool // -u
	away         bool // -a (Windows only)
	timeout      time.Duration
	timeoutSet   bool
	waitPID      int
	waitSet      bool
	verbose      bool
	command      []string

	// SYSTEM scheduled-task holder management (see system_windows.go).
	systemHolder          bool // --system-holder (marker in the task action)
	installSystemHolder   bool // --install-system-holder
	uninstallSystemHolder bool // --uninstall-system-holder
	statusSystemHolder    bool // --status-system-holder
}

// effective is the resolved behaviour: the continuous execution-state bits to
// hold, an optional bound on how long to wait in "no command" modes, and the
// warnings to always show (as opposed to verbose-only notes).
type effective struct {
	state    uint32 // bits, without ES_CONTINUOUS
	names    []string
	timeout  time.Duration // 0 = no bound (command mode ignores -t entirely)
	userOnly bool
	warnings []string
}

// parseTimeout accepts a plain number of seconds ("3600", macOS syntax) or a
// Go duration with units ("30s", "5m", "1h30m").
func parseTimeout(s string) (time.Duration, error) {
	if s == "" {
		return 0, errors.New("empty timeout")
	}
	// A trailing letter means the caller is using duration units.
	if last := s[len(s)-1]; (last >= 'a' && last <= 'z') || (last >= 'A' && last <= 'Z') {
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid timeout %q: %w", s, err)
		}
		if d <= 0 {
			return 0, fmt.Errorf("invalid timeout %q: must be greater than zero", s)
		}
		return d, nil
	}
	secs, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid timeout %q: %w", s, err)
	}
	if secs <= 0 {
		return 0, fmt.Errorf("invalid timeout %q: must be greater than zero", s)
	}
	const maxDurationSecs = int64(1<<63-1) / int64(time.Second)
	if secs > maxDurationSecs {
		return 0, fmt.Errorf("invalid timeout %q: too large", s)
	}
	return time.Duration(secs) * time.Second, nil
}

func parsePID(s string) (int, error) {
	pid, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid pid %q: %w", s, err)
	}
	if pid <= 0 || int64(pid) > 0xFFFFFFFF {
		return 0, fmt.Errorf("invalid pid %q: must be a positive process id", s)
	}
	return pid, nil
}

// parseArgs parses caffeinate's own options. Parsing stops at the first
// non-option argument (or at "--"); the rest is the command to wrap and is
// returned untouched, exactly like macOS caffeinate.
func parseArgs(args []string) (config, error) {
	var cfg config

	// nextValue returns the value attached to an option (the rest of the
	// same argument, or the following argument) and advances i past it.
	nextValue := func(arg, rest string, i *int) (string, error) {
		if rest != "" {
			return rest, nil
		}
		if *i+1 >= len(args) {
			return "", fmt.Errorf("option %s requires an argument", arg)
		}
		*i++
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]

		if arg == "--" {
			cfg.command = args[i+1:]
			return cfg, nil
		}

		if strings.HasPrefix(arg, "--") {
			name := arg[2:]
			value := ""
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				value = name[eq+1:]
				name = name[:eq]
				hasValue = true
			}
			switch name {
			case "help":
				return cfg, errHelp
			case "version":
				return cfg, errVersion
			case "verbose":
				cfg.verbose = true
			case "system-holder":
				cfg.systemHolder = true
			case "install-system-holder":
				cfg.installSystemHolder = true
			case "uninstall-system-holder":
				cfg.uninstallSystemHolder = true
			case "status-system-holder":
				cfg.statusSystemHolder = true
			case "display":
				cfg.display = true
			case "idle":
				cfg.system = true
			case "system":
				cfg.preventSleep = true
			case "disk":
				cfg.disk = true
			case "user-activity", "user":
				cfg.userActivity = true
			case "away":
				cfg.away = true
			case "timeout", "wait":
				v := value
				if !hasValue {
					var err error
					v, err = nextValue("--"+name, "", &i)
					if err != nil {
						return cfg, err
					}
				}
				if name == "timeout" {
					d, err := parseTimeout(v)
					if err != nil {
						return cfg, err
					}
					cfg.timeout, cfg.timeoutSet = d, true
				} else {
					pid, err := parsePID(v)
					if err != nil {
						return cfg, err
					}
					cfg.waitPID, cfg.waitSet = pid, true
				}
			default:
				return cfg, fmt.Errorf("unknown option --%s", name)
			}
			continue
		}

		if strings.HasPrefix(arg, "-") && arg != "-" {
			cluster := arg[1:]
			consumed := false
			for j := 0; j < len(cluster); j++ {
				switch cluster[j] {
				case 'h':
					return cfg, errHelp
				case 'V':
					return cfg, errVersion
				case 'v':
					cfg.verbose = true
				case 'd':
					cfg.display = true
				case 'i':
					cfg.system = true
				case 's':
					cfg.preventSleep = true
				case 'm':
					cfg.disk = true
				case 'u':
					cfg.userActivity = true
				case 'a':
					cfg.away = true
				case 't', 'w':
					v, err := nextValue("-"+string(cluster[j]), cluster[j+1:], &i)
					if err != nil {
						return cfg, err
					}
					if cluster[j] == 't' {
						d, err := parseTimeout(v)
						if err != nil {
							return cfg, err
						}
						cfg.timeout, cfg.timeoutSet = d, true
					} else {
						pid, err := parsePID(v)
						if err != nil {
							return cfg, err
						}
						cfg.waitPID, cfg.waitSet = pid, true
					}
					consumed = true
				default:
					return cfg, fmt.Errorf("unknown option -%c", cluster[j])
				}
				if consumed {
					break // rest of the cluster was the option's value
				}
			}
			continue
		}

		// First non-option: this and everything after it is the command.
		cfg.command = args[i:]
		return cfg, nil
	}

	return cfg, nil
}

// resolve applies macOS caffeinate's rules, mapped to Windows flags:
//   - no effective assertion option  -> default to -i
//   - -m alone                        -> unsupported on Windows, so default
//     to -i and warn
//   - -u alone                        -> hold system+display for the -t
//     bound, defaulting to 5s (macOS does
//     exactly this)
//   - command present                 -> -t and -w are ignored (macOS does
//     exactly this) and warned about
func resolve(cfg config) effective {
	eff := effective{}

	if cfg.disk {
		eff.warnings = append(eff.warnings, "-m (prevent disk idle sleep) is not supported on Windows and will be ignored")
	}
	if len(cfg.command) > 0 && cfg.timeoutSet {
		eff.warnings = append(eff.warnings, "-t is ignored when a command is given; the assertion lasts for the command")
	}
	if len(cfg.command) > 0 && cfg.waitSet {
		eff.warnings = append(eff.warnings, "-w is ignored when a command is given")
	}

	continuousSpecified := cfg.display || cfg.system || cfg.preventSleep || cfg.away
	userOnly := cfg.userActivity && !continuousSpecified
	eff.userOnly = userOnly

	defaulted := false
	if !continuousSpecified && !userOnly {
		cfg.system = true
		defaulted = true
	}

	if cfg.display {
		eff.state |= esDisplayRequired
		eff.names = append(eff.names, "display (-d)")
	}
	if cfg.system {
		name := "system idle (-i)"
		if defaulted {
			name += " (default)"
		}
		eff.names = append(eff.names, name)
	}
	if cfg.preventSleep {
		eff.names = append(eff.names, "system sleep (-s, same as -i on Windows)")
	}
	if cfg.away {
		eff.names = append(eff.names, "away mode (-a)")
	}
	if cfg.system || cfg.preventSleep {
		eff.state |= esSystemRequired
	}
	if cfg.away {
		eff.state |= esAwayModeRequired
	}
	if userOnly {
		eff.state |= esDisplayRequired | esSystemRequired
		eff.names = append(eff.names, "user activity (-u)")
	} else if cfg.userActivity {
		eff.names = append(eff.names, "user activity (-u, one-shot pulse)")
	}

	if len(cfg.command) == 0 {
		switch {
		case userOnly && cfg.timeoutSet:
			eff.timeout = cfg.timeout
		case userOnly:
			eff.timeout = 5 * time.Second // macOS default for a bare -u
		case cfg.timeoutSet:
			eff.timeout = cfg.timeout
		}
	}

	return eff
}

// isTerminal reports whether f is a character device (a console on
// Windows), as opposed to a pipe or a regular file. Status output is shown
// only then, so scripts and redirected sessions stay clean and silent.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// formatClock renders a duration as m:ss or h:mm:ss (seconds are rounded).
func formatClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int64(d.Round(time.Second) / time.Second)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 3 {
		return string(r[:max])
	}
	return string(r[:max-3]) + "..."
}

// assertionSummary is the short human label for the held bits, e.g.
// "system idle", "display, system idle", "user activity".
func assertionSummary(eff effective) string {
	if eff.userOnly {
		return "user activity"
	}
	var parts []string
	if eff.state&esDisplayRequired != 0 {
		parts = append(parts, "display")
	}
	if eff.state&esSystemRequired != 0 {
		parts = append(parts, "system idle")
	}
	if eff.state&esAwayModeRequired != 0 {
		parts = append(parts, "away mode")
	}
	if len(parts) == 0 {
		return "no assertion"
	}
	return strings.Join(parts, ", ")
}

// statusLine builds the single interactive-terminal status line. It is kept
// to at most 79 runes so that once-a-second in-place updates (carriage
// return plus padding, with no ANSI escapes) do not wrap on typical
// terminals and work in legacy conhost as well as Windows Terminal.
func statusLine(cfg config, eff effective, elapsed time.Duration) string {
	var target string
	switch {
	case len(cfg.command) > 0:
		target = "running " + truncateRunes(strings.Join(cfg.command, " "), 34)
	case cfg.waitSet:
		target = fmt.Sprintf("waiting for pid %d to exit", cfg.waitPID)
	default:
		target = "keeping this PC awake"
	}

	var clock string
	if eff.timeout > 0 && len(cfg.command) == 0 {
		remaining := eff.timeout - elapsed
		if remaining < 0 {
			remaining = 0
		}
		clock = formatClock(remaining) + " left"
	} else {
		clock = formatClock(elapsed) + " elapsed"
	}

	line := fmt.Sprintf("caffeinate: %s (%s) · %s · Ctrl+C to stop", target, assertionSummary(eff), clock)
	return truncateRunes(line, 79)
}

// statusDisplay renders the interactive status on stderr. It is enabled
// only when stderr is a terminal and -v was not given (verbose mode already
// logs lines; enabled is computed by newStatusDisplay). In command mode it
// prints one start line and never redraws, so the command's own output is
// not disturbed; in wait-only modes it redraws once a second.
type statusDisplay struct {
	enabled bool
	ticking bool
	started bool
	start   time.Time
	prevLen int // in runes, for padding the previous line away
	cfg     config
	eff     effective
	w       io.Writer // os.Stderr in production; a buffer in tests
}

func newStatusDisplay(cfg config, eff effective) *statusDisplay {
	enabled := !cfg.verbose && isTerminal(os.Stderr)
	return &statusDisplay{
		enabled: enabled,
		ticking: enabled && len(cfg.command) == 0,
		start:   time.Now(),
		cfg:     cfg,
		eff:     eff,
		w:       os.Stderr,
	}
}

func (s *statusDisplay) startLine() {
	if !s.enabled || s.started {
		return
	}
	s.started = true
	line := statusLine(s.cfg, s.eff, 0)
	if s.ticking {
		fmt.Fprint(s.w, "\r"+line)
		s.prevLen = utf8.RuneCountInString(line)
	} else {
		fmt.Fprintln(s.w, line)
	}
}

// tick redraws the status line in place (wait-only modes, once a second).
func (s *statusDisplay) tick() {
	if !s.enabled || !s.ticking || !s.started {
		return
	}
	line := statusLine(s.cfg, s.eff, time.Since(s.start))
	pad := s.prevLen - utf8.RuneCountInString(line)
	if pad < 0 {
		pad = 0
	}
	fmt.Fprint(s.w, "\r"+line+strings.Repeat(" ", pad))
	s.prevLen = utf8.RuneCountInString(line)
}

func (s *statusDisplay) clearPartial() {
	if !s.enabled || !s.ticking || !s.started || s.prevLen == 0 {
		return
	}
	fmt.Fprint(s.w, "\r"+strings.Repeat(" ", s.prevLen)+"\r")
	s.prevLen = 0
}

// finishLine prints the closing "released after ..." line. The partially
// drawn ticking line, if any, must already have been cleared.
func (s *statusDisplay) finishLine() {
	if !s.enabled || !s.started {
		return
	}
	fmt.Fprintf(s.w, "caffeinate: released after %s (%s)\n",
		formatClock(time.Since(s.start)), assertionSummary(s.eff))
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func logVerbose(cfg config, format string, args ...interface{}) {
	if cfg.verbose {
		fmt.Fprintf(os.Stderr, "caffeinate: "+format+"\n", args...)
	}
}

func run(args []string) (exitCode int) {
	// The execution state belongs to the calling OS thread. Pin this
	// goroutine to one thread for the whole run so the set/wait/clear all
	// happen on the same thread; unlocking happens only after the deferred
	// clear below has run.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cfg, err := parseArgs(args)
	switch {
	case errors.Is(err, errHelp):
		fmt.Print(usageText)
		return 0
	case errors.Is(err, errVersion):
		fmt.Printf("caffeinate-win %s (windows)\n", version)
		return 0
	case err != nil:
		fmt.Fprintf(os.Stderr, "caffeinate: %s\n\n", err)
		fmt.Fprint(os.Stderr, usageText)
		return 2
	}

	// SYSTEM-holder management actions run before any assertion logic:
	// they register/query/kill a scheduled task that runs caffeinate
	// itself as SYSTEM. They cannot be combined with each other, a
	// wrapped command, or -w.
	actions := 0
	for _, on := range []bool{cfg.installSystemHolder, cfg.uninstallSystemHolder, cfg.statusSystemHolder} {
		if on {
			actions++
		}
	}
	if actions > 0 {
		if actions > 1 || len(cfg.command) > 0 || cfg.waitSet {
			fmt.Fprintln(os.Stderr, "caffeinate: --install-system-holder, --uninstall-system-holder and --status-system-holder are mutually exclusive and cannot be combined with a command or -w")
			fmt.Fprint(os.Stderr, usageText)
			return 2
		}
		switch {
		case cfg.installSystemHolder:
			return installSystemHolder(cfg)
		case cfg.uninstallSystemHolder:
			return uninstallSystemHolder()
		default:
			return statusSystemHolder()
		}
	}

	eff := resolve(cfg)
	for _, w := range eff.warnings {
		fmt.Fprintf(os.Stderr, "caffeinate: warning: %s\n", w)
	}
	// Interactive-terminal status (stderr only, never stdout). Created
	// before the pulse/assertion so elapsed time covers the whole hold;
	// drawn only after the assertion is actually held.
	status := newStatusDisplay(cfg, eff)

	if cfg.userActivity {
		if err := pulseUserActivity(); err != nil {
			fmt.Fprintf(os.Stderr, "caffeinate: warning: user-activity pulse failed: %v\n", err)
		} else {
			logVerbose(cfg, "declared user activity (idle timers reset)")
		}
	}

	if eff.state == 0 {
		// Unreachable with resolve's defaulting; keep a clear failure
		// rather than silently doing nothing if that ever changes.
		fmt.Fprintln(os.Stderr, "caffeinate: no assertion to hold")
		return 1
	}
	if _, err := setExecutionState(esContinuous | eff.state); err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: SetThreadExecutionState failed: %v\n", err)
		return 1
	}
	defer func() {
		status.clearPartial()
		if err := clearExecutionState(); err != nil {
			fmt.Fprintf(os.Stderr, "caffeinate: warning: clearing execution state failed: %v\n", err)
		} else {
			logVerbose(cfg, "released execution-state assertion(s): %s", strings.Join(eff.names, ", "))
		}
		status.finishLine()
	}()
	logVerbose(cfg, "holding assertion(s): %s", strings.Join(eff.names, ", "))
	if cfg.systemHolder {
		logVerbose(cfg, "running as SYSTEM holder (power requests survive display-off/lock)")
	}

	// Modern power-request backend, held alongside the legacy execution
	// state above. On Modern Standby (S0) systems the legacy
	// ES_SYSTEM_REQUIRED alone only resets the idle timer and does not
	// keep the machine out of connected standby once the display is off;
	// PowerRequestSystemRequired + PowerRequestExecutionRequired does.
	// Failure is a warning, not an error: the legacy assertion may still
	// be sufficient (e.g. on traditional S3 systems).
	var pr *powerRequest
	if created, err := createPowerRequest("caffeinate-win: " + strings.Join(eff.names, ", ")); err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: warning: PowerCreateRequest failed, continuing with legacy assertion only: %v\n", err)
	} else if err := created.apply(eff.state); err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: warning: PowerSetRequest failed, continuing with legacy assertion only: %v\n", err)
		_ = created.close()
	} else {
		pr = created
		defer func() {
			if err := pr.close(); err != nil {
				fmt.Fprintf(os.Stderr, "caffeinate: warning: clearing power request failed: %v\n", err)
			} else {
				logVerbose(cfg, "released power request(s)")
			}
		}()
		logVerbose(cfg, "holding power request(s): %s", strings.Join(eff.names, ", "))
	}

	status.startLine()

	// Re-apply both backends periodically so a request dropped across a
	// resume or AC/DC transition is restored instead of silently lapsing.
	reapply := func() {
		if _, err := setExecutionState(esContinuous | eff.state); err != nil {
			logVerbose(cfg, "re-applying execution state failed: %v", err)
		}
		if pr != nil {
			if err := pr.apply(eff.state); err != nil {
				logVerbose(cfg, "re-applying power request failed: %v", err)
			}
		}
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var timeoutCh <-chan time.Time
	if eff.timeout > 0 {
		timer := time.NewTimer(eff.timeout)
		defer timer.Stop()
		timeoutCh = timer.C
		logVerbose(cfg, "will release after %s unless stopped earlier", eff.timeout)
	}

	switch {
	case len(cfg.command) > 0:
		return runCommand(cfg, sigCh, reapply)
	case cfg.waitSet:
		return waitForPID(cfg, sigCh, timeoutCh, status, reapply)
	default:
		return waitIdle(cfg, sigCh, timeoutCh, status, reapply)
	}
}

// waitIdle holds the assertion until a signal arrives or the timeout
// expires. It is split out so tests can drive it with an injected signal
// channel instead of relying on OS console Ctrl+C delivery.
func waitIdle(cfg config, sigCh <-chan os.Signal, timeoutCh <-chan time.Time, status *statusDisplay, reapply func()) int {
	logVerbose(cfg, "waiting (Ctrl+C to release)")
	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if status != nil && status.ticking {
		ticker = time.NewTicker(time.Second)
		defer ticker.Stop()
		tickCh = ticker.C
	}
	var reapplyTicker *time.Ticker
	var reapplyCh <-chan time.Time
	if reapply != nil {
		reapplyTicker = time.NewTicker(reapplyInterval)
		defer reapplyTicker.Stop()
		reapplyCh = reapplyTicker.C
	}
	for {
		select {
		case sig := <-sigCh:
			logVerbose(cfg, "received %v, releasing", sig)
			return 0
		case <-timeoutCh:
			logVerbose(cfg, "timeout expired, releasing")
			return 0
		case <-tickCh:
			status.tick()
		case <-reapplyCh:
			reapply()
		}
	}
}

// runCommand starts the wrapped command with stdio inherited, waits for it,
// and propagates its exit code. Ctrl+C reaches the command directly (it is in
// the same console process group), so the first Ctrl+C seen here is only
// noted; a second one forces termination of a command that ignored the first.
func runCommand(cfg config, sigCh <-chan os.Signal, reapply func()) int {
	cmd := exec.Command(cfg.command[0], cfg.command[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	logVerbose(cfg, "running: %s", strings.Join(cfg.command, " "))
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: failed to start %q: %v\n", cfg.command[0], err)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) ||
			strings.Contains(err.Error(), "executable file not found") {
			return 127
		}
		return 1
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var reapplyTicker *time.Ticker
	var reapplyCh <-chan time.Time
	if reapply != nil {
		reapplyTicker = time.NewTicker(reapplyInterval)
		defer reapplyTicker.Stop()
		reapplyCh = reapplyTicker.C
	}

	signalsSeen := 0
	for {
		select {
		case err := <-done:
			if err == nil {
				return 0
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code := exitErr.ExitCode()
				if code < 0 {
					code = 1
				}
				return code
			}
			fmt.Fprintf(os.Stderr, "caffeinate: waiting for command failed: %v\n", err)
			return 1
		case sig := <-sigCh:
			signalsSeen++
			if signalsSeen == 1 {
				logVerbose(cfg, "received %v; the command also received it and should exit (press Ctrl+C again to force-terminate it)", sig)
				continue
			}
			logVerbose(cfg, "received %v again; terminating command", sig)
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		case <-reapplyCh:
			reapply()
		}
	}
}

// waitForPID polls WaitForSingleObject so that signals and the timeout stay
// responsive. Any failure to open the process (no such pid, access denied)
// is reported as exit 1 rather than silently releasing the assertion.
func waitForPID(cfg config, sigCh <-chan os.Signal, timeoutCh <-chan time.Time, status *statusDisplay, reapply func()) int {
	handle, err := openProcessForWait(cfg.waitPID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: %v\n", err)
		return 1
	}
	defer closeHandle(handle)

	logVerbose(cfg, "waiting for pid %d to exit", cfg.waitPID)
	lastTick := time.Now()
	lastReapply := time.Now()
	for {
		select {
		case sig := <-sigCh:
			logVerbose(cfg, "received %v, releasing", sig)
			return 0
		case <-timeoutCh:
			logVerbose(cfg, "timeout expired, releasing")
			return 0
		default:
		}

		result, err := waitForSingleObjectTimeout(handle, 100)
		if err != nil {
			fmt.Fprintf(os.Stderr, "caffeinate: waiting for pid %d failed: %v\n", cfg.waitPID, err)
			return 1
		}
		if result == waitObject0 {
			logVerbose(cfg, "pid %d has exited, releasing", cfg.waitPID)
			return 0
		}
		if status != nil && status.ticking && time.Since(lastTick) >= time.Second {
			status.tick()
			lastTick = time.Now()
		}
		if reapply != nil && time.Since(lastReapply) >= reapplyInterval {
			reapply()
			lastReapply = time.Now()
		}
	}
}

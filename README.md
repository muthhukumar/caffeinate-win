# caffeinate-win

A Windows port of macOS [`caffeinate`](https://ss64.com/mac/caffeinate.html):
keep your PC (or just its display) awake while a command runs, for a fixed
time, or until another process exits — without changing your power plan.

```powershell
caffeinate                      # keep this PC awake until Ctrl+C
caffeinate -t 3600              # ...for one hour
caffeinate -d                   # keep the display on too
caffeinate -i make release      # build, keeping the system awake
caffeinate -w 1234              # keep awake until process 1234 exits
```

It is a single dependency-free native executable (`caffeinate.exe`, ~2 MB)
built from Go. It uses `SetThreadExecutionState` with `ES_CONTINUOUS`, the
same mechanism Office, browsers and media players use to stay awake.

## Install

1. Download `caffeinate.exe` from the [latest release](../../releases), or
   build it yourself (below).
2. Put it somewhere on your `PATH`, for example `%USERPROFILE%\.local\bin`
   (create the folder and add it to your user `PATH` if needed).
3. Run `caffeinate --help` in a new terminal to verify.

To uninstall, delete the executable. Nothing else is installed, no power
settings are changed, and no admin rights are required.

## Usage

```
caffeinate [options] [command [arguments...]]
caffeinate [options] -- command [arguments...]
```

| Option | macOS meaning | On Windows |
| --- | --- | --- |
| `-d` | Prevent display sleep | `ES_DISPLAY_REQUIRED` — display stays on |
| `-i` | Prevent idle system sleep | `ES_SYSTEM_REQUIRED` — system stays awake |
| `-s` | Prevent system sleep (AC power only) | Same bit as `-i`; the Windows API has no AC-only variant |
| `-m` | Prevent disk idle sleep | **Unsupported** — no such Windows flag exists. Warns and is ignored |
| `-u` | Declare user activity; turns display on; lasts 5 s by default | One-shot idle-timer reset, plus system+display held for the bound (5 s default, or `-t`) |
| `-a` | — (Windows only) | Away mode (`ES_AWAYMODE_REQUIRED`): PC appears asleep while background work continues |
| `-t timeout` | Release the assertion after `timeout` seconds; ignored when a command is given | Same. Plain seconds (`3600`) or a duration (`30s`, `5m`, `1h30m`) |
| `-w pid` | Release when `pid` exits; ignored when a command is given | Same |
| `-v` | — | Verbose diagnostics on **stderr** (stdout is never polluted) |
| `-h`, `--help` / `-V`, `--version` | | |

Long forms `--display`, `--idle`, `--system`, `--disk`, `--user-activity`,
`--away`, `--timeout`, `--wait`, `--verbose` are also accepted.

If no assertion option is given, `-i` is assumed. The first non-option
argument starts the command — everything after it is passed to the command
untouched, so `caffeinate -i make -j4` runs `make -j4`. Use `--` for a
command whose name starts with `-`.

### Exit status

| Code | Meaning |
| --- | --- |
| `0` | Success, timeout expired, or Ctrl+C while only waiting |
| `1` | Assertion/wait API failure, or the command could not be started |
| `2` | Usage error (unknown option, bad `-t`/`-w` value) |
| `127` | The wrapped command was not found |
| *other* | When wrapping a command, its own exit code is propagated |

### Terminal output

In an interactive terminal, `caffeinate` shows one status line on stderr —
what it is holding awake for, elapsed/remaining time, and `Ctrl+C to stop` —
updated once a second while it is only waiting, followed by a
`released after …` line. When stderr is piped/redirected (scripts, CI), it
is completely silent unless `-v` is given. Diagnostics never go to stdout,
so wrapping a command never pollutes the command's output.

Examples:

```powershell
# Keep awake for a 1-hour download, screen included
caffeinate -di -t 3600

# Wake the display for 5 seconds (the -u special case), then let go
caffeinate -u

# Keep awake through a long build; fail the script if the build fails
caffeinate -i .\build.ps1
if ($LASTEXITCODE -ne 0) { throw "build failed" }

# Hold awake until an installer/pid you already started finishes
caffeinate -w 1234
```

### Screen off, work continues (SYSTEM holder, Modern Standby)

For the common “step away, screen sleeps, download/build/server keeps
running” case on a Modern Standby laptop, install the SYSTEM holder from
an **elevated** terminal:

```powershell
caffeinate --install-system-holder -i   # add -t <duration> to bound it
caffeinate --status-system-holder
caffeinate --uninstall-system-holder    # elevated; stops + removes it
```

This registers a scheduled task named **`CaffeinateWin`** that runs the
same `caffeinate.exe` (recorded by its full path at install time, so
reinstall after moving/replacing the exe) as **SYSTEM** in session 0.
Requests from session 0 survive the display-off transition and session
lock that invalidate a user-session holder on S0, so the display may turn
off at its normal timeout while background work keeps running. Verify
registration any time with elevated `powercfg /requests` (look for
`caffeinate.exe` under SYSTEM and EXECUTION with the
`caffeinate-win: …` reason string). Uninstalling ends the holder and
deletes the task; nothing else is left behind.

## Limitations (inherent to Windows, by design)

- **Lid close, power button and explicit sleep still sleep the PC.**
  `SetThreadExecutionState` only defeats *idle* timeouts; Microsoft's docs
  are explicit that it "cannot be used to prevent the user from putting the
  computer to sleep", and this tool respects that.
- **The screen saver is not stopped by the API** (per Microsoft docs),
  although holding the display assertion resets the display idle timer.
- **Modern Standby (S0) laptops — the display-off caveat:**
  `ES_SYSTEM_REQUIRED` alone only resets the idle timer, and even modern
  `PowerRequestSystemRequired` + `PowerRequestExecutionRequired` requests
  from a *user-session* process do not survive the display turning off:
  Windows still enters Modern Standby at the display timeout (verified on
  an S0-only laptop with `powercfg /requests` showing the requests
  registered, then an `Idle Timeout` Modern Standby entry five minutes
  after launch). caffeinate holds both APIs, and re-applies them every
  30 s, but on S0 the reliable user-session hold is `-di` (display kept
  on). If the screen may turn off while background work continues, use
  the SYSTEM holder below. On **battery**, Windows additionally
  terminates system/execution requests 5 minutes after the sleep timeout
  on S0, so holds can lapse unplugged regardless. Holding a machine out
  of low-power idle also drains battery; prefer `-t` bounds.
- **Disk sleep (`-m`)** has no equivalent API; spinning down disks are not
  prevented, though keeping the system awake usually keeps them busy too.
- Away mode (`-a`) is a legacy desktop feature; on Modern Standby hardware
  it may have no visible effect.

## Build from source

Requires Go 1.21+ on Windows:

```powershell
winget install --id GoLang.Go --exact

git clone <this-repo> caffeinate-win
cd caffeinate-win
.\build.ps1            # writes dist\caffeinate.exe
# or directly:
go build -trimpath -ldflags "-s -w" -o caffeinate.exe .
```

Run the tests (unit + real Win32 API tests + black-box tests against the
built `.exe`; a few seconds, mostly the deliberate `-u` 5 s case):

```powershell
go vet ./...
go test ./...
```

## How it works

Two complementary mechanisms hold everything together:

- `SetThreadExecutionState(ES_CONTINUOUS | ...)` tells the Windows power
  manager that the calling thread requires the system/display to stay in
  the working state, until the same thread clears it with
  `SetThreadExecutionState(ES_CONTINUOUS)`. The state is per-thread, so the
  Go program pins its main goroutine to a single OS thread
  (`runtime.LockOSThread`) — the set, the wait and the clear all happen
  there.
- `PowerCreateRequest` + `PowerSetRequest` (`PowerRequestSystemRequired`,
  `PowerRequestDisplayRequired`, `PowerRequestExecutionRequired`,
  `PowerRequestAwayModeRequired`) — the modern, handle-based requests.
  The execution request is what actually keeps the process/system out of
  Modern Standby on S0 hardware. If these calls fail, caffeinate warns
  and continues with the legacy assertion only.

Both are re-applied every 30 seconds: Windows can drop execution-state or
power requests across a resume or an AC/DC transition, and re-applying
turns a silently lapsed hold back into a held one. If the process is
killed, Windows releases both automatically, so a forgotten `caffeinate`
can never wedge the power manager beyond its own lifetime.

`-w` waits with `OpenProcess(SYNCHRONIZE)` + `WaitForSingleObject`, polled
so Ctrl+C and `-t` stay responsive. Wrapping a command inherits stdio and
propagates its exit code; a second Ctrl+C force-terminates a command that
ignored the first.

## Not affiliated

Independent port. `caffeinate` is a macOS utility (Apple); this project is
not affiliated with Apple or Microsoft. Windows and PowerShell examples
assume Windows 10 1809+ / Windows 11.

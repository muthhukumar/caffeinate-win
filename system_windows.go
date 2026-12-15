package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// Why this file exists: on Modern Standby (S0) systems, power requests
// made by a normal user-session process do not keep the machine out of
// Modern Standby once the display turns off — the session transitions and
// the requests lapse, which we observed directly (entered Modern Standby
// on idle timeout with caffeinate running, both with the legacy API alone
// and with legacy + PowerCreateRequest requests from a user session).
//
// A holder running as SYSTEM (session 0) makes its requests in a context
// that survives display-off and session lock, so the display may sleep
// while background work keeps running. That holder is delivered as a
// scheduled task named CaffeinateWin containing nothing but a plain
// caffeinate invocation (plus the --system-holder marker): no service,
// no driver, no third-party dependency.
//
// Installing/uninstalling requires elevation (creating a SYSTEM task
// always does); the functions below fail with schtasks' own error text
// when run unelevated instead of pretending otherwise.

const systemHolderTaskName = "CaffeinateWin"

// buildHolderArgs renders the argument tail for the task action from the
// install-time flags: the assertion flags given (defaulting to -i, exactly
// like a bare caffeinate), the --system-holder marker, and -t if a
// timeout was specified at install time.
func buildHolderArgs(cfg config) string {
	var args []string
	anyAssertion := cfg.display || cfg.system || cfg.preventSleep || cfg.away || cfg.userActivity
	if cfg.display {
		args = append(args, "-d")
	}
	if cfg.system {
		args = append(args, "-i")
	}
	if cfg.preventSleep {
		args = append(args, "-s")
	}
	if cfg.away {
		args = append(args, "-a")
	}
	if cfg.userActivity {
		args = append(args, "-u")
	}
	if !anyAssertion {
		args = append(args, "-i")
	}
	args = append(args, "--system-holder")
	if cfg.verbose {
		args = append(args, "-v")
	}
	if cfg.timeoutSet {
		args = append(args, "-t", cfg.timeout.String())
	}
	return strings.Join(args, " ")
}

func runSchtasks(args ...string) (string, error) {
	out, err := exec.Command("schtasks.exe", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// installSystemHolder registers (replacing any previous registration) and
// immediately starts the CaffeinateWin scheduled task running this very
// executable as SYSTEM. Must be run elevated.
func installSystemHolder(cfg config) int {
	exePath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: cannot locate own executable: %v\n", err)
		return 1
	}
	action := fmt.Sprintf(`"%s" %s`, exePath, buildHolderArgs(cfg))

	// /SC ONCE needs a start time; the task itself is started right away
	// with /Run below, and duration is governed by caffeinate's own -t
	// (or the task's default execution limit if no -t was given).
	createOut, err := runSchtasks("/Create", "/TN", systemHolderTaskName,
		"/TR", action, "/SC", "ONCE", "/ST", "23:59", "/RU", "SYSTEM", "/RL", "HIGHEST", "/F")
	if err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: failed to create the %s scheduled task (an elevated terminal is required): %v\n%s\n", systemHolderTaskName, err, createOut)
		return 1
	}

	runOut, err := runSchtasks("/Run", "/TN", systemHolderTaskName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "caffeinate: task %s created but could not be started now: %v\n%s\n", systemHolderTaskName, err, runOut)
		fmt.Fprintf(os.Stderr, "Start it with an elevated prompt: schtasks /Run /TN %s\n", systemHolderTaskName)
		return 1
	}

	fmt.Printf("Installed and started scheduled task %q as SYSTEM: %s\n", systemHolderTaskName, action)
	fmt.Println("The display may turn off as usual; background work keeps running.")
	fmt.Printf("Check it with: caffeinate --status-system-holder\n")
	fmt.Printf("Stop and remove it with an elevated prompt: caffeinate --uninstall-system-holder\n")
	return 0
}

// uninstallSystemHolder ends the running holder (if any) and deletes the
// CaffeinateWin task. Must be run elevated. A missing task is success.
func uninstallSystemHolder() int {
	// Ending first matters: deleting the task definition alone does not
	// stop a holder that is already running.
	endOut, _ := runSchtasks("/End", "/TN", systemHolderTaskName)
	_ = endOut // "task is not running" is not an error here

	deleteOut, err := runSchtasks("/Delete", "/TN", systemHolderTaskName, "/F")
	if err != nil {
		if strings.Contains(deleteOut, "cannot find") || strings.Contains(deleteOut, "does not exist") {
			fmt.Printf("Scheduled task %q is not installed; nothing to remove.\n", systemHolderTaskName)
			return 0
		}
		fmt.Fprintf(os.Stderr, "caffeinate: failed to delete the %s scheduled task (an elevated terminal is required): %v\n%s\n", systemHolderTaskName, err, deleteOut)
		return 1
	}
	fmt.Printf("Stopped and removed scheduled task %q.\n", systemHolderTaskName)
	return 0
}

// statusSystemHolder prints the schtasks verbose query for the holder
// task. A missing task is reported as such (exit 0), not as an error.
func statusSystemHolder() int {
	out, err := runSchtasks("/Query", "/TN", systemHolderTaskName, "/V", "/FO", "LIST")
	if err != nil {
		if strings.Contains(out, "cannot find") || strings.Contains(out, "does not exist") {
			fmt.Printf("Scheduled task %q is not installed.\n", systemHolderTaskName)
			fmt.Println("Install it (elevated) with: caffeinate --install-system-holder")
			return 0
		}
		if strings.Contains(strings.ToLower(out), "access is denied") {
			// SYSTEM tasks cannot be queried unelevated. The task exists
			// (access denied is not "not found"), so say so and fall back
			// to listing the holder process itself, which needs no
			// elevation.
			fmt.Printf("Scheduled task %q is installed, but querying it requires elevation.\n", systemHolderTaskName)
			if listOut, listErr := exec.Command("tasklist", "/FI", "IMAGENAME eq caffeinate.exe", "/FO", "CSV", "/NH").CombinedOutput(); listErr == nil {
				self := strconv.Itoa(os.Getpid())
				for _, line := range strings.Split(strings.TrimSpace(string(listOut)), "\n") {
					// Skip this status process itself; only holders count.
					if strings.Contains(strings.ToLower(line), "caffeinate.exe") && !strings.Contains(line, `"`+self+`"`) {
						fmt.Printf("Running holder process (tasklist CSV: image,pid,session-name,session#,mem): %s\n", strings.TrimSpace(line))
					}
				}
			}
			fmt.Println("Run an elevated prompt for the full task status.")
			return 0
		}
		fmt.Fprintf(os.Stderr, "caffeinate: schtasks query failed: %v\n%s\n", err, out)
		return 1
	}
	fmt.Println(out)
	return 0
}

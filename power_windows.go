package main

import (
	"fmt"
	"syscall"
)

// EXECUTION_STATE values from winbase.h (Windows SDK).
// See https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-setthreadexecutionstate
const (
	esSystemRequired   uint32 = 0x00000001 // ES_SYSTEM_REQUIRED: reset the system idle timer
	esDisplayRequired  uint32 = 0x00000002 // ES_DISPLAY_REQUIRED: reset the display idle timer
	esAwayModeRequired uint32 = 0x00000040 // ES_AWAYMODE_REQUIRED: run in away mode (must be used with ES_CONTINUOUS)
	esContinuous       uint32 = 0x80000000 // ES_CONTINUOUS: keep the state until it is explicitly cleared
)

const (
	processSynchronize             uint32 = 0x00100000 // SYNCHRONIZE
	processQueryLimitedInformation uint32 = 0x1000     // PROCESS_QUERY_LIMITED_INFORMATION
)

const (
	waitObject0 uint32 = 0x00000000 // WAIT_OBJECT_0
	waitTimeout uint32 = 0x00000102 // WAIT_TIMEOUT
	waitFailed  uint32 = 0xFFFFFFFF // WAIT_FAILED
)

var (
	kernel32                    = syscall.NewLazyDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	procOpenProcess             = kernel32.NewProc("OpenProcess")
	procWaitForSingleObject     = kernel32.NewProc("WaitForSingleObject")
	procCloseHandle             = kernel32.NewProc("CloseHandle")
)

// setExecutionState calls SetThreadExecutionState. It returns the previous
// execution state. A return value of 0 (NULL) with a non-nil error means the
// call failed; note that 0 is also the legitimate previous state on the first
// call, which is why the error must be checked as well.
func setExecutionState(state uint32) (uint32, error) {
	r1, _, err := procSetThreadExecutionState.Call(uintptr(state))
	if r1 == 0 && err != nil {
		return 0, err
	}
	return uint32(r1), nil
}

// clearExecutionState releases every execution-state flag previously set with
// ES_CONTINUOUS by calling SetThreadExecutionState(ES_CONTINUOUS) alone,
// which is the documented way to disable away mode and the other states.
func clearExecutionState() error {
	_, err := setExecutionState(esContinuous)
	return err
}

// pulseUserActivity resets the system and display idle timers once, without
// ES_CONTINUOUS. This is the one-shot equivalent of declaring "user present":
// it turns the display back on if it is off, and is released immediately
// (idle timers simply run again from this moment).
func pulseUserActivity() error {
	_, err := setExecutionState(esSystemRequired | esDisplayRequired)
	return err
}

// openProcessForWait opens a process with just enough access to wait for it
// to exit (SYNCHRONIZE) and to be identifiable (QUERY_LIMITED_INFORMATION).
func openProcessForWait(pid int) (uintptr, error) {
	r1, _, err := procOpenProcess.Call(
		uintptr(processSynchronize|processQueryLimitedInformation),
		0, // bInheritHandle = FALSE
		uintptr(uint32(pid)),
	)
	if r1 == 0 {
		if err != nil {
			return 0, fmt.Errorf("OpenProcess(%d): %w", pid, err)
		}
		return 0, fmt.Errorf("OpenProcess(%d) failed", pid)
	}
	return r1, nil
}

// waitForSingleObjectTimeout waits up to milliseconds for the handle to be
// signalled. It returns waitObject0 when the process has exited,
// waitTimeout when the interval elapsed first, and waitFailed on error.
func waitForSingleObjectTimeout(handle uintptr, milliseconds uint32) (uint32, error) {
	r1, _, err := procWaitForSingleObject.Call(handle, uintptr(milliseconds))
	if uint32(r1) == waitFailed && err != nil {
		return waitFailed, err
	}
	return uint32(r1), nil
}

func closeHandle(handle uintptr) {
	_, _, _ = procCloseHandle.Call(handle)
}

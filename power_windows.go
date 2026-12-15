package main

import (
	"fmt"
	"syscall"
	"unsafe"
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
	// PowerCreateRequest/PowerSetRequest/PowerClearRequest are exported by
	// kernel32.dll on Windows 7+ (per the Win32 docs' requirements), NOT
	// by powrprof.dll — resolving them there panics with
	// "procedure could not be found".
	procPowerCreateRequest = kernel32.NewProc("PowerCreateRequest")
	procPowerSetRequest    = kernel32.NewProc("PowerSetRequest")
	procPowerClearRequest  = kernel32.NewProc("PowerClearRequest")
)

// POWER_REQUEST_TYPE values (winbase.h). The numeric order is part of the
// ABI: DisplayRequired=0, SystemRequired=1, AwayModeRequired=2,
// ExecutionRequired=3.
const (
	powerRequestDisplayRequired   uint32 = 0
	powerRequestSystemRequired    uint32 = 1
	powerRequestAwayModeRequired  uint32 = 2
	powerRequestExecutionRequired uint32 = 3
)

const invalidHandleValue = ^uintptr(0)

// reasonContext is REASON_CONTEXT from winbase.h. Version must be
// POWER_REQUEST_CONTEXT_VERSION — which is 0 (DIAGNOSTIC_REASON_VERSION),
// despite the name suggesting otherwise. Flags must be
// POWER_REQUEST_CONTEXT_SIMPLE_STRING (1) for ReasonString to be read as a
// simple null-terminated Unicode string. Either mistake (Version=1 or
// Flags=0) is rejected with ERROR_INVALID_PARAMETER.
type reasonContext struct {
	version      uint32
	flags        uint32
	reasonString *uint16
}

// powerRequestTypesForState maps caffeinate's execution-state bits to
// POWER_REQUEST_TYPE values. PowerRequestExecutionRequired is added
// whenever the system must stay runnable: on Modern Standby (S0) systems
// ES_SYSTEM_REQUIRED alone only resets the system idle timer and does not
// keep the machine out of connected standby once the display goes off,
// whereas an execution request keeps the calling process running. The
// display-only case deliberately gets no execution/system request, mirroring
// the legacy bits exactly.
func powerRequestTypesForState(state uint32) []uint32 {
	var types []uint32
	if state&esDisplayRequired != 0 {
		types = append(types, powerRequestDisplayRequired)
	}
	if state&esSystemRequired != 0 {
		types = append(types, powerRequestSystemRequired)
	}
	if state&esAwayModeRequired != 0 {
		types = append(types, powerRequestAwayModeRequired)
	}
	if state&(esSystemRequired|esAwayModeRequired) != 0 {
		types = append(types, powerRequestExecutionRequired)
	}
	return types
}

// powerRequest wraps a PowerCreateRequest handle. PowerSetRequest
// increments a per-type reference count, so apply() first clears whatever
// it previously set: that makes periodic re-application (see run) safe
// instead of leaking a count every 30 seconds.
type powerRequest struct {
	handle  uintptr
	reason  *uint16 // kept alive for the handle's lifetime: the reason string buffer
	applied []uint32
}

func createPowerRequest(reason string) (*powerRequest, error) {
	reasonPtr, err := syscall.UTF16PtrFromString(reason)
	if err != nil {
		return nil, fmt.Errorf("encoding power-request reason: %w", err)
	}
	ctx := reasonContext{version: 0, flags: 1, reasonString: reasonPtr} // Version=POWER_REQUEST_CONTEXT_VERSION(0), Flags=POWER_REQUEST_CONTEXT_SIMPLE_STRING(1)
	r1, _, callErr := procPowerCreateRequest.Call(uintptr(unsafe.Pointer(&ctx)))
	if r1 == invalidHandleValue || r1 == 0 {
		if callErr != nil {
			return nil, fmt.Errorf("PowerCreateRequest: %w", callErr)
		}
		return nil, fmt.Errorf("PowerCreateRequest failed")
	}
	return &powerRequest{handle: r1, reason: reasonPtr}, nil
}

// apply sets exactly the request types for state, clearing the previously
// applied set first. It is idempotent in effect (not in count), so it can
// be called periodically to recover requests the system dropped across a
// resume or an AC/DC transition.
func (pr *powerRequest) apply(state uint32) error {
	for _, t := range pr.applied {
		if err := pr.clearOne(t); err != nil {
			return err
		}
	}
	pr.applied = nil

	for _, t := range powerRequestTypesForState(state) {
		if err := pr.setOne(t); err != nil {
			return err
		}
		pr.applied = append(pr.applied, t)
	}
	return nil
}

func (pr *powerRequest) setOne(requestType uint32) error {
	r1, _, err := procPowerSetRequest.Call(pr.handle, uintptr(requestType))
	if r1 == 0 {
		if err != nil {
			return fmt.Errorf("PowerSetRequest(%d): %w", requestType, err)
		}
		return fmt.Errorf("PowerSetRequest(%d) failed", requestType)
	}
	return nil
}

func (pr *powerRequest) clearOne(requestType uint32) error {
	r1, _, err := procPowerClearRequest.Call(pr.handle, uintptr(requestType))
	if r1 == 0 {
		if err != nil {
			return fmt.Errorf("PowerClearRequest(%d): %w", requestType, err)
		}
		return fmt.Errorf("PowerClearRequest(%d) failed", requestType)
	}
	return nil
}

// close clears any applied requests and closes the handle.
func (pr *powerRequest) close() error {
	var firstErr error
	for _, t := range pr.applied {
		if err := pr.clearOne(t); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	pr.applied = nil
	if pr.handle != 0 {
		closeHandle(pr.handle)
		pr.handle = 0
	}
	return firstErr
}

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

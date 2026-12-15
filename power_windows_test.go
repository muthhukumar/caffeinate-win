package main

import (
	"os"
	"runtime"
	"testing"
)

// The execution state is per OS thread, so these tests pin themselves to a
// thread exactly like run() does. They are deliberately not parallel: they
// mutate this test process's execution state (and always clear it again).
func TestSetClearAndPulseExecutionState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if _, err := setExecutionState(esContinuous | esSystemRequired | esDisplayRequired); err != nil {
		t.Fatalf("SetThreadExecutionState(system|display|continuous) failed: %v", err)
	}
	if err := clearExecutionState(); err != nil {
		t.Fatalf("clearing execution state failed: %v", err)
	}
	// A bare clear (ES_CONTINUOUS alone) must also succeed from a clean state.
	if err := clearExecutionState(); err != nil {
		t.Fatalf("second clear failed: %v", err)
	}
	// One-shot user-activity pulse (no ES_CONTINUOUS).
	if err := pulseUserActivity(); err != nil {
		t.Fatalf("user-activity pulse failed: %v", err)
	}
	// Away mode is only valid together with ES_CONTINUOUS.
	if _, err := setExecutionState(esContinuous | esAwayModeRequired | esSystemRequired); err != nil {
		t.Fatalf("SetThreadExecutionState(away|system|continuous) failed: %v", err)
	}
	if err := clearExecutionState(); err != nil {
		t.Fatalf("clearing away mode failed: %v", err)
	}
}

func TestOpenProcessForWaitInvalidPID(t *testing.T) {
	// 0x7FFFFFFF is not a process any Windows system will have allocated.
	handle, err := openProcessForWait(2147483647)
	if err == nil {
		closeHandle(handle)
		t.Fatal("openProcessForWait(2147483647) succeeded, want error")
	}
	if handle != 0 {
		t.Errorf("handle = %d, want 0 on failure", handle)
	}
}

func TestOpenProcessForWaitSelfAndTimeout(t *testing.T) {
	handle, err := openProcessForWait(os.Getpid())
	if err != nil {
		t.Fatalf("opening own process for wait failed: %v", err)
	}
	defer closeHandle(handle)

	// We are alive for the whole test, so a zero-timeout wait must time out.
	result, err := waitForSingleObjectTimeout(handle, 0)
	if err != nil {
		t.Fatalf("WaitForSingleObject(self, 0) failed: %v", err)
	}
	if result != waitTimeout {
		t.Errorf("WaitForSingleObject(self, 0) = %#x, want WAIT_TIMEOUT %#x", result, waitTimeout)
	}
}

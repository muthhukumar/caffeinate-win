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

func TestPowerRequestTypesForState(t *testing.T) {
	cases := []struct {
		name  string
		state uint32
		want  []uint32
	}{
		{"system gets system+execution (Modern Standby hold)", esSystemRequired,
			[]uint32{powerRequestSystemRequired, powerRequestExecutionRequired}},
		{"display only mirrors the legacy bit exactly", esDisplayRequired,
			[]uint32{powerRequestDisplayRequired}},
		{"display+system", esDisplayRequired | esSystemRequired,
			[]uint32{powerRequestDisplayRequired, powerRequestSystemRequired, powerRequestExecutionRequired}},
		{"away gets away+execution", esAwayModeRequired,
			[]uint32{powerRequestAwayModeRequired, powerRequestExecutionRequired}},
		{"away+system", esAwayModeRequired | esSystemRequired,
			[]uint32{powerRequestSystemRequired, powerRequestAwayModeRequired, powerRequestExecutionRequired}},
		{"empty state sets nothing", 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := powerRequestTypesForState(tc.state)
			if len(got) != len(tc.want) {
				t.Fatalf("powerRequestTypesForState(%#x) = %v, want %v", tc.state, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("powerRequestTypesForState(%#x) = %v, want %v", tc.state, got, tc.want)
				}
			}
		})
	}
}

func TestPowerRequestCreateApplyReapplyClose(t *testing.T) {
	pr, err := createPowerRequest("caffeinate-win test power request")
	if err != nil {
		t.Fatalf("PowerCreateRequest failed: %v", err)
	}

	state := esDisplayRequired | esSystemRequired
	if err := pr.apply(state); err != nil {
		t.Fatalf("PowerSetRequest failed: %v", err)
	}
	want := powerRequestTypesForState(state)
	if len(pr.applied) != len(want) {
		t.Fatalf("applied = %v, want %v", pr.applied, want)
	}
	for i := range want {
		if pr.applied[i] != want[i] {
			t.Fatalf("applied = %v, want %v", pr.applied, want)
		}
	}

	// Periodic re-application must succeed and must not accumulate
	// counts: apply clears its previous set before setting the new one,
	// so the applied set stays exactly the desired types.
	for i := 0; i < 3; i++ {
		if err := pr.apply(state); err != nil {
			t.Fatalf("re-apply %d failed: %v", i, err)
		}
	}
	if len(pr.applied) != len(want) {
		t.Fatalf("after re-applies applied = %v, want %v", pr.applied, want)
	}

	// Switching the held set (e.g. display dropped) must clear the old
	// types and set only the new ones.
	if err := pr.apply(esSystemRequired); err != nil {
		t.Fatalf("apply(system only) failed: %v", err)
	}
	wantSystemOnly := []uint32{powerRequestSystemRequired, powerRequestExecutionRequired}
	if len(pr.applied) != len(wantSystemOnly) {
		t.Fatalf("applied after switch = %v, want %v", pr.applied, wantSystemOnly)
	}

	if err := pr.close(); err != nil {
		t.Fatalf("closing power request failed: %v", err)
	}
	if pr.handle != 0 || len(pr.applied) != 0 {
		t.Errorf("after close: handle=%d applied=%v, want 0/empty", pr.handle, pr.applied)
	}
	// Closing twice must be harmless (handle already 0).
	if err := pr.close(); err != nil {
		t.Errorf("second close failed: %v", err)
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

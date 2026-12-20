package slicer

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Windows regression: unsigned NTSTATUS and 0xFFFFFFFE handling, build-agnostic.
func TestWindowsExitCodeUnsigned(t *testing.T) {
	for raw, want := range map[uint32]int32{
		0xFFFFFFFE: -2,
		0xFFFFFFEF: -17,
		0xFFFFFF9C: -100,
		0xC0000005: -1073741819,
		0:          0,
	} {
		if got := windowsExitCode(raw); got != want {
			t.Errorf("windowsExitCode(%#x) = %d, want %d", raw, got, want)
		}
	}
	o := (&v72{}).Classify(windowsExitCode(0xC0000005), "")
	want := "Creality Print crashed with EXCEPTION_ACCESS_VIOLATION (exit code -1073741819, 0xC0000005)"
	if o.Code != OutcomeCrashed || o.Name != "EXCEPTION_ACCESS_VIOLATION" || o.Message != want {
		t.Errorf("%+v", o)
	}
	if o := (&v72{}).Classify(windowsExitCode(0xFFFFFFFE), ""); o.Name != "INVALID_PARAMS" {
		t.Errorf("%+v", o)
	}
}

func TestUnixExitCodeNormalization(t *testing.T) {
	for status, want := range map[int]int32{
		0: 0, 1: 1, 127: 127, 128: -128, 255: -1, 254: -2, 239: -17,
		206: -50, 156: -100, 155: -101,
	} {
		if got := unixExitCode(status); got != want {
			t.Errorf("unixExitCode(%d) = %d, want %d", status, got, want)
		}
	}
	for status, name := range map[int]string{254: "INVALID_PARAMS", 239: "PROCESS_NOT_COMPATIBLE", 206: "NO_SUITABLE_OBJECTS", 156: "SLICING_ERROR"} {
		for _, d := range []Dialect{&v72{}, &v73{}} {
			if o := d.Classify(unixExitCode(status), ""); o.Name != name || o.Code != OutcomeFailed {
				t.Errorf("%s status %d: %+v", d.Name(), status, o)
			}
		}
	}
}

// A signal death must never be read as a table code: SIGABRT(6), SIGKILL(9)
// and SIGSEGV(11) are also -6, -9 and -11 in the 7.2 table.
func TestSignalBeatsTableCollision(t *testing.T) {
	for sig, name := range map[int]string{4: "SIGILL", 6: "SIGABRT", 9: "SIGKILL", 11: "SIGSEGV"} {
		for _, d := range []Dialect{&v72{}, &v73{}} {
			o := d.ClassifyExit(ExecResult{Signaled: true, Signal: sig}, "")
			if o.Code != OutcomeCrashed || o.Name != name || o.OK || !strings.Contains(o.Message, name) {
				t.Errorf("%s signal %d: %+v", d.Name(), sig, o)
			}
			// The same number as an exit code is an ordinary table entry or unknown.
			if o := d.ClassifyExit(ExecResult{ExitCode: int32(-sig)}, ""); o.Code == OutcomeCrashed {
				t.Errorf("%s exit code %d must not be a crash: %+v", d.Name(), -sig, o)
			}
		}
	}
	if got := SignalName(int(syscall.SIGSEGV)); got != "SIGSEGV" {
		t.Errorf("SignalName %q", got)
	}
	if got := SignalName(99); got != "signal 99" {
		t.Errorf("SignalName %q", got)
	}
}

func TestOSExecUnixStatuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix exit status semantics")
	}
	for _, tc := range []struct {
		exit string
		want int32
		name string
	}{
		{"-17", -17, "PROCESS_NOT_COMPATIBLE"},
		{"-2", -2, "INVALID_PARAMS"},
		{"-100", -100, "SLICING_ERROR"},
	} {
		r, _ := helperRunner(t, "slice")
		t.Setenv("HELPER_EXIT", tc.exit)
		res, err := r.Run(context.Background(), request(t), WithTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if res.ExitCode != tc.want || res.Outcome.Name != tc.name || res.Crashed {
			t.Errorf("exit %s: %+v", tc.exit, res)
		}
	}
}

func TestOSExecUnixSignalIsCrash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix signals")
	}
	// SIGABRT and SIGSEGV are not usable here: the Go runtime intercepts them
	// in the helper, prints "fatal error: unexpected signal" and exits with
	// status 2, so the helper is never signal-killed. Their collision with the
	// exit code table is covered at the ClassifyExit level by
	// TestSignalBeatsTableCollision. SIGKILL and SIGTERM are not fatal-trapped
	// by the runtime: with no handler installed the process dies from the
	// signal itself.
	for sig, name := range map[int]string{9: "SIGKILL", 15: "SIGTERM"} {
		r, _ := helperRunner(t, "signal")
		t.Setenv("HELPER_SIGNAL", strconv.Itoa(sig))
		res, err := r.Run(context.Background(), request(t), WithTimeout(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if !res.Signaled || res.Signal != sig || !res.Crashed || res.CrashName != name || res.Outcome.Code != OutcomeCrashed || res.Outcome.Name != name || res.Ending != EndExited {
			t.Errorf("signal %d: %+v", sig, res)
		}
	}
}

func TestDumpsNoOpSafe(t *testing.T) {
	missing := t.TempDir() + "/does-not-exist"
	if got := listDumps(missing); len(got) != 0 {
		t.Errorf("%v", got)
	}
	if got := collectDumps(missing, map[string]bool{}, t.TempDir(), time.Now(), time.Now()); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

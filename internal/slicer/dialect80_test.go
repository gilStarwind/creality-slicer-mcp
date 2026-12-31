package slicer

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// 8.0 gets the argv of 7.3 and the same refusals and exit codes; its messages
// name 8.0.
func TestV80IsThe73CommandLine(t *testing.T) {
	d80, err := NewDialect("v80", testLookup)
	if err != nil || d80.Name() != "v80" {
		t.Fatal(d80, err)
	}
	d73, _ := NewDialect("v73", testLookup)
	r := req73(t)
	r.Overrides = map[string]string{"layer_height": "0.16"}
	r.AllowNewer = true
	a80, err80 := d80.BuildSliceArgs(r)
	a73, err73 := d73.BuildSliceArgs(r)
	if err80 != nil || err73 != nil || !reflect.DeepEqual(a80, a73) {
		t.Fatalf("8.0 %v %v\n7.3 %v %v", a80, err80, a73, err73)
	}
	r.DataDir = ""
	if _, err := d80.BuildSliceArgs(r); err == nil {
		t.Error("8.0 without a data folder of its own must be refused")
	}
	if o := d80.Classify(-62, ""); o.Name != "FILAMENTS_DIFFERENT_TEMP" || o.OK {
		t.Errorf("%+v", o)
	}
	if o := d80.ClassifyExit(ExecResult{ExitCode: -2}, "Invalid option --nope"); !strings.Contains(o.Hint, "8.0") || strings.Contains(o.Hint, "7.3") {
		t.Errorf("%+v", o)
	}
}

// The runner prepares the 8.0 folder of the tools' data folder, not the 7.3 one.
func TestRunnerV80DataFolder(t *testing.T) {
	var data string
	ex := &fakeExec{fn: func(_ context.Context, spec ExecSpec) (ExecResult, error) {
		for i, a := range spec.Args {
			if a == "--datadir" {
				data = spec.Args[i+1]
			}
		}
		return ExecResult{ExitCode: -100}, nil
	}}
	r, _ := newRunner73(t, ex, Install{})
	r.Dialect, _ = NewDialect("v80", testLookup)
	req := req73(t)
	req.DataDir = ""
	if err := os.WriteFile(req.Inputs[0], []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if data != r.DataDir {
		t.Errorf("--datadir %q, want %q", data, r.DataDir)
	}
	if st, err := os.Stat(filepath.Join(r.DataDir, "Creality Print", "8.0")); err != nil || !st.IsDir() {
		t.Error("the 8.0 folder was not made", err)
	}
	if _, err := os.Stat(filepath.Join(r.DataDir, "Creality Print", "7.3")); err == nil {
		t.Error("a 7.3 folder was made for 8.0")
	}
}

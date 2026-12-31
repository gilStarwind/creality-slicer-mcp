package mcpserver

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestCreateCalibrationReply(t *testing.T) {
	pf := newProjFixture(t)
	target := pf.create(t, "Target")
	for test, want := range map[string][]string{
		"temperature": {"setting: nozzle_temperature", "preset_value: 215", "0 to 10 | ", "nozzle_temperature_initial_layer", "The nozzle needs a few layers"},
		"flow":        {"setting: filament_flow_ratio", "flow 0.995 | 0.995\n", "object: flow 0.995", "from your results instead: nozzle_temperature 220.", "not in this test project", "Gaps between the lines"},
	} {
		args := map[string]any{"test": test, "filament": tpPLA}
		if test == "flow" {
			args["results"] = map[string]any{"nozzle_temperature": 220}
			args["start"], args["end"], args["step"] = 0.98, 1.01, 0.005
		}
		got := pf.ok(t, "create_calibration", args)
		for _, w := range append(want, "Nothing is sliced or printed yet", "Next: slice_project", "How to read it") {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %q:\n%s", test, w, got)
			}
		}
		// The suggested call works as it stands, with a real project in it.
		m := regexp.MustCompile(`update_settings with (\{.*\}), with`).FindStringSubmatch(got)
		if m == nil {
			t.Fatalf("%s names no update_settings call:\n%s", test, got)
		}
		var call map[string]any
		if err := json.Unmarshal([]byte(m[1]), &call); err != nil {
			t.Fatal(err)
		}
		call["project"] = target
		pf.ok(t, "update_settings", call)
	}
}

func TestCreateCalibrationErrors(t *testing.T) {
	pf := newProjFixture(t)
	for name, args := range map[string]map[string]any{
		"unknown test":   {"test": "retraction", "filament": tpPLA},
		"unknown preset": {"test": "flow", "filament": "No such preset"},
		"no filament":    {"test": "flow"},
		"other result":   {"test": "flow", "filament": tpPLA, "results": map[string]any{"wall_loops": 3}},
		"too hot":        {"test": "temperature", "filament": tpPLA, "start": 400},
	} {
		if res := call(t, pf.cs, "create_calibration", args); !res.IsError {
			t.Errorf("%s was accepted", name)
		}
	}
	if got := pf.ok(t, "list_projects", map[string]any{}); strings.Contains(got, "flow") || strings.Contains(got, "temperature") {
		t.Errorf("a refused test left a project:\n%s", got)
	}
}

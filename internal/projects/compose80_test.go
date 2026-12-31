package projects

import (
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/catalog"
	"github.com/sairaph/creality-slicer-mcp/internal/profiles"
)

// Creality Print 8.0 reads any entry in filament_nozzle_types, a blank one too,
// as a project with typed nozzle settings and refuses it without a nozzle
// mapping (exit code -6). The table must be empty unless a preset fills it, and
// an empty one is not a change against the presets.
func TestCompose80LeavesTheNozzleTypeTableEmpty(t *testing.T) {
	cat, err := catalog.Load("8.0.0")
	if err != nil {
		t.Fatal(err)
	}
	filament := func(values map[string]any) profiles.Preset {
		return profiles.Preset{Name: "F", Values: values}
	}
	build := func(second map[string]any) (table []string, diffs string) {
		t.Helper()
		in := composeInput{Cat: cat, Printer: profiles.Preset{Name: "P", Values: map[string]any{"nozzle_volume": "100"}}, Process: profiles.Preset{Name: "Q"},
			Filaments: []profiles.Preset{filament(nil), filament(second)}, Colours: []string{"#FFFFFF", "#000000"}, Version: "8.0.0.7721"}
		c, err := compose(in)
		if err != nil {
			t.Fatal(err)
		}
		v, ok := c.Cfg.Get("filament_nozzle_types")
		if !ok || !v.IsList {
			t.Fatalf("filament_nozzle_types = %+v, %v; want a list", v, ok)
		}
		if n := len(c.Cfg.List("filament_extruder_compatibility")); n != 2 {
			t.Errorf("filament_extruder_compatibility has %d values, want one per slot", n)
		}
		return v.List, strings.Join(c.Cfg.List("different_settings_to_system"), "|")
	}
	table, diffs := build(nil)
	if len(table) != 0 {
		t.Errorf("table %q, want it empty", table)
	}
	// Nothing was changed, so nothing differs from the presets. That covers
	// dont_slow_down_outer_wall too, a filament setting since 8.0.
	if strings.Trim(diffs, "|") != "" {
		t.Errorf("a new project differs from its presets: %q", diffs)
	}
	if table, _ = build(map[string]any{"filament_nozzle_types": []string{"Direct Drive Standard"}}); len(table) != 2 || table[1] != "Direct Drive Standard" {
		t.Errorf("a preset's table was lost: %q", table)
	}
}

// A 7.3 project holds dont_slow_down_outer_wall as one project value. In 8.0 it
// is per filament, and the single value stands for every slot.
func TestSlotDiffs80AcceptsTheOldSingleValue(t *testing.T) {
	cat, err := catalog.Load("8.0.0")
	if err != nil {
		t.Fatal(err)
	}
	in := composeInput{Cat: cat, Printer: profiles.Preset{Name: "P", Values: map[string]any{"nozzle_volume": "100"}}, Process: profiles.Preset{Name: "Q"},
		Filaments: []profiles.Preset{{Name: "F"}, {Name: "G"}}, Colours: []string{"#FFFFFF", "#000000"}, Version: "8.0.0.7721"}
	c, err := compose(in)
	if err != nil {
		t.Fatal(err)
	}
	c.Cfg.SetList("dont_slow_down_outer_wall", "0")
	for i, d := range slotDiffs(c.Cfg, in) {
		if len(d) != 0 {
			t.Errorf("slot %d differs: %v", i, d)
		}
	}
	c.Cfg.SetList("dont_slow_down_outer_wall", "1")
	if d := slotDiffs(c.Cfg, in); len(d[1]) != 1 || len(d[2]) != 1 {
		t.Errorf("a changed single value must count for both filaments: %v", d)
	}
}

// The same single value survives a preset change, for every filament that stays.
func TestSetPresets80KeepsTheOldSingleValue(t *testing.T) {
	e := newEnv(t)
	cat, err := catalog.Load("8.0.0")
	if err != nil {
		t.Fatal(err)
	}
	e.st.cfg.Catalog = cat
	info := e.newProject(t, "old")
	const key = "dont_slow_down_outer_wall"
	if err := e.st.write(info.ID, func(h *handle) error {
		cfg, err := h.cfg()
		if err != nil {
			return err
		}
		cfg.SetList(key, "1") // as 7.3 saved it, not listed as a change
		h.p.SetSettings(cfg)
		h.touchAll()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetPresets(info.ID, PresetsRequest{Filaments: []FilamentSpec{{}, {Colour: "#FFFF00"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.write(info.ID, func(h *handle) error {
		cfg, err := h.cfg()
		if err == nil && strings.Join(cfg.List(key), ",") != "1,1" {
			t.Errorf("%s = %q, want 1 for both filaments", key, cfg.List(key))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

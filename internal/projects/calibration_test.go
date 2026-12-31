package projects

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// keys are preset values to set in the fixture, by preset kind.
type keys map[string]map[string]any

// klipper gives the fixture printer the firmware and a purge like the K2 Plus's.
var klipper = keys{"machine": {"gcode_flavor": "klipper", "machine_start_gcode": "G1 X10 F{filament_max_volumetric_speed[initial_no_support_extruder]/2.4*60}"}}

// calStore is a store whose PLA has the values the tests start from.
func calStore(t *testing.T, sets ...keys) *Store {
	t.Helper()
	root := writeBundle(t, "")
	pla := keys{"filament": {"nozzle_temperature_range_low": []string{"190"}, "nozzle_temperature_range_high": []string{"240"},
		"filament_flow_ratio": []string{"0.95"}, "filament_max_volumetric_speed": []string{"12"}, "pressure_advance": []string{"0.04"}}}
	for _, set := range append([]keys{pla}, sets...) {
		for kind, values := range set {
			name := map[string]string{"machine": testPrinter, "process": testProcess, "filament": testPLA}[kind]
			path := filepath.Join(root, "Creality", kind, name+".json")
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			preset := map[string]any{}
			if err := json.Unmarshal(b, &preset); err != nil {
				t.Fatal(err)
			}
			maps.Copy(preset, values)
			if b, err = json.Marshal(preset); err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, string(b))
		}
	}
	return newEnvFrom(t, root).st
}

func fp(v float64) *float64 { return &v }

// calibrate makes a test for the fixture's PLA and hands out the open project.
func calibrate(t *testing.T, s *Store, req CalibrationRequest, look func(c *Calibration, h *handle)) {
	t.Helper()
	if req.Filament.Preset == "" {
		req.Filament.Preset = testPLA
	}
	c, err := s.CreateCalibration(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.read(c.Info.ID, func(h *handle) error { look(c, h); return nil }); err != nil {
		t.Fatal(err)
	}
}

func number(t *testing.T, h *handle, key string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(h.p.Settings.String(key), 64)
	if err != nil {
		t.Errorf("%s: %v", key, err)
	}
	return v
}

func setting(t *testing.T, h *handle, key, want string) {
	t.Helper()
	if got := h.p.Settings.String(key); got != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

// bandCommands checks that the G-code of every band but the first sits on the
// first layer of the band, and returns the items.
func bandCommands(t *testing.T, c *Calibration, h *handle, prefix string, repeats int) {
	t.Helper()
	items := h.p.CustomGCodes(1).Items
	lh := number(t, h, "layer_height")
	if len(items) != len(c.Bands)-1+repeats {
		t.Fatalf("%d actions for %d bands", len(items), len(c.Bands))
	}
	for i, it := range items[repeats:] {
		b := c.Bands[i+1]
		if it.Type != threemf.GCodeCustom || it.Extra != prefix+formatNumber(b.Value) || math.Abs(it.TopZ-(b.From+lh)) > 1e-6 {
			t.Errorf("action %d is %+v, want %s%s at %g", i, it, prefix, formatNumber(b.Value), b.From+lh)
		}
	}
}

func TestCalibrationTemperature(t *testing.T) {
	s := calStore(t)
	calibrate(t, s, CalibrationRequest{Test: CalTemperature}, func(c *Calibration, h *handle) {
		if len(c.Bands) != 9 || c.Bands[0].Value != 235 || c.Bands[8].Value != 195 || c.Bands[1].From != 10 || c.Bands[8].To != 90 {
			t.Errorf("bands %+v", c.Bands)
		}
		if c.Setting != "nozzle_temperature" || c.Current != 215 {
			t.Errorf("setting %s, current %g", c.Setting, c.Current)
		}
		setting(t, h, "nozzle_temperature", "235")
		setting(t, h, "nozzle_temperature_initial_layer", "235")
		setting(t, h, "layer_height", "0.2")
		bandCommands(t, c, h, "M104 S", 0)
		if len(h.p.Objects) != 1 || c.Info.Revision != 2 {
			t.Errorf("%d objects, revision %d", len(h.p.Objects), c.Info.Revision)
		}
	})
	// Start and end in either order; hottest first.
	calibrate(t, s, CalibrationRequest{Test: CalTemperature, Start: fp(200), End: fp(220), Step: fp(10)}, func(c *Calibration, h *handle) {
		if len(c.Bands) != 3 || c.Bands[0].Value != 220 || c.Bands[2].Value != 200 {
			t.Errorf("bands %+v", c.Bands)
		}
	})
}

func TestCalibrationPressureAdvance(t *testing.T) {
	s := calStore(t)
	_, err := s.CreateCalibration(CalibrationRequest{Test: CalPressureAdvance, Filament: FilamentSpec{Preset: testPLA}})
	if err == nil {
		t.Fatal("the fixture printer has no Klipper firmware, but the test was made")
	}
	if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message, "Klipper") {
		t.Errorf("message %q", ae.Message)
	}
	s = calStore(t, klipper)
	calibrate(t, s, CalibrationRequest{Test: CalPressureAdvance}, func(c *Calibration, h *handle) {
		if len(c.Bands) != 17 || c.Bands[0].Value != 0 || c.Bands[16].Value != 0.08 || c.Bands[1].Value != 0.005 {
			t.Errorf("bands %+v", c.Bands)
		}
		setting(t, h, "enable_pressure_advance", "1")
		setting(t, h, "pressure_advance", "0")
		setting(t, h, "wall_loops", "2")
		bandCommands(t, c, h, "SET_PRESSURE_ADVANCE ADVANCE=", 1)
		if first := h.p.CustomGCodes(1).Items[0]; first.TopZ != 0.4 || first.Extra != "SET_PRESSURE_ADVANCE ADVANCE=0" {
			t.Errorf("the second layer has %+v", first)
		}
	})
}

func TestCalibrationFlow(t *testing.T) {
	s := calStore(t)
	calibrate(t, s, CalibrationRequest{Test: CalFlow, Start: fp(0.9), End: fp(1), Step: fp(0.025)}, func(c *Calibration, h *handle) {
		if len(c.Bands) != 5 || len(h.p.Objects) != 5 {
			t.Fatalf("%d bands, %d objects", len(c.Bands), len(h.p.Objects))
		}
		ff, _ := strconv.ParseFloat(h.p.Settings.String("filament_flow_ratio"), 64)
		if ff != c.Current {
			t.Errorf("filament_flow_ratio %g changed from %g", ff, c.Current)
		}
		for i, b := range c.Bands {
			o := h.p.Objects[i]
			ratio, _ := strconv.ParseFloat(o.Config.Value("print_flow_ratio"), 64)
			if o.Name != b.Object || math.Abs(ratio*ff-b.Value) > 1e-5 {
				t.Errorf("%s prints %g, want %g", o.Name, ratio*ff, b.Value)
			}
		}
		setting(t, h, "print_flow_ratio", "1")
		boxes := h.occupied(1, -1, -1)
		for i, a := range boxes {
			for _, b := range boxes[i+1:] {
				if a.overlaps(b) {
					t.Errorf("tiles overlap: %v %v", a, b)
				}
			}
		}
	})
}

func TestCalibrationMaxFlow(t *testing.T) {
	s := calStore(t, klipper)
	calibrate(t, s, CalibrationRequest{Test: CalMaxFlow, Start: fp(5), End: fp(15), Step: fp(5)}, func(c *Calibration, h *handle) {
		if len(c.Bands) != 3 {
			t.Fatalf("bands %+v", c.Bands)
		}
		ranges := h.p.Objects[0].LayerRanges
		if len(ranges) != 3 {
			t.Fatalf("%d ranges", len(ranges))
		}
		ff, _ := strconv.ParseFloat(h.p.Settings.String("filament_flow_ratio"), 64)
		lh, _ := strconv.ParseFloat(h.p.Settings.String("layer_height"), 64)
		w, _ := strconv.ParseFloat(h.p.Settings.String("outer_wall_line_width"), 64)
		for i, r := range ranges {
			b := c.Bands[i]
			v, _ := strconv.ParseFloat(r.Options.Value("outer_wall_speed"), 64)
			if r.MinZ != b.From || r.MaxZ != b.To || math.Abs(v*ff*wallArea(w, lh)-b.Value) > 0.01 {
				t.Errorf("range %d %+v does not extrude %g", i, r, b.Value)
			}
			if r.Options.Value("layer_height") == "" {
				t.Errorf("range %d has no layer_height: the slicer crashes on it", i)
			}
		}
		// The limit is out of the way, but the purge keeps the preset's speed.
		if got, _ := strconv.ParseFloat(h.p.Settings.String("filament_max_volumetric_speed"), 64); got < 16 {
			t.Errorf("the flow limit is %g", got)
		}
		start := h.p.Settings.String("machine_start_gcode")
		if strings.Contains(start, "filament_max_volumetric_speed") || !strings.Contains(start, "F{12.0/2.4*60}") {
			t.Errorf("start G-code %q", start)
		}
	})
}

func TestCalibrationRefusals(t *testing.T) {
	s := calStore(t, klipper)
	pla := FilamentSpec{Preset: testPLA}
	for name, tc := range map[string]struct {
		req  CalibrationRequest
		want string
	}{
		"unknown test":     {CalibrationRequest{Test: "vfa", Filament: pla}, "not a calibration test"},
		"above the range":  {CalibrationRequest{Test: CalTemperature, Filament: pla, Start: fp(260)}, "outside what the filament preset"},
		"below the preset": {CalibrationRequest{Test: CalTemperature, Filament: pla, End: fp(150)}, "outside what the filament preset"},
		"half degrees":     {CalibrationRequest{Test: CalTemperature, Filament: pla, Start: fp(220), End: fp(210), Step: fp(2.5)}, "whole"},
		"zero step":        {CalibrationRequest{Test: CalFlow, Filament: pla, Step: fp(0)}, "step"},
		"negative":         {CalibrationRequest{Test: CalFlow, Filament: pla, Start: fp(-1)}, "not a value"},
		"not a number":     {CalibrationRequest{Test: CalFlow, Filament: pla, Start: fp(math.NaN())}, "not a value"},
		"too many":         {CalibrationRequest{Test: CalFlow, Filament: pla, Step: fp(0.001)}, "value(s)"},
		"one value":        {CalibrationRequest{Test: CalFlow, Filament: pla, Start: fp(0.95), End: fp(0.95)}, "nothing to compare"},
		"far flow":         {CalibrationRequest{Test: CalFlow, Filament: pla, Start: fp(0.2), End: fp(0.9), Step: fp(0.1)}, "outside 0.5"},
		"too fast":         {CalibrationRequest{Test: CalMaxFlow, Filament: pla, Start: fp(10), End: fp(200), Step: fp(10)}, "wall speed"},
		"high advance":     {CalibrationRequest{Test: CalPressureAdvance, Filament: pla, Start: fp(0), End: fp(20), Step: fp(1)}, "above 2"},
		"no preset":        {CalibrationRequest{Test: CalFlow, Filament: FilamentSpec{Preset: "none"}}, "not found"},
	} {
		_, err := s.CreateCalibration(tc.req)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message, tc.want) {
			t.Errorf("%s: message %q lacks %q", name, ae.Message, tc.want)
		}
	}
	// Nothing half made stays behind.
	entries, err := os.ReadDir(s.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			t.Errorf("a refused test left %s", e.Name())
		}
	}
}

func TestCalibrationTemperatureRange(t *testing.T) {
	s := calStore(t)
	p, err := s.CreateProject(CreateRequest{Name: "r", Filaments: []FilamentSpec{{Preset: testPLA, Colour: "#FFFFFF"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		temp, low, high, lo, hi float64
		model                   string
		notes                   int
	}{
		{220, 190, 240, 190, 240, "Creality K2 Plus", 0},
		{270, 190, 270, 230, 270, "Creality K2 Plus", 0}, // a low bound made for PLA
		{250, 190, 240, 230, 270, "Creality K2 Plus", 1}, // no range of its own
		{300, 300, 320, 300, 300, "Creality K2", 0},      // the printer's limit
		{340, 300, 400, 300, 350, "Creality K2 Plus", 0},
		{220, 190, 240, 190, 240, "Other", 1},
	} {
		if err := s.write(p.ID, func(h *handle) error {
			cfg := h.p.Settings
			cfg.Set("nozzle_temperature_range_low", lval(formatNumber(tc.low)))
			cfg.Set("nozzle_temperature_range_high", lval(formatNumber(tc.high)))
			cfg.Set("printer_model", sval(tc.model))
			c := &calibrator{h: h, res: &Calibration{}}
			lo, hi, err := c.temperatureRange(tc.temp)
			if err != nil || lo != tc.lo || hi != tc.hi || len(c.res.Notes) != tc.notes {
				t.Errorf("%+v: got %g to %g, notes %q, %v", tc, lo, hi, c.res.Notes, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// points moves corners so that the lowest x is 0.
func points(raw [][2]float64) [][2]float64 {
	x := math.Inf(1)
	for _, p := range raw {
		x = math.Min(x, p[0])
	}
	out := make([][2]float64, len(raw))
	for i, p := range raw {
		out[i] = [2]float64{p[0] - x, p[1]}
	}
	return out
}

// within tells whether every corner of a is one of b.
func within(a, b [][2]float64) bool {
	for _, p := range a {
		if !slices.ContainsFunc(b, func(q [2]float64) bool { return math.Abs(p[0]-q[0]) < 0.03 && math.Abs(p[1]-q[1]) < 0.03 }) {
			return false
		}
	}
	return len(a) > 0
}

// sameLabel compares the raised corners found with those of a number whose
// lower edge is at y0.
func sameLabel(t *testing.T, where string, found [][2]float64, l mesh.Label, y0 float64) {
	t.Helper()
	var want [][2]float64
	for _, s := range l.Strokes {
		want = append(want, [2]float64{s[0], y0 + s[1]}, [2]float64{s[2], y0 + s[1]}, [2]float64{s[0], y0 + s[3]}, [2]float64{s[2], y0 + s[3]})
	}
	got, exp := points(found), points(want)
	if !within(got, exp) || !within(exp, got) {
		t.Errorf("%s does not carry its number:\n got %v\nwant %v", where, got, exp)
	}
}

// checkLabels reads the raised numbers off the meshes: each band or tile has its
// own number, at its own place, and no stroke beside the wall.
func checkLabels(t *testing.T, c *Calibration, h *handle) {
	t.Helper()
	nozzle, line := number(t, h, "nozzle_diameter"), number(t, h, "outer_wall_line_width")
	load := func(o *threemf.Object) (*mesh.Mesh, mesh.BBox) {
		m, err := h.p.LoadMesh(o.Parts[0])
		if err != nil {
			t.Fatal(err)
		}
		b, _ := m.BBox()
		return m, b
	}
	if c.Test == CalFlow {
		for i, b := range c.Bands {
			m, bb := load(h.p.Objects[i])
			var top [][2]float64
			for _, v := range m.Vertices {
				if v[2] == bb.Max[2] && v[1] < bb.Min[1]+11.9 {
					top = append(top, [2]float64{float64(v[0]), float64(v[1] - bb.Min[1])})
				}
			}
			l := mesh.NewLabel(formatNumber(b.Value), 7, 2.4*nozzle)
			if fit := 28 / l.Width; fit < 1 {
				l = mesh.NewLabel(formatNumber(b.Value), 7*fit, 2.4*nozzle*fit)
			}
			sameLabel(t, b.Object, top, l, 6-l.Height/2)
			if w := bb.Max[0] - bb.Min[0]; math.Abs(float64(w)-30) > 0.01 {
				t.Errorf("%s is %g mm wide", b.Object, w)
			}
		}
		return
	}
	m, bb := load(h.p.Objects[0])
	var wall [2]float64
	for _, v := range m.Vertices { // the wall itself, behind the labels
		if v[1] > bb.Min[1]+5 {
			wall[0], wall[1] = math.Min(wall[0], float64(v[0])), math.Max(wall[1], float64(v[0]))
		}
	}
	for _, b := range c.Bands {
		var front [][2]float64
		for _, v := range m.Vertices {
			if z := float64(v[2] - bb.Min[2]); v[1] == bb.Min[1] && z > b.From && z < b.To {
				front = append(front, [2]float64{float64(v[0]), z - b.From})
				if float64(v[0]) < wall[0]+0.9 || float64(v[0]) > wall[1]-0.9 {
					t.Errorf("the number %g leaves the wall: x %g, wall %v", b.Value, v[0], wall)
				}
			}
		}
		height := b.To - b.From
		l, z := mesh.NewLabel(formatNumber(b.Value), height-1.2, 2.4*line), 0.6
		if c.Test == CalTemperature {
			l, z = mesh.NewLabel(formatNumber(b.Value), 0.55*height, 2.4*nozzle), 0.225*height
		}
		sameLabel(t, fmt.Sprintf("the band of %g", b.Value), front, l, z)
	}
}

// slowProcess is a process and filament that would spoil every test.
var slowProcess = keys{
	"process": {"enable_support": "1", "raft_layers": "3", "slow_down_layers": "10", "spiral_mode": "1", "fuzzy_skin": "external", "print_flow_ratio": "0.9",
		"small_area_infill_flow_compensation": "1", "seam_position": "aligned", "sparse_infill_density": "15%", "top_shell_layers": "4",
		"initial_layer_speed": "60", "initial_layer_infill_speed": "105", "outer_wall_acceleration": "500", "default_acceleration": "500", "outer_wall_speed": "290"},
	"machine":  {"machine_max_acceleration_x": []string{"30000"}, "machine_max_acceleration_y": []string{"30000"}, "machine_max_acceleration_extruding": []string{"30000"}},
	"filament": {"slow_down_for_layer_cooling": []string{"1"}},
}

func TestCalibrationOnEveryNozzle(t *testing.T) {
	for _, n := range []struct{ nozzle, most, lh, thick float64 }{{0.2, 0.14, 0.1, 0.14}, {0.4, 0.32, 0.2, 0.32}, {0.6, 0.42, 0.3, 0.42}, {0.8, 0.56, 0.4, 0.56}, {0.8, 0.3, 0.3, 0.3}} {
		s := calStore(t, klipper, slowProcess, keys{"machine": {"nozzle_diameter": []string{formatNumber(n.nozzle)}, "max_layer_height": []string{formatNumber(n.most)}}})
		for _, test := range CalibrationTests {
			t.Run(fmt.Sprintf("%g %g %s", n.nozzle, n.most, test), func(t *testing.T) {
				req := CalibrationRequest{Test: test}
				if test == CalMaxFlow && n.nozzle == 0.8 {
					req.Start, req.End, req.Step = fp(9.75), fp(11.25), fp(0.25) // wide numbers
				} else if test == CalMaxFlow && n.nozzle == 0.2 {
					req.Start, req.End = fp(1), fp(2)
				}
				calibrate(t, s, req, func(c *Calibration, h *handle) {
					want := n.lh
					if test == CalMaxFlow {
						want = n.thick
					}
					setting(t, h, "layer_height", formatNumber(want))
					setting(t, h, "initial_layer_print_height", formatNumber(want))
					for k, v := range map[string]string{"enable_support": "0", "raft_layers": "0", "slow_down_layers": "0", "spiral_mode": "0", "fuzzy_skin": "none", "print_flow_ratio": "1", "small_area_infill_flow_compensation": "0"} {
						setting(t, h, k, v)
					}
					if test == CalPressureAdvance || test == CalMaxFlow {
						for k, v := range map[string]string{"seam_position": "back", "sparse_infill_density": "0%", "top_shell_layers": "0", "slow_down_for_layer_cooling": "0"} {
							setting(t, h, k, v)
						}
					}
					switch test {
					case CalTemperature:
						bandCommands(t, c, h, "M104 S", 0)
					case CalPressureAdvance:
						bandCommands(t, c, h, "SET_PRESSURE_ADVANCE ADVANCE=", 1)
					}
					checkLabels(t, c, h)
				})
			})
		}
	}
}

func TestCalibrationMaxFlowStartsSlowly(t *testing.T) {
	for _, limit := range []float64{2, 12} {
		s := calStore(t, klipper, slowProcess, keys{"filament": {"filament_max_volumetric_speed": []string{formatNumber(limit)}}})
		calibrate(t, s, CalibrationRequest{Test: CalMaxFlow}, func(c *Calibration, h *handle) {
			first := c.Bands[0].Value
			lh, ff := number(t, h, "layer_height"), number(t, h, "filament_flow_ratio")
			per := ff * wallArea(number(t, h, "initial_layer_line_width"), lh)
			setting(t, h, "initial_layer_line_width", "0.5")
			for _, k := range []string{"initial_layer_speed", "initial_layer_infill_speed"} {
				if v := number(t, h, k); v <= 0 || v*per > math.Min(first, limit)+1e-6 {
					t.Errorf("limit %g: %s %g extrudes %g mm3/s, the first band %g", limit, k, v, v*per, first)
				}
			}
			// The prime line follows the wall speed of the project.
			if v := number(t, h, "outer_wall_speed") * ff * wallArea(number(t, h, "outer_wall_line_width"), lh); math.Abs(v-first) > 0.01 {
				t.Errorf("limit %g: the project's walls extrude %g, want the first band's %g", limit, v, first)
			}
			setting(t, h, "outer_wall_acceleration", "2000")
			setting(t, h, "default_acceleration", "2000")
		})
	}
	s := calStore(t, klipper, slowProcess, keys{"machine": {"machine_max_acceleration_x": []string{"1500"}}})
	calibrate(t, s, CalibrationRequest{Test: CalMaxFlow}, func(c *Calibration, h *handle) {
		setting(t, h, "outer_wall_acceleration", "1500") // the printer's limit
	})
}

func TestCalibrationResults(t *testing.T) {
	s := calStore(t, klipper)
	all := map[string]float64{"nozzle_temperature": 225, "filament_flow_ratio": 0.9, "pressure_advance": 0.05, "filament_max_volumetric_speed": 10}
	calibrate(t, s, CalibrationRequest{Test: CalMaxFlow, Results: all}, func(c *Calibration, h *handle) {
		setting(t, h, "nozzle_temperature", "225")
		setting(t, h, "nozzle_temperature_initial_layer", "225")
		setting(t, h, "filament_flow_ratio", "0.9")
		setting(t, h, "enable_pressure_advance", "1")
		setting(t, h, "pressure_advance", "0.05")
		if c.Preset != 12 || c.Current != 10 || c.Bands[0].Value != 5 {
			t.Errorf("preset %g, start %g, bands %+v", c.Preset, c.Current, c.Bands)
		}
		v, _ := strconv.ParseFloat(h.p.Objects[0].LayerRanges[0].Options.Value("outer_wall_speed"), 64)
		if got := v * 0.9 * wallArea(number(t, h, "outer_wall_line_width"), number(t, h, "layer_height")); math.Abs(got-5) > 0.01 {
			t.Errorf("the first band extrudes %g with the new flow ratio, want 5", got)
		}
		if start := h.p.Settings.String("machine_start_gcode"); !strings.Contains(start, "F{10.0/") {
			t.Errorf("start G-code %q", start)
		}
	})
	calibrate(t, s, CalibrationRequest{Test: CalFlow, Results: all}, func(c *Calibration, h *handle) {
		if c.Bands[4].Value != 0.9 || h.p.Objects[4].Config.Value("print_flow_ratio") != "1" {
			t.Errorf("bands %+v, ratio %s", c.Bands, h.p.Objects[4].Config.Value("print_flow_ratio"))
		}
	})
	calibrate(t, s, CalibrationRequest{Test: CalTemperature, Results: all}, func(c *Calibration, h *handle) {
		if c.Preset != 215 || c.Bands[0].Value != 240 {
			t.Errorf("preset %g, bands %+v", c.Preset, c.Bands)
		}
	})
	for name, r := range map[string]map[string]float64{
		"another key": {"wall_loops": 3}, "too hot": {"nozzle_temperature": 260}, "half a degree": {"nozzle_temperature": 220.5},
		"no flow": {"filament_flow_ratio": 0}, "not a number": {"filament_max_volumetric_speed": math.NaN()}, "endless": {"pressure_advance": math.Inf(1)},
	} {
		if _, err := s.CreateCalibration(CalibrationRequest{Test: CalFlow, Filament: FilamentSpec{Preset: testPLA}, Results: r}); err == nil {
			t.Errorf("%s was accepted", name)
		} else {
			wantCode(t, err, CodeInvalidInput)
		}
	}
}

func TestCalibrationOneEndGiven(t *testing.T) {
	s := calStore(t, klipper)
	for _, tc := range []struct {
		req         CalibrationRequest
		first, last float64
		notes       int
	}{
		{CalibrationRequest{Test: CalTemperature, Start: fp(240)}, 240, 200, 0},
		{CalibrationRequest{Test: CalTemperature, End: fp(190)}, 230, 190, 0},
		{CalibrationRequest{Test: CalTemperature, End: fp(210)}, 240, 210, 0},
		{CalibrationRequest{Test: CalFlow, Start: fp(0.93)}, 0.93, 1.03, 0},
		{CalibrationRequest{Test: CalTemperature, Start: fp(223), End: fp(200)}, 223, 203, 1},
		{CalibrationRequest{Test: CalTemperature, Start: fp(240), Step: fp(7)}, 240, 205, 1},
		{CalibrationRequest{Test: CalTemperature, End: fp(203)}, 238, 203, 1},
		{CalibrationRequest{Test: CalFlow, Start: fp(0.9), End: fp(1), Step: fp(0.03)}, 0.9, 0.99, 1},
	} {
		calibrate(t, s, tc.req, func(c *Calibration, h *handle) {
			if f, l := c.Bands[0].Value, c.Bands[len(c.Bands)-1].Value; f != tc.first || l != tc.last || len(c.Notes) != tc.notes {
				// the fixture's printer is a K2, whose limit is known: no other note
				t.Errorf("%s: %g to %g, notes %q; want %g to %g", tc.req.Test, f, l, c.Notes, tc.first, tc.last)
			}
		})
	}
	calibrate(t, s, CalibrationRequest{Test: CalPressureAdvance}, func(c *Calibration, h *handle) {
		if len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "switched off") {
			t.Errorf("notes %q", c.Notes)
		}
	})
}

func TestCalibrationExtremeStartingPoints(t *testing.T) {
	s := calStore(t, klipper)
	// The default values end where the walls get too fast.
	for _, limit := range []float64{40, 60, 150} {
		calibrate(t, s, CalibrationRequest{Test: CalMaxFlow, Results: map[string]float64{"filament_max_volumetric_speed": limit}}, func(c *Calibration, h *handle) {
			ranges := h.p.Objects[0].LayerRanges
			v, _ := strconv.ParseFloat(ranges[len(ranges)-1].Options.Value("outer_wall_speed"), 64)
			if v > 300 || v < 270 || len(c.Bands) < 5 {
				t.Errorf("limit %g: up to %g mm/s, bands %+v", limit, v, c.Bands)
			}
		})
	}
	_, err := s.CreateCalibration(CalibrationRequest{Test: CalFlow, Filament: FilamentSpec{Preset: testPLA}, Start: fp(1.2), End: fp(1.4), Step: fp(0.1), Results: map[string]float64{"filament_flow_ratio": 0.5}})
	if err == nil {
		t.Fatal("a tile at more than twice the flow ratio was accepted")
	}
	if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message, "twice") {
		t.Errorf("message %q", ae.Message)
	}
}

func TestCalibrationThatDoesNotFit(t *testing.T) {
	for name, tc := range map[string]struct {
		machine map[string]any
		req     CalibrationRequest
		want    string
	}{
		"too tall": {map[string]any{"printable_height": "60"}, CalibrationRequest{Test: CalTemperature}, "mm tall"},
		"too wide": {map[string]any{"printable_area": "0x0,100x0,100x260,0x260"}, CalibrationRequest{Test: CalFlow}, "do not fit"},
		"too deep": {map[string]any{"printable_area": "0x0,260x0,260x100,0x100"}, CalibrationRequest{Test: CalFlow}, "do not fit"},
		"tower":    {map[string]any{"printable_area": "0x0,90x0,90x90,0x90"}, CalibrationRequest{Test: CalPressureAdvance}, "does not fit"},
	} {
		s := calStore(t, klipper, keys{"machine": tc.machine})
		tc.req.Filament.Preset = testPLA
		_, err := s.CreateCalibration(tc.req)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message+ae.Hint, tc.want) {
			t.Errorf("%s: %q", name, ae.Message)
		}
	}
}

package projects

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/catalog"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// Calibration tests. The app's own ones vary the value in a mode only its
// Calibration menu switches on, which a project file does not carry. These use
// what every project can hold: G-code at a layer, a flow ratio per object and
// height ranges. The shapes are generated, so no file of the app is needed.
const (
	CalTemperature     = "temperature"
	CalFlow            = "flow"
	CalPressureAdvance = "pressure_advance"
	CalMaxFlow         = "max_flow"
)

// calibrationSettings names the filament setting that takes the result of a test.
var calibrationSettings = map[string]string{
	CalTemperature: "nozzle_temperature", CalFlow: "filament_flow_ratio", CalPressureAdvance: "pressure_advance", CalMaxFlow: "filament_max_volumetric_speed",
}

// CalibrationTests lists the tests in the order one does them.
var CalibrationTests = []string{CalTemperature, CalFlow, CalPressureAdvance, CalMaxFlow}

const (
	maxCalibrationBands = 25
	// maxCalibrationSpeed is the fastest wall of the flow limit test, mm/s: above
	// it the walls are too short to reach the speed for most of their length.
	maxCalibrationSpeed = 300.0
	// paWallSpeed is the wall speed of the pressure advance tower: fast enough to
	// show a wrong value, with a layer of about 6 s so the corners stay firm.
	paWallSpeed = 100.0
	// lowestBelowPreset is how far below the preset's own temperature a tower may
	// go: a preset without a range of its own falls back to one made for PLA.
	lowestBelowPreset = 40.0
	// minCalibrationAccel lets the long walls of the flow limit test reach the
	// speed of their band, mm/s2.
	minCalibrationAccel = 2000.0
)

// nozzleLimits are the highest nozzle temperatures of the printers, from
// Creality's specifications: the printer presets do not hold them.
var nozzleLimits = map[string]float64{"Creality K2 Plus": 350, "Creality K2 Pro": 300, "Creality K2": 300}

// CalibrationRequest is create_calibration.
type CalibrationRequest struct {
	Test     string
	Name     string // default: the test and the filament
	Printer  string
	Process  string
	Filament FilamentSpec // the colour defaults to white
	BedType  string
	// Start, End and Step are the values to try; nil takes a default from the preset.
	Start, End, Step *float64
	// Results are filament settings found by earlier tests (see resultKeys). They
	// apply to this test before its values are worked out.
	Results map[string]float64
}

// CalibrationBand is one value of a test and where it is: a height range of
// the tower, or an object.
type CalibrationBand struct {
	Value    float64
	From, To float64 // mm above the bed
	Object   string  // flow: the tile
}

// Calibration is the project of a calibration print.
type Calibration struct {
	Info    *Info
	Test    string
	Setting string  // the filament setting that takes the result
	Preset  float64 // what the filament preset has now
	Current float64 // what the test starts from: a result given, else Preset
	Bands   []CalibrationBand
	Notes   []string
}

var purgeSpeedRE = regexp.MustCompile(`filament_max_volumetric_speed\s*\[[^\]]*\]`)

// resultKeys are the settings Results may hold, with the values they take.
var resultKeys = map[string][2]float64{
	"nozzle_temperature": {1, 400}, "filament_flow_ratio": {0.5, 1.5}, "pressure_advance": {0, 2}, "filament_max_volumetric_speed": {0.1, 200},
}

// neutral are process settings that would change speed, flow or temperature
// along the height, or the shape of the walls, in every test.
var neutral = map[string]any{
	"enable_support": false, "raft_layers": 0, "print_sequence": "by layer", "spiral_mode": false,
	"speed_limit_to_height_enable": false, "acceleration_limit_mess_enable": false, "material_flow_dependent_temperature": false,
	"max_volumetric_extrusion_rate_slope": 0, "slow_down_layers": 0, "fuzzy_skin": "none", "precise_z_height": false, "print_flow_ratio": 1,
	"small_area_infill_flow_compensation": false, "bottom_solid_infill_flow_ratio": 1,
}

// wallNeutral are more of them for the towers whose walls are read.
var wallNeutral = map[string]any{
	"z_direction_outwall_speed_continuous": false, "seam_slope_type": "none", "small_perimeter_threshold": 0, "alternate_extra_wall": false,
	"ensure_vertical_shell_thickness": "none", "seam_position": "back", "top_shell_layers": 0, "top_shell_thickness": 0, "bottom_shell_layers": 1, "bottom_shell_thickness": 0,
	"sparse_infill_density": "0%", "slow_down_for_layer_cooling": false, "enable_overhang_speed": false,
}

// CreateCalibration makes a project that prints one filament at several values
// of one setting.
func (s *Store) CreateCalibration(req CalibrationRequest) (*Calibration, error) {
	known := false
	for _, t := range CalibrationTests {
		known = known || t == req.Test
	}
	if !known {
		return nil, invalidf("tests: "+strings.Join(CalibrationTests, ", "), "%q is not a calibration test", req.Test)
	}
	for _, v := range []*float64{req.Start, req.End, req.Step} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1e6) {
			return nil, invalidf("give start, end and step as positive numbers", "%g is not a value to test", *v)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(req.Results)) {
		lim, ok := resultKeys[k]
		if !ok {
			return nil, invalidf("results takes "+strings.Join(slices.Sorted(maps.Keys(resultKeys)), ", "), "%q is not the result of a calibration test", k)
		}
		if v := req.Results[k]; !(v >= lim[0] && v <= lim[1]) {
			return nil, invalidf(fmt.Sprintf("give a number from %s to %s", formatNumber(lim[0]), formatNumber(lim[1])), "%g is not a result for %s", v, k)
		}
	}
	if req.Filament.Colour == "" {
		req.Filament.Colour = "#FFFFFF"
	}
	if strings.TrimSpace(req.Name) == "" {
		short, _, _ := strings.Cut(req.Filament.Preset, " @")
		req.Name = strings.ReplaceAll(req.Test, "_", " ") + " " + short
	}
	info, err := s.CreateProject(CreateRequest{Name: req.Name, Printer: req.Printer, Process: req.Process, Filaments: []FilamentSpec{req.Filament}, BedType: req.BedType})
	if err != nil {
		return nil, err
	}
	res := &Calibration{Test: req.Test}
	err = s.write(info.ID, func(h *handle) error {
		h.what = "made the " + strings.ReplaceAll(req.Test, "_", " ") + " calibration print"
		h.touchAll()
		c := &calibrator{h: h, req: req, res: res, values: map[string]any{}}
		return c.build()
	})
	if err == nil {
		res.Info, err = s.info(info.ID)
	}
	if err != nil {
		_ = removeAll(s.dir(info.ID)) // the project of this call only
		return nil, err
	}
	res.Info.BedTypeFromApp = info.BedTypeFromApp
	return res, nil
}

// calibrator builds one calibration print into a fresh project.
type calibrator struct {
	h      *handle
	req    CalibrationRequest
	res    *Calibration
	values map[string]any // project settings to change
	nozzle float64
	lh     float64
	// The temperatures this print may use; set for the temperature test and when
	// Results holds a temperature.
	tempLow, tempHigh float64
	// fromTop counts the steps down from the highest value instead of up.
	fromTop bool
}

func (c *calibrator) num(key string, def float64) float64 { return cfgFloat(c.h, key, def) }

func (c *calibrator) build() error {
	c.nozzle = c.num("nozzle_diameter", 0)
	if c.nozzle <= 0 {
		return invalidf("pick another printer with list_presets", "the printer preset has no nozzle diameter")
	}
	for k, v := range neutral {
		c.values[k] = v
	}
	// Every layer has the same height, so the bands end on a layer.
	c.lh = c.nozzle / 2
	if c.req.Test == CalMaxFlow {
		c.lh = 0.8 * c.nozzle
	}
	if m := c.num("max_layer_height", 0); m > 0 {
		c.lh = math.Min(c.lh, m)
	}
	c.lh = round6(c.lh)
	c.values["layer_height"], c.values["initial_layer_print_height"] = c.lh, c.lh
	if err := c.useResults(); err != nil {
		return err
	}
	switch c.req.Test {
	case CalTemperature:
		return c.temperature()
	case CalFlow:
		return c.flow()
	case CalPressureAdvance:
		return c.pressureAdvance()
	}
	return c.maxFlow()
}

// useResults puts the results of earlier tests into the project.
func (c *calibrator) useResults() error {
	c.res.Setting = calibrationSettings[c.req.Test]
	c.res.Preset = c.num(c.res.Setting, 0)
	if v, ok := c.req.Results["nozzle_temperature"]; ok || c.req.Test == CalTemperature {
		var err error
		if c.tempLow, c.tempHigh, err = c.temperatureRange(c.num("nozzle_temperature", 0)); err != nil {
			return err
		}
		if ok {
			if v != math.Trunc(v) {
				return invalidf("give whole degrees", "%g C is not a whole temperature", v)
			}
			if err := c.allowedTemperature(v); err != nil {
				return err
			}
		}
	}
	if len(c.req.Results) > 0 {
		values := map[string]any{}
		for k, v := range c.req.Results {
			values[k] = v
			switch k {
			case "nozzle_temperature":
				values["nozzle_temperature_initial_layer"] = v
			case "pressure_advance":
				values["enable_pressure_advance"] = true
			}
		}
		if err := c.h.updateProject(SettingsRequest{Values: values, AllowLocked: true}, &SettingsResult{}); err != nil {
			return err
		}
	}
	c.res.Current = c.num(c.res.Setting, 0)
	return nil
}

// allowedTemperature refuses a temperature outside the range of this print.
func (c *calibrator) allowedTemperature(v float64) error {
	if v < c.tempLow || v > c.tempHigh {
		lo, hi := formatNumber(c.tempLow), formatNumber(c.tempHigh)
		return invalidf(fmt.Sprintf("stay within %s to %s C", lo, hi), "%s C is outside what the filament preset and the printer allow", formatNumber(v))
	}
	return nil
}

// series is the list of values from lo to hi. The defaults apply where the
// request gives nothing (a start alone is the lowest value); a default step is
// the smallest of steps that keeps to maxDefault values.
func (c *calibrator) series(lo, hi float64, steps []float64, maxDefault int) ([]float64, error) {
	r := c.req
	if r.Start != nil {
		lo = *r.Start
		if r.End != nil {
			lo, hi = math.Min(*r.Start, *r.End), math.Max(*r.Start, *r.End)
		}
	} else if r.End != nil {
		hi = *r.End
	}
	values, err := valueSeries(lo, hi, r.Step, steps, maxDefault)
	if err != nil {
		return nil, err
	}
	rest := hi - values[len(values)-1]
	from, missed, tested := "lowest", hi, values[len(values)-1]
	if c.fromTop {
		for i := range values {
			values[i] = math.Round((values[i]+rest)*1e4) / 1e4
		}
		from, missed, tested = "highest", lo, values[0]
	}
	if rest > 1e-4 && (r.Start != nil || r.End != nil || r.Step != nil) {
		c.note("The steps count from the %s value and do not reach %s: the last value tested is %s.", from, formatNumber(round6(missed)), formatNumber(tested))
	}
	return values, nil
}

func valueSeries(lo, hi float64, given *float64, steps []float64, maxDefault int) ([]float64, error) {
	if hi <= lo {
		return nil, invalidf("give start and end with some distance between them", "there is nothing to compare from %s to %s", formatNumber(round6(lo)), formatNumber(round6(hi)))
	}
	count := func(step float64) float64 { return math.Floor((hi-lo)/step+1e-6) + 1 }
	step := steps[len(steps)-1]
	if given != nil {
		step = *given
		if step <= 0 {
			return nil, invalidf("give a step above 0", "a step of %g does not move", step)
		}
	} else {
		for _, st := range steps {
			if count(st) <= float64(maxDefault) {
				step = st
				break
			}
		}
	}
	n := count(step)
	if n < 2 || n > maxCalibrationBands {
		return nil, invalidf(fmt.Sprintf("choose start, end and step for 2 to %d values", maxCalibrationBands),
			"%s to %s in steps of %g is %g value(s)", formatNumber(round6(lo)), formatNumber(round6(hi)), step, n)
	}
	out := make([]float64, int(n))
	for i := range out {
		out[i] = math.Round((lo+float64(i)*step)*1e4) / 1e4
		if i > 0 && out[i] == out[i-1] {
			return nil, invalidf("give a larger step", "a step of %g is too small to tell the values apart", step)
		}
	}
	return out, nil
}

// bandHeight is the height of a band: at least mm, in whole layers.
func (c *calibrator) bandHeight(mm float64, layers int) float64 {
	n := math.Max(math.Ceil(mm/c.lh-1e-6), float64(layers))
	return round6(n * c.lh)
}

// bands stacks the values from the bed up and checks the height.
func (c *calibrator) bands(values []float64, height float64) error {
	total := height * float64(len(values))
	if m := c.h.geometry().MaxHeight; m > 0 && total > m {
		return invalidf("use a larger step or a smaller range", "a tower of %d values is %.0f mm tall, the printer takes %.0f mm", len(values), total, m)
	}
	for i, v := range values {
		c.res.Bands = append(c.res.Bands, CalibrationBand{Value: v, From: round6(float64(i) * height), To: round6(float64(i+1) * height)})
	}
	return nil
}

func (c *calibrator) note(format string, a ...any) {
	c.res.Notes = append(c.res.Notes, fmt.Sprintf(format, a...))
}

// apply writes the collected settings; one this version lacks is left out.
func (c *calibrator) apply() error {
	cfg, err := c.h.cfg()
	if err != nil {
		return err
	}
	for k := range c.values {
		if _, ok := cfg.Get(k); !ok {
			delete(c.values, k)
		}
	}
	return c.h.updateProject(SettingsRequest{Values: c.values, AllowLocked: true}, &SettingsResult{})
}

// add puts a generated object on the plate, its box centred on (x, y).
func (c *calibrator) add(name string, m *mesh.Mesh, x, y float64) (*threemf.Object, error) {
	bb, ok := m.BBox()
	if !ok {
		return nil, errf(CodeInternal, "", "the calibration shape %q is empty", name)
	}
	ctr := center3(bb)
	at := c.h.absolute(mesh.Translate(x-ctr[0], y-ctr[1], -float64(bb.Min[2])), 1)
	o, err := c.h.p.AddObject(threemf.ObjectSpec{Name: name, Mesh: m, Transform: &at, Extruder: 1, Plate: 1})
	if err != nil {
		return nil, errf(CodeInternal, "", "adding %q failed: %v", name, err)
	}
	return o, nil
}

// addTower puts the one object of a tower in the middle of the bed.
func (c *calibrator) addTower(m *mesh.Mesh) (*threemf.Object, error) {
	b := c.h.geometry().rect()
	bb, _ := m.BBox()
	if s := size3(bb); s[0]+20 > b.x1-b.x0 || s[1]+20 > b.y1-b.y0 {
		return nil, invalidf("pick another printer with list_presets", "the test (%.0f x %.0f mm) does not fit on this bed", s[0], s[1])
	}
	return c.add(strings.ReplaceAll(c.req.Test, "_", " ")+" tower", m, (b.x0+b.x1)/2, (b.y0+b.y1)/2)
}

// commands writes one line of G-code before the first layer of each band above
// the first, whose value the project settings already hold.
func (c *calibrator) commands(line func(v float64) string, repeatFirst bool) error {
	var items []threemf.GCodeItem
	add := func(z, v float64) {
		items = append(items, threemf.GCodeItem{TopZ: round6(z), Type: threemf.GCodeCustom, Extra: line(v)})
	}
	for i, b := range c.res.Bands {
		if i > 0 {
			add(b.From+c.lh, b.Value)
		} else if repeatFirst {
			add(2*c.lh, b.Value)
		}
	}
	if err := c.h.p.SetCustomGCodes(1, threemf.ModeSingleExtruder, items); err != nil {
		return errf(CodeInternal, "", "%v", err)
	}
	return nil
}

func (c *calibrator) brim() { c.values["brim_type"], c.values["brim_width"] = "outer_only", 5 }

// label is the raised number of a band whose lower edge is at z.
func (c *calibrator) label(v, height, width float64) mesh.Label {
	return mesh.NewLabel(formatNumber(v), height-1.2, 2.4*width)
}

const labelRaise = 0.5

// --- temperature ---

// temperatureRange is what the tower may use: the range of the filament preset
// within the limit of the printer.
func (c *calibrator) temperatureRange(temp float64) (lo, hi float64, err error) {
	lo, hi = c.num("nozzle_temperature_range_low", 0), c.num("nozzle_temperature_range_high", 0)
	if temp <= 0 {
		return 0, 0, invalidf("pick a filament preset with a nozzle temperature", "the filament preset has no nozzle temperature")
	}
	if temp < lo || temp > hi {
		c.note("The preset's temperature range (%s to %s C) does not hold its own temperature of %s C, so the test stays within 20 C of that temperature.", formatNumber(lo), formatNumber(hi), formatNumber(temp))
		lo, hi = temp-20, temp+20
	}
	lo = math.Max(lo, temp-lowestBelowPreset)
	model := c.h.p.Settings.String("printer_model")
	if limit, ok := nozzleLimits[model]; ok {
		hi = math.Min(hi, limit)
	} else {
		c.note("The highest nozzle temperature of the printer %q is not known here: the test only keeps to the filament preset's range.", model)
	}
	return lo, hi, nil
}

func (c *calibrator) temperature() error {
	lo, hi := c.tempLow, c.tempHigh
	if hi-lo < 10 {
		return invalidf("tune another filament preset, or keep the temperature the preset has", "this filament preset leaves %s to %s C on this printer: too little for a temperature test", formatNumber(lo), formatNumber(hi))
	}
	for _, v := range []*float64{c.req.Start, c.req.End} {
		if v != nil {
			if err := c.allowedTemperature(*v); err != nil {
				return err
			}
		}
	}
	// The hot end comes first: a start alone is the hottest value, an end alone
	// the coldest, and the other end lies 40 C from it.
	top := math.Min(c.res.Current+20, hi)
	bottom := math.Max(top-40, lo)
	c.fromTop = c.req.Start != nil || c.req.End == nil // an end alone is counted from
	if s, e := c.req.Start, c.req.End; s != nil && e == nil {
		bottom = math.Max(*s-40, lo)
		c.req.Start, c.req.End = &bottom, s
	} else if e != nil && s == nil {
		top = math.Min(*e+40, hi)
		c.req.Start, c.req.End = e, &top
	}
	values, err := c.series(bottom, top, []float64{5}, maxCalibrationBands)
	if err != nil {
		return err
	}
	for i, j := 0, len(values)-1; i < j; i, j = i+1, j-1 {
		values[i], values[j] = values[j], values[i] // the hottest at the bottom
	}
	for _, v := range values {
		if v != math.Trunc(v) {
			return invalidf("give whole degrees", "%g C is not a whole temperature", v)
		}
		if err := c.allowedTemperature(v); err != nil {
			return err
		}
	}
	height := c.bandHeight(10, 20)
	if err := c.bands(values, height); err != nil {
		return err
	}
	c.brim()
	c.values["nozzle_temperature"], c.values["nozzle_temperature_initial_layer"] = values[0], values[0]
	if err := c.apply(); err != nil {
		return err
	}
	if _, err := c.addTower(c.temperatureTower(height)); err != nil {
		return err
	}
	return c.commands(func(v float64) string { return "M104 S" + formatNumber(v) }, false)
}

// temperatureTower stacks blocks of a labelled pillar, a bridge with two cones
// under it (stringing) and a 45 degree overhang.
func (c *calibrator) temperatureTower(height float64) *mesh.Mesh {
	const depth, slab, gap, post, reach = 12.0, 1.6, 26.0, 10.0, 6.0
	labels := make([]mesh.Label, len(c.res.Bands))
	left := 18.0
	for i, b := range c.res.Bands {
		labels[i] = mesh.NewLabel(formatNumber(b.Value), 0.55*height, 2.4*c.nozzle)
		left = math.Max(left, labels[i].Width+3)
	}
	x1, x2 := left+gap, left+gap+post
	m := mesh.BoxAt([3]float64{0, 0, 0}, [3]float64{x2 + reach, depth, 1})
	for i, b := range c.res.Bands {
		z, under := b.From, b.To-slab
		m.Append(mesh.BoxAt([3]float64{0, 0, z}, [3]float64{left, depth, b.To}))
		m.Append(mesh.BoxAt([3]float64{x1, 0, z}, [3]float64{x2, depth, b.To}))
		m.Append(mesh.BoxAt([3]float64{left - 1, 0, under}, [3]float64{x2 + reach, depth, b.To}))
		m.Append(mesh.PrismY([][2]float64{{x2 - 1, under - reach - 1}, {x2 + reach, under}, {x2 + reach, under + 0.1}, {x2 - 1, under + 0.1}}, 0, depth))
		foot := z - 0.1
		if i == 0 {
			foot = 0.5
		}
		for _, x := range []float64{left + gap*0.3, left + gap*0.7} {
			m.Append(mesh.Cone(x, depth/2, foot, z+0.65*height, 2.5, math.Max(0.6, 1.2*c.nozzle)))
		}
		m.Append(labels[i].OnFront(left/2, 0, z+0.225*height, labelRaise, 0.5))
	}
	return m
}

// --- flow ---

func (c *calibrator) flow() error {
	ff := c.res.Current
	if ff <= 0 {
		return invalidf("pick another filament preset", "the filament preset has no flow ratio")
	}
	values, err := c.series(ff-0.08, ff+0.08, []float64{0.02}, maxCalibrationBands)
	if err != nil {
		return err
	}
	for _, v := range values {
		if v < 0.5 || v > 1.5 {
			return invalidf("give flow ratios such as 0.9 to 1.05", "a flow ratio of %g is outside 0.5 to 1.5", v)
		}
	}
	if last := values[len(values)-1]; last/ff > 2 {
		return invalidf("stay below twice the filament's flow ratio", "a flow ratio of %g is more than twice the %g this test starts from, which the slicer does not take", last, ff)
	}
	c.values["ironing_type"], c.values["top_solid_infill_flow_ratio"] = "no ironing", 1
	c.values["top_shell_layers"], c.values["bottom_shell_layers"], c.values["sparse_infill_density"] = 5, 3, "35%"
	if err := c.apply(); err != nil {
		return err
	}
	// Rows from the front left, the lowest value first.
	const side, tab, space = 30.0, 12.0, 6.0
	cols := int(math.Ceil(math.Sqrt(float64(len(values)))))
	rows := (len(values) + cols - 1) / cols
	w, d := float64(cols)*(side+space)-space, float64(rows)*(side+tab+space)-space
	b := c.h.geometry().rect()
	if w+2*PlacementMargin > b.x1-b.x0 || d+2*PlacementMargin > b.y1-b.y0 {
		return invalidf("use a larger step or a smaller range", "%d tiles (%.0f x %.0f mm) do not fit on the bed", len(values), w, d)
	}
	x0, y0 := (b.x0+b.x1-w)/2, (b.y0+b.y1-d)/2
	height := round6(10 * c.lh)
	for i, v := range values {
		low := height - 3*c.lh
		m := mesh.BoxAt([3]float64{0, tab, 0}, [3]float64{side, tab + side, height})
		m.Append(mesh.BoxAt([3]float64{0, 0, 0}, [3]float64{side, tab + 1, low}))
		l := mesh.NewLabel(formatNumber(v), 7, 2.4*c.nozzle)
		if l.Width > side-2 {
			fit := (side - 2) / l.Width
			// The longest number (1.0001) at 0.8 mm keeps strokes of 1.5 nozzles.
			l = mesh.NewLabel(formatNumber(v), 7*fit, 2.4*c.nozzle*fit)
		}
		m.Append(l.OnTop(side/2, tab/2, low, 3*c.lh, c.lh/2))
		name := "flow " + formatNumber(v)
		x, y := x0+float64(i%cols)*(side+space)+side/2, y0+float64(i/cols)*(side+tab+space)+(side+tab)/2
		o, err := c.add(name, m, x, y)
		if err != nil {
			return err
		}
		// The project prints ratio x filament_flow_ratio, so the tile gets exactly v.
		if err := c.h.p.SetObjectOverride(o.ID, "print_flow_ratio", formatNumber(round6(v/ff))); err != nil {
			return errf(CodeInternal, "", "%v", err)
		}
		c.res.Bands = append(c.res.Bands, CalibrationBand{Value: v, To: height, Object: name})
	}
	return nil
}

// --- pressure advance ---

func (c *calibrator) pressureAdvance() error {
	pa := c.res.Current
	if f := c.h.p.Settings.String("gcode_flavor"); f != "klipper" {
		return invalidf("use the Calibration menu of Creality Print for this printer", "the pressure advance test needs a printer with Klipper firmware; this printer preset writes %q G-code", f)
	}
	if on := c.h.p.Settings.String("enable_pressure_advance"); on != "1" && on != "true" {
		c.note("Pressure advance is switched off in this filament preset: normal prints use the printer's own value, not the %s of the preset. Setting the result with enable_pressure_advance replaces the printer's value.", formatNumber(pa))
	}
	values, err := c.series(0, math.Max(0.08, 2*pa), []float64{0.002, 0.005, 0.01, 0.02, 0.05, 0.1}, 20)
	if err != nil {
		return err
	}
	if last := values[len(values)-1]; last > 2 {
		return invalidf("give values such as 0 to 0.1", "a pressure advance of %g is above 2", last)
	}
	height := c.bandHeight(5, 16)
	if err := c.bands(values, height); err != nil {
		return err
	}
	for k, v := range wallNeutral {
		c.values[k] = v
	}
	c.brim()
	c.values["wall_loops"], c.values["outer_wall_speed"], c.values["inner_wall_speed"] = 2, paWallSpeed, paWallSpeed
	c.values["enable_pressure_advance"], c.values["pressure_advance"] = true, values[0]
	width := 1.05 * c.nozzle
	c.values["outer_wall_line_width"], c.values["inner_wall_line_width"] = round6(width), round6(width)
	if limit := c.num("filament_max_volumetric_speed", 0); limit > 0 {
		if speed := limit / (wallArea(width, c.lh) * c.num("filament_flow_ratio", 1)); speed < 60 {
			c.note("The filament's flow limit of %s mm3/s holds the walls to about %.0f mm/s: at that speed the bands differ little and the test is hard to read.", formatNumber(limit), speed)
		}
	}
	if err := c.apply(); err != nil {
		return err
	}
	if _, err := c.addTower(c.wallTower(80, 80, height, width)); err != nil {
		return err
	}
	// The second layer repeats the first value: a start macro of the firmware may
	// set its own a moment after the print starts.
	return c.commands(func(v float64) string { return "SET_PRESSURE_ADVANCE ADVANCE=" + formatNumber(v) }, true)
}

// wallTower is a box printed as walls only, with the value of each band on the
// front and a ridge at the back that takes the seam. A front too narrow for the
// widest label grows, so that no stroke hangs in the air and none gets too thin.
func (c *calibrator) wallTower(w, d, height, line float64) *mesh.Mesh {
	top := c.res.Bands[len(c.res.Bands)-1].To
	for _, b := range c.res.Bands {
		w = math.Max(w, math.Ceil(c.label(b.Value, height, line).Width+2))
	}
	m := mesh.BoxAt([3]float64{0, 0, 0}, [3]float64{w, d, top})
	m.Append(mesh.PrismZ([][2]float64{{w/2 - 4, d - 0.5}, {w/2 + 4, d - 0.5}, {w / 2, d + 2.5}}, 0, top))
	for _, b := range c.res.Bands {
		m.Append(c.label(b.Value, height, line).OnFront(w/2, 0, b.From+0.6, labelRaise, 0.5))
	}
	return m
}

// --- flow limit ---

// wallArea is the cross section of a line, as the slicer counts it.
func wallArea(width, layer float64) float64 { return layer * (width - layer*(1-math.Pi/4)) }

// decimal writes a number with a decimal point, so that a formula around it does
// not divide whole numbers.
func decimal(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// slowFirstLayer keeps the first layer (brim, wall and bottom) at or below a
// flow: the raised limit of the filament no longer does.
func (c *calibrator) slowFirstLayer(flow float64) {
	width := round6(1.25 * c.nozzle)
	c.values["initial_layer_line_width"] = width
	per := wallArea(width, c.lh) * c.num("filament_flow_ratio", 1) * math.Max(1, c.num("initial_layer_flow_ratio", 1))
	most := math.Floor(flow/per*100) / 100
	for _, k := range []string{"initial_layer_speed", "initial_layer_infill_speed"} {
		if v := c.num(k, 0); v <= 0 || v > most {
			c.values[k] = most
		}
	}
}

func (c *calibrator) maxFlow() error {
	limit := c.res.Current
	if limit <= 0 {
		return invalidf("pick a filament preset with a max volumetric speed", "the filament preset has no max volumetric speed to start from")
	}
	steps := []float64{0.1, 0.2, 0.5, 1, 2, 5}
	lo, hi := 0.5*limit, 1.5*limit
	if limit >= 4 {
		lo, hi = math.Floor(lo), math.Ceil(hi)
	}
	width := round6(1.75 * c.nozzle)
	// The slicer's limit counts what is extruded, flow ratio included.
	per := wallArea(width, c.lh) * c.num("filament_flow_ratio", 1)
	fastest := math.Min(maxCalibrationSpeed, c.num("machine_max_speed_x", maxCalibrationSpeed))
	if most := math.Floor(fastest*per*10) / 10; hi > most { // the default only
		lo, hi = math.Min(lo, math.Floor(5*most)/10), most
		if limit >= 4 {
			lo, hi = math.Floor(lo), math.Floor(hi)
		}
	}
	values, err := c.series(lo, hi, steps, 20)
	if err != nil {
		return err
	}
	speed := func(v float64) float64 { return math.Round(v/per*100) / 100 }
	last := values[len(values)-1]
	if values[0] <= 0 || speed(values[0]) < 1 {
		return invalidf("start above 0", "a flow of %g mm3/s does not print", values[0])
	}
	if speed(last) > fastest {
		return invalidf(fmt.Sprintf("end at %.0f or less", math.Floor(fastest*per)), "%g mm3/s needs a wall speed of %.0f mm/s, more than the %.0f mm/s this test uses", last, speed(last), fastest)
	}
	height := c.bandHeight(5, 16)
	if err := c.bands(values, height); err != nil {
		return err
	}
	for k, v := range wallNeutral {
		c.values[k] = v
	}
	c.brim()
	c.values["wall_loops"], c.values["outer_wall_line_width"] = 1, width
	c.values["outer_wall_speed"] = speed(values[0]) // the prime line at the start follows it
	c.values["filament_max_volumetric_speed"] = math.Max(limit, last+1)
	c.slowFirstLayer(math.Min(values[0], limit))
	for _, k := range []string{"outer_wall_acceleration", "default_acceleration"} {
		if a := c.num(k, 0); a > 0 && a < minCalibrationAccel { // 0 leaves it to the printer
			want := minCalibrationAccel
			for _, m := range []string{"machine_max_acceleration_x", "machine_max_acceleration_y", "machine_max_acceleration_extruding"} {
				if l := c.num(m, 0); l > 0 {
					want = math.Min(want, l)
				}
			}
			c.values[k] = math.Max(a, want)
		}
	}
	// The K2's start purge runs at the filament's limit: keep it at the one
	// this test starts from.
	if start := c.h.p.Settings.String("machine_start_gcode"); purgeSpeedRE.MatchString(start) {
		c.values["machine_start_gcode"] = purgeSpeedRE.ReplaceAllLiteralString(start, decimal(limit))
		c.note("The purge at the start runs at %s mm3/s, the limit this test starts from: this project's start G-code holds that number instead of the raised limit.", formatNumber(limit))
	}
	if err := c.apply(); err != nil {
		return err
	}
	o, err := c.addTower(c.wallTower(40, 100, height, width))
	if err != nil {
		return err
	}
	opt, ok := c.h.s.cfg.Catalog.Get("outer_wall_speed")
	if !ok || !opt.HasScope(catalog.ScopeLayerRange) {
		return errf(CodeInternal, "", "outer_wall_speed cannot be set by height")
	}
	var ranges []threemf.LayerRange
	for _, b := range c.res.Bands {
		r := threemf.LayerRange{MinZ: b.From, MaxZ: b.To}
		r.Options.Set("layer_height", formatNumber(c.lh)) // the slicer crashes on a range without it
		r.Options.Set("outer_wall_speed", objectValue(opt, speed(b.Value)))
		ranges = append(ranges, r)
	}
	if err := c.h.p.SetLayerRanges(o.ID, ranges); err != nil {
		return errf(CodeInternal, "", "%v", err)
	}
	return nil
}

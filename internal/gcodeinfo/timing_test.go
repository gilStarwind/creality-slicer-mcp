package gcodeinfo

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// limitsConfig is a machine whose moves are easy to work out by hand: 1000 mm/s2,
// no jerk to speak of, 54 s per filament change.
const limitsConfig = `
; CONFIG_BLOCK_START
; machine_max_acceleration_extruding = 1000,1000
; machine_max_acceleration_retracting = 1000,1000
; machine_max_acceleration_travel = 1000,1000
; machine_max_jerk_e = 0.001,0.001
; machine_max_jerk_x = 0.001,0.001
; machine_max_jerk_y = 0.001,0.001
; machine_max_jerk_z = 0.001,0.001
; machine_load_filament_time = 26
; machine_unload_filament_time = 28
; CONFIG_BLOCK_END
`

// featureSeconds replays a G-code with limitsConfig and a total printing time (0
// for none).
func featureSeconds(t *testing.T, total int, gcode string) map[string]FeatureTime {
	t.Helper()
	path := write(t, gcode+limitsConfig)
	sum, err := ReadSummary(path)
	if err != nil {
		t.Fatal(err)
	}
	sum.TimeSeconds = total
	ft, err := FeatureTimes(path, sum)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]FeatureTime{}
	for i, f := range ft {
		if _, twice := out[f.Feature]; twice || f.Seconds <= 0 || i > 0 && f.Seconds > ft[i-1].Seconds {
			t.Fatalf("not one line per feature, longest first: %+v", ft)
		}
		out[f.Feature] = f
	}
	return out
}

func wantSeconds(t *testing.T, got map[string]FeatureTime, want map[string]float64) {
	t.Helper()
	for name, s := range want {
		if math.Abs(got[name].Seconds-s) > 0.02*s+0.005 {
			t.Errorf("%s takes %.3f s, want %.3f", name, got[name].Seconds, s)
		}
	}
	for name, f := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("unexpected %s: %+v", name, f)
		}
	}
}

func TestFeatureTimesReplaysTheMoves(t *testing.T) {
	// From rest to rest at 1000 mm/s2: d/v + v/a, and 2*sqrt(d/a) when the move is
	// too short to reach its speed.
	got := featureSeconds(t, 0, `M83
;TYPE:Outer wall
G1 X100 E5 F6000
G1 E-1 F600
G1 X0 F12000
G1 E1 F600
;TYPE:Inner wall
G1 X1 E0.1 F60000
G4 P1500
G4 S2
`)
	wantSeconds(t, got, map[string]float64{
		"Outer wall": 1.1, "Inner wall": 2 * math.Sqrt(0.001),
		TimeTravel: 0.7, TimeRetract: 2 * 0.11, TimeWait: 3.5,
	})
	if w := got["Outer wall"]; w.E[0] != 5 || w.LenMM != 100 {
		t.Errorf("outer wall %+v, want 5 mm of T0 over 100 mm", w)
	}
}

// Moves in one line pass their junction at full speed; a corner stops the head.
func TestFeatureTimesJunctions(t *testing.T) {
	straight := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG1 X50 E1 F6000\nG1 X100 E1\n")
	wantSeconds(t, straight, map[string]float64{"Outer wall": 1.1})
	corner := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG1 X50 E1 F6000\nG1 Y50 E1\n")
	wantSeconds(t, corner, map[string]float64{"Outer wall": 1.2})
	faster := featureSeconds(t, 0, "M83\nSET_VELOCITY_LIMIT ACCEL=4000 ACCEL_TO_DECEL=4000\n;TYPE:Outer wall\nG1 X50 E1 F6000\nG1 Y50 E1\n")
	wantSeconds(t, faster, map[string]float64{"Outer wall": 1.05})
}

// An arc is as long as its curve, in both directions, and a full circle is no
// move of zero length.
func TestFeatureTimesArcs(t *testing.T) {
	for _, c := range []struct {
		line string
		mm   float64
	}{
		{"G3 X-50 Y0 I-50 J0 E5 F6000", math.Pi * 50},
		{"G2 X0 Y50 I-50 J0 E5 F6000", 1.5 * math.Pi * 50},
		{"G3 X0 Y50 I-50 J0 E5 F6000", 0.5 * math.Pi * 50},
		{"G2 X50 Y0 I-50 J0 P1 E5 F6000", 2 * math.Pi * 50},
	} {
		got := featureSeconds(t, 0, "M83\nG1 X50 Y0 F6000\n;TYPE:Outer wall\n"+c.line+"\n")["Outer wall"]
		if math.Abs(got.LenMM-c.mm) > 0.01 || math.Abs(got.Seconds-c.mm/100-0.1) > 0.12 {
			t.Errorf("%s: %.2f mm in %.2f s, want %.2f mm", c.line, got.LenMM, got.Seconds, c.mm)
		}
	}
}

// The start G-code, and the purge and the waits of a filament change, are not
// printing, retraction or waiting of the feature whose tag is still on.
func TestFeatureTimesFilamentChange(t *testing.T) {
	got := featureSeconds(t, 0, `M83
;TYPE:Custom
T0
; FLUSH_START
G1 E10 F600
G4 P5000
; FLUSH_END
G1 X10 E1 F600
;TYPE:Prime tower
G1 X110 E3 F6000
T1
; FLUSH_START
G1 E100 F600
G4 P5000
; FLUSH_END
G1 X10 E2 F6000
`)
	wantSeconds(t, got, map[string]float64{
		TimeStart: 1.01 + 5 + 1.01, TimeChange: 54 + 10.01 + 5, "Prime tower": 2.2,
	})
	if e := got["Prime tower"].E; len(e) != 2 || e[0] != 3 || e[1] != 2 {
		t.Errorf("prime tower filament %v, want 3 mm of T0 and 2 mm of T1", e)
	}
}

// layersOf builds layers of one 1000 mm wall each (10.1 s) with the time the
// slicer's clock shows at the end of each; extra lines go before the layer's end.
func layersOf(ends []float64, extra map[int]string) string {
	var b strings.Builder
	b.WriteString("M83\n;TYPE:Outer wall\n")
	for i, end := range ends {
		fmt.Fprintf(&b, "G1 X%d E10 F6000\n%s;TIME_ELAPSED:%g\n;LAYER_CHANGE\n;TIME_ELAPSED:%g\n", 1000*((i+1)%2), extra[i], end, end+1)
	}
	return b.String()
}

// Every limit a file can set changes the time of the moves it is about.
func TestFeatureTimesLimits(t *testing.T) {
	wall := func(pre, moves string) string { return "M83\n" + pre + ";TYPE:Outer wall\n" + moves }
	line := "G1 X100 E1 F6000\n"
	for name, c := range map[string]struct {
		config, gcode string
		feature       string
		want          float64
	}{
		"axis speed":     {"; machine_max_speed_x = 50,50\n", wall("", line), "Outer wall", 2.05},
		"axis speed, Z":  {"; machine_max_speed_z = 10,10\n", wall("", "G1 Z10 F6000\n"), TimeTravel, 1.01},
		"axis accel":     {"; machine_max_acceleration_x = 500,500\n", wall("", line), "Outer wall", 1.2},
		"M204 S":         {"", wall("M204 S500\n", line), "Outer wall", 1.2},
		"M204 P":         {"", wall("M204 P500\n", line+"G1 X0 F6000\n"), "Outer wall", 1.2},
		"M204 P, travel": {"", wall("M204 P500\n", line+"G1 X0 F6000\n"), TimeTravel, 1.1},
		"M204 T":         {"", wall("M204 T500\n", line+"G1 X0 F6000\n"), TimeTravel, 1.2},
		"M204 R":         {"", wall("M204 R500\n", "G1 E-10 F600\n"), TimeRetract, 1.02},
		"travel accel":   {"; machine_max_acceleration_travel = 500,500\n", wall("", "G1 X100 F6000\n"), TimeTravel, 1.2},
		"VELOCITY":       {"", wall("SET_VELOCITY_LIMIT VELOCITY=50\n", line), "Outer wall", 2.05},
		// The corner is taken at up to 50 mm/s: each side of it saves 0.025 s.
		"SQUARE_CORNER_VELOCITY": {"", wall("SET_VELOCITY_LIMIT SQUARE_CORNER_VELOCITY=50\n", "G1 X50 E1 F6000\nG1 Y50 E1\n"), "Outer wall", 1.2 - 4*0.0125 - 2*0.0125},
	} {
		// The first value of a key counts, so the case's own goes before the others.
		config := limitsConfig
		if c.config != "" {
			config = strings.Replace(config, "BLOCK_START\n", "BLOCK_START\n"+c.config, 1)
			key := strings.SplitN(c.config, " =", 2)[0]
			if i := strings.LastIndex(config, key); strings.Count(config, key) > 1 {
				config = config[:i] + config[i+strings.Index(config[i:], "\n")+1:]
			}
		}
		path := write(t, c.gcode+config)
		sum, err := ReadSummary(path)
		if err != nil {
			t.Fatal(err)
		}
		sum.TimeSeconds = 0
		ft, err := FeatureTimes(path, sum)
		if err != nil {
			t.Fatal(err)
		}
		got := 0.0
		for _, f := range ft {
			if f.Feature == c.feature {
				got = f.Seconds
			}
		}
		if math.Abs(got-c.want) > 0.02 {
			t.Errorf("%s: %s takes %.3f s, want %.3f", name, c.feature, got, c.want)
		}
	}
}

// A long path in many small moves takes what one long move takes, wherever the
// planner cuts it into batches.
func TestFeatureTimesManyMoves(t *testing.T) {
	var b strings.Builder
	b.WriteString("M83\n;TYPE:Outer wall\n")
	for i := 1; i <= 3*blockBatch; i++ {
		fmt.Fprintf(&b, "G1 X%.1f E0.01 F6000\n", float64(i)/10)
	}
	got := featureSeconds(t, 0, b.String())["Outer wall"].Seconds
	if want := 0.1*3*blockBatch/100 + 0.1; math.Abs(got-want) > 0.01 {
		t.Errorf("%.3f s, want %.3f", got, want)
	}
}

func TestFeatureTimesOddLines(t *testing.T) {
	// More turns, and the height of a helix.
	turns := featureSeconds(t, 0, "M83\nG1 X50 Y0 F6000\n;TYPE:Outer wall\nG2 X50 Y0 I-50 J0 P3 E5 F6000\n")
	if mm := turns["Outer wall"].LenMM; math.Abs(mm-6*math.Pi*50) > 0.1 {
		t.Errorf("three turns are %.1f mm", mm)
	}
	flat := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG3 X0 Y0 I-10 J0 F6000\n")[TimeTravel].Seconds
	helix := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG3 X0 Y0 Z60 I-10 J0 F6000\n")[TimeTravel].Seconds
	if d := helix - flat; math.Abs(d-(math.Hypot(2*math.Pi*10, 60)-2*math.Pi*10)/100) > 0.02 {
		t.Errorf("the climb of a helix adds %.3f s", d)
	}
	// Absolute E, set back with G92; other spellings; a macro with a T; and a wait
	// that would make the split negative or endless.
	got := featureSeconds(t, 0, `M82
G92 E0
TIMELAPSE_START
T3D_LIGHT
T1
;TYPE:Outer wall
G01 X100 E5 F6000
G92 E0
  G1 X0 E5
G04 S-5
G4 S2
`)
	wantSeconds(t, got, map[string]float64{"Outer wall": 2.2, TimeWait: 2})
	if e := got["Outer wall"].E; e[1] != 10 {
		t.Errorf("filament %v, want 10 mm of T1", e)
	}
	long := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG4 S1e308\nG4 S1e308\n")
	if s := long[TimeWait].Seconds; s != 2*24*3600 {
		t.Errorf("endless waits count %g s", s)
	}
}

// A straight line that runs into an arc along its tangent goes on at full speed,
// whichever way the arc turns (the flow per mm stays the same: E has a jerk too).
func TestFeatureTimesTangentArcs(t *testing.T) {
	for _, arc := range []string{"G2 X150 Y-50 I0 J-50 E0.785398", "G3 X150 Y50 I0 J50 E0.785398"} {
		got := featureSeconds(t, 0, "M83\n;TYPE:Outer wall\nG1 X100 E1 F3000\n"+arc+"\n")["Outer wall"].Seconds
		if want := (100+math.Pi*25)/50 + 0.05; math.Abs(got-want) > 0.01 {
			t.Errorf("%s: %.3f s, want %.3f", arc, got, want)
		}
	}
}

// Numbers no file can store are an error, not a result.
func TestFeatureTimesOutOfRange(t *testing.T) {
	for _, moves := range []string{"G1 X1e308 F6000\nG1 X-1e308\n", "G1 X10 E1e308 F6000\nG1 X20 E1e308\n"} {
		path := write(t, "M83\n;TYPE:Outer wall\n"+moves)
		if ft, err := FeatureTimes(path, Summary{}); err == nil {
			t.Errorf("%q gave %+v", moves, ft)
		}
	}
}

func TestFeatureTimesFollowsTheClock(t *testing.T) {
	// A layer a little off is scaled, and shares in the middle of a layer are no
	// layer times.
	got := featureSeconds(t, 33, layersOf([]float64{11, 22, 33}, nil))
	wantSeconds(t, got, map[string]float64{"Outer wall": 33})

	// The heating of the chamber is in the layer after the command.
	heat := featureSeconds(t, 730, layersOf([]float64{10, 720, 730}, map[int]string{0: "M141 S60;set chamber_temperature\n"}))
	wantSeconds(t, heat, map[string]float64{"Outer wall": 30, TimeChamber: 700})

	// Heated before the print, it is in the clock and not in the total.
	before := featureSeconds(t, 30, layersOf([]float64{710, 720, 730}, map[int]string{0: "M141 S60\n"}))
	wantSeconds(t, before, map[string]float64{"Outer wall": 30})

	// Long after the command, or without one, it is not heating.
	late := featureSeconds(t, 730, layersOf([]float64{10, 20, 730}, map[int]string{0: "M141 S60\n"}))
	wantSeconds(t, late, map[string]float64{"Outer wall": 30, TimeOther: 700})

	// So little is left of the heating that it is only rounding.
	left := featureSeconds(t, 38, layersOf([]float64{710, 720, 730}, map[int]string{0: "M191 S60\n"}))
	wantSeconds(t, left, map[string]float64{"Outer wall": 38})

	// A clock that runs backwards is not followed.
	back := featureSeconds(t, 30, layersOf([]float64{10, 5, 30}, nil))
	wantSeconds(t, back, map[string]float64{"Outer wall": 30})

	// A change that the slicer books one layer late stays a change.
	change := featureSeconds(t, 94, layersOf([]float64{10, 20, 30, 94}, map[int]string{0: "T0\n", 2: "T1\n"}))
	wantSeconds(t, change, map[string]float64{"Outer wall": 40, TimeChange: 54})

	// A total above the clock is the part of the changes that the clock leaves out.
	above := featureSeconds(t, 294, layersOf([]float64{10, 74, 84, 94}, map[int]string{0: "T0\n", 1: "T1\n"}))
	wantSeconds(t, above, map[string]float64{"Outer wall": 40, TimeChange: 254})

	// Without a clock the total is all there is to go by.
	none := featureSeconds(t, 12, "M83\n;TYPE:Outer wall\nG1 X1000 E10 F6000\n")
	wantSeconds(t, none, map[string]float64{"Outer wall": 12})
}

// The split of a real file is its total, and the wall and infill moves of a cube
// are most of it.
func TestFeatureTimesOfSlicedFiles(t *testing.T) {
	for path, c := range map[string]struct {
		most string
		part float64
	}{
		oneFilament73:  {"Sparse infill", 0.35},
		twoFilaments73: {TimeChange, 0.8}, // 100 changes for two small cubes
	} {
		sum, err := ReadSummary(path)
		if err != nil {
			t.Fatal(err)
		}
		ft, err := FeatureTimes(path, sum)
		if err != nil {
			t.Fatal(err)
		}
		total, tower := 0.0, 0.0
		for _, f := range ft {
			total += f.Seconds
			if f.Feature == "Prime tower" {
				tower = f.E[0] + f.E[1]
			}
		}
		if math.Abs(total-float64(sum.TimeSeconds)) > 1 {
			t.Errorf("%s: the parts add up to %.0f s, the file says %d", path, total, sum.TimeSeconds)
		}
		if ft[0].Feature != c.most || ft[0].Seconds < c.part*total {
			t.Errorf("%s: most time goes to %+v, want %s", path, ft[0], c.most)
		}
		if (tower > 100) != (path == twoFilaments73) {
			t.Errorf("%s: prime tower filament %.0f mm", path, tower)
		}
	}
	if _, err := FeatureTimes("no such file", Summary{}); err == nil {
		t.Error("a missing file gave no error")
	}
}

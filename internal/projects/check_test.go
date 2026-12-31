package projects

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// put adds a 20 x 20 x 10 box with its centre at x, y and its bottom at z.
func (e *testEnv) put(t *testing.T, id, name string, x, y, z float64) {
	t.Helper()
	e.putBox(t, id, name, [3]float64{20, 20, 10}, x, y, z, 1)
}

func (e *testEnv) putBox(t *testing.T, id, name string, size [3]float64, x, y, z float64, filament int) {
	t.Helper()
	req := AddModelRequest{Path: writeSTL(t, name, size[0], size[1], size[2]), Name: name, X: &x, Y: &y, Z: &z, Filament: filament}
	if _, err := e.st.AddModel(id, req); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) set(t *testing.T, id, scope, target string, values map[string]any) {
	t.Helper()
	if _, err := e.st.UpdateSettings(id, SettingsRequest{Scope: scope, Target: target, Values: values}); err != nil {
		t.Fatal(err)
	}
}

// edit changes the file of a project as another program could.
func (e *testEnv) edit(t *testing.T, id string, change func(h *handle)) {
	t.Helper()
	if err := e.st.write(id, func(h *handle) error { change(h); h.touchAll(); return nil }); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, e *testEnv, id string) *CheckResult {
	t.Helper()
	res, err := e.st.Check(id)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func messageOf(ws []Warning, code string) string {
	for _, w := range ws {
		if w.Code == code {
			return w.Message
		}
	}
	return ""
}

// wantFinding checks that a problem (or a note) of this code says all of parts.
func wantFinding(t *testing.T, ws []Warning, code string, parts ...string) {
	t.Helper()
	msg := messageOf(ws, code)
	if msg == "" {
		t.Errorf("no %s in %+v", code, ws)
		return
	}
	for _, p := range parts {
		if !strings.Contains(msg, p) {
			t.Errorf("%s: %q does not say %q", code, msg, p)
		}
	}
}

func onePLA() FilamentSpec { return FilamentSpec{Preset: testPLA, Colour: "#FFFFFF"} }

func TestCheckOfAGoodAndAnEmptyProject(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Good", onePLA()).ID
	if res := check(t, e, id); len(res.Problems) != 1 || res.Problems[0].Code != "no_objects" {
		t.Errorf("empty project: %+v", res.Problems)
	}
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 80, 60, 0) // side by side, touching
	res := check(t, e, id)
	if len(res.Problems) != 0 {
		t.Errorf("problems %+v", res.Problems)
	}
	if res.Info.Revision != 3 {
		t.Errorf("the check changed the project: revision %d", res.Info.Revision)
	}
}

func TestCheckFindsObjectsInTheWrongPlace(t *testing.T) {
	e := newEnv(t)
	place := func(name string, x, y, z float64) *CheckResult {
		id := e.newProject(t, name, onePLA()).ID
		e.put(t, id, "good", 60, 60, 0)
		e.put(t, id, "bad", x, y, z)
		return check(t, e, id)
	}
	wantFinding(t, place("edge", 255, 100, 0).Problems, "outside_bed", `"bad"`, "crosses the edge", "-52")
	wantFinding(t, place("off", 500, 100, 0).Problems, "outside_bed", "completely off the plate", "without an error")
	wantFinding(t, place("high", 100, 100, 245).Problems, "outside_bed", "255 mm", "printable height of 250 mm")
	wantFinding(t, place("float", 100, 100, 3).Problems, "floating", "3 mm above the bed", "-100")
	wantFinding(t, place("sunk", 100, 100, -4).Notes, "below_bed", "4 mm into the bed")
	res := place("on top", 60, 60, 10) // the slicer refuses a stack of two objects
	wantFinding(t, res.Problems, "floating", "group_objects")
	if messageOf(res.Problems, "objects_overlap") != "" {
		t.Error("a stack does not overlap")
	}

	id := e.newProject(t, "supported", onePLA()).ID
	e.put(t, id, "a", 60, 60, 3)
	e.set(t, id, "", "", map[string]any{"enable_support": true})
	res = check(t, e, id)
	wantFinding(t, res.Notes, "above_bed", "supports")
	if len(res.Problems) != 0 {
		t.Errorf("problems %+v", res.Problems)
	}
}

func TestCheckFindsOverlaps(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Overlap", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 70, 65, 0)
	wantFinding(t, check(t, e, id).Problems, "objects_overlap", `"a" and "b"`, "plate 1", "-101")
	// The same shape at the same place overlaps too.
	id = e.newProject(t, "Same", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 60, 60, 0)
	wantFinding(t, check(t, e, id).Problems, "objects_overlap", `"a" and "b"`)
	// By object, sequence_clearance is the finding.
	e.set(t, id, "", "", map[string]any{"print_sequence": "by object"})
	res := check(t, e, id)
	if messageOf(res.Problems, "objects_overlap") != "" || messageOf(res.Problems, "sequence_clearance") == "" {
		t.Errorf("by object: %+v", res.Problems)
	}
}

// boxMesh is a box between two corners.
func boxMesh(x0, y0, z0, x1, y1, z1 float64) *mesh.Mesh {
	return mesh.Box(x1-x0, y1-y0, z1-z0).Transformed(mesh.Translate((x0+x1)/2, (y0+y1)/2, (z0+z1)/2))
}

func TestNestedShapesDoNotMeet(t *testing.T) {
	// An L around a box: the boxes around them overlap, the shapes do not.
	ell := boxMesh(0, 0, 0, 40, 10, 10)
	ell.Append(boxMesh(0, 10, 0, 10, 40, 10))
	meet := func(b *mesh.Mesh) bool {
		ba, _ := ell.BBox()
		bb, _ := b.BBox()
		c, ok := commonBox(ba, bb)
		if !ok {
			return false
		}
		_, hit := solidsMeet(ell, b, c)
		return hit
	}
	if meet(boxMesh(15, 15, 0, 35, 35, 10)) {
		t.Error("a box in the corner of an L is free")
	}
	if meet(boxMesh(10.2, 10.2, 0, 35, 35, 10)) {
		t.Error("a tight fit is free")
	}
	if !meet(boxMesh(15, 8, 0, 35, 35, 10)) {
		t.Error("a box that runs into the L was missed")
	}
	if !meet(boxMesh(2, 2, 2, 8, 8, 8)) {
		t.Error("a box inside the L was missed")
	}
}

func TestCheckFindsWhatTheSlicerRefuses(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Tower").ID // PLA and PETG
	e.putBox(t, id, "a", [3]float64{20, 20, 10}, 60, 60, 0, 1)
	e.putBox(t, id, "b", [3]float64{20, 20, 10}, 100, 60, 0, 2)
	e.set(t, id, "", "", map[string]any{"enable_prime_tower": true, "wipe_tower_x": 90, "wipe_tower_y": 50})
	wantFinding(t, check(t, e, id).Problems, "tower_overlap", `"b"`, "x 90", "y 50")
	// b is 90 to 110 in x and 50 to 70 in y: under the tower's far end only.
	e.set(t, id, "", "", map[string]any{"wipe_tower_x": 95, "wipe_tower_y": 30, "prime_tower_rib_wall": true, "prime_tower_brim_width": 3})
	res := check(t, e, id)
	wantFinding(t, res.Notes, "tower_near", `"b"`)
	if len(res.Problems) != 0 {
		t.Errorf("a tower that may touch: %+v", res.Problems)
	}
	e.set(t, id, "", "", map[string]any{"wipe_tower_x": 95, "wipe_tower_y": 36.5}) // 3 mm of brim does not matter at the far side
	if messageOf(check(t, e, id).Problems, "tower_overlap") == "" {
		t.Error("the tower's own 12 mm and its brim reach b")
	}
	e.set(t, id, "", "", map[string]any{"wipe_tower_x": 255, "wipe_tower_y": 100})
	res = check(t, e, id)
	wantFinding(t, res.Problems, "tower_outside", "-51")
	if messageOf(res.Problems, "filament_temperatures") != "" {
		t.Error("PLA and PETG go together")
	}
	e.set(t, id, "", "", map[string]any{"wipe_tower_x": 150, "wipe_tower_y": 150})
	if res = check(t, e, id); len(res.Problems) != 0 {
		t.Errorf("tower moved away: %+v", res.Problems)
	}

	id = e.newProject(t, "Vase", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.set(t, id, "", "", map[string]any{"layer_height": 0.2, "spiral_mode": true})
	if msg := messageOf(check(t, e, id).Problems, "vase_by_layer"); msg != "" {
		t.Errorf("one object in vase mode: %s", msg)
	}
	e.put(t, id, "b", 160, 60, 0)
	wantFinding(t, check(t, e, id).Problems, "vase_by_layer", "2 objects")
}

func TestCheckOfMaterialsAndLayers(t *testing.T) {
	h := &handle{}
	got := func(types ...string) string {
		var ws []Warning
		var fils []FilamentInfo
		var used []int
		for i, typ := range types {
			fils = append(fils, FilamentInfo{Type: typ})
			used = append(used, i+1)
		}
		h.checkTemperatures(used, fils, 1, func(code, format string, a ...any) { ws = append(ws, Warning{Code: code}) })
		return messageOrCode(ws)
	}
	for _, ok := range [][]string{{"PLA", "PETG"}, {"PLA", "TPU"}, {"ABS", "PETG"}, {"PA", "ABS"}, {"PLA", "ASA-CF"}, {"PLA", "unknown"}} {
		if got(ok...) != "" {
			t.Errorf("%v go together", ok)
		}
	}
	for _, bad := range [][]string{{"PLA", "ABS"}, {"TPU", "PETG", "ASA"}, {"PET-CF", "PVA"}} {
		if got(bad...) != "filament_temperatures" {
			t.Errorf("%v are refused by the slicer", bad)
		}
	}

	e := newEnv(t)
	id := e.newProject(t, "Thick", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	if err := e.st.write(id, func(h *handle) error { // a file made elsewhere can hold any value
		h.p.Settings.SetString("layer_height", "0.5")
		h.touchAll()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantFinding(t, check(t, e, id).Problems, "layer_height_nozzle", "0.5 mm", "0.4 mm nozzle")

	id = e.newProject(t, "Cold", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	if err := e.st.write(id, func(h *handle) error {
		h.p.Settings.SetList(bedTempKey(h.p.Settings.String("curr_bed_type")), "0")
		h.touchAll()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantFinding(t, check(t, e, id).Problems, "bed_type_unsupported", "filament 1", "-61")
}

func messageOrCode(ws []Warning) string {
	if len(ws) == 0 {
		return ""
	}
	return ws[0].Code
}

func topsOf(t *testing.T, e *testEnv, id string) []float64 {
	t.Helper()
	h, err := e.st.open(id, false)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	return h.layerTops(1)
}

// near reports whether the layers from index i on end at these heights.
func near(tops []float64, i int, want ...float64) bool {
	if len(tops) < i+len(want) {
		return false
	}
	for k, w := range want {
		if math.Abs(tops[i+k]-w) > 1e-6 {
			return false
		}
	}
	return true
}

// minLayer gives a project the min_layer_height of the K2 Plus printer preset.
func minLayer(t *testing.T, e *testEnv, id string) {
	t.Helper()
	e.edit(t, id, func(h *handle) { h.p.Settings.SetList("min_layer_height", "0.08") })
}

// The heights were read from G-code of Creality Print 8.0 for a box 10 mm high.
func TestLayerTopsAreTheSlicers(t *testing.T) {
	e := newEnv(t)
	box := func(name string) string {
		id := e.newProject(t, name, onePLA()).ID
		e.put(t, id, "o", 60, 60, 0)
		minLayer(t, e, id)
		return id
	}
	id := box("plain")
	if tops := topsOf(t, e, id); len(tops) != 50 || !near(tops, 0, 0.2, 0.4) || !near(tops, 49, 10) {
		t.Errorf("plain: %v", tops)
	}
	e.set(t, id, "object", "o", map[string]any{"layer_height": 0.16})
	if tops := topsOf(t, e, id); len(tops) != 62 || !near(tops, 0, 0.2, 0.36) || !near(tops, 61, 9.96) {
		t.Errorf("own layer height: %v", tops)
	}
	ranges := func(id string, rs ...RangeSpec) {
		if _, err := e.st.SetHeightRanges(id, "o", rs); err != nil {
			t.Fatal(err)
		}
	}
	lh := func(v float64) map[string]any { return map[string]any{"layer_height": v} }
	id = box("range")
	ranges(id, RangeSpec{1, 5, lh(0.12)})
	if tops := topsOf(t, e, id); len(tops) != 63 || !near(tops, 4, 1, 1.12) || !near(tops, 37, 4.96, 5.16) || !near(tops, 62, 9.96) {
		t.Errorf("range: %v", tops)
	}
	id = box("two ranges")
	ranges(id, RangeSpec{0, 2, lh(0.12)}, RangeSpec{4, 7.3, lh(0.28)})
	if tops := topsOf(t, e, id); len(tops) != 51 || !near(tops, 15, 2, 2.2) || !near(tops, 25, 4, 4.28) || !near(tops, 36, 7.08, 7.36, 7.56) {
		t.Errorf("two ranges: %v", tops)
	}
	id = box("mixed")
	e.put(t, id, "p", 160, 60, 0)
	e.set(t, id, "object", "p", map[string]any{"layer_height": 0.12})
	if tops := topsOf(t, e, id); !near(tops, 0, 0.2, 0.32, 0.4, 0.44, 0.56, 0.6) || !near(tops, len(tops)-2, 10, 10.04) {
		t.Errorf("two layer heights: %v", tops)
	}
	e.set(t, id, "", "", map[string]any{"print_sequence": "by object"})
	if tops := topsOf(t, e, id); tops != nil {
		t.Errorf("several objects by object have no common layers: %v", tops)
	}
}

func TestActionsLandOnRealLayers(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Actions").ID
	e.put(t, id, "o", 60, 60, 0)
	minLayer(t, e, id)
	if _, err := e.st.SetHeightRanges(id, "o", []RangeSpec{{1, 5, map[string]any{"layer_height": 0.12}}}); err != nil {
		t.Fatal(err)
	}
	actions := func(as ...LayerAction) *CheckResult {
		t.Helper()
		if _, err := e.st.SetLayerActions(id, 1, as); err != nil {
			t.Fatal(err)
		}
		return check(t, e, id)
	}
	// A layer number means the real layer, with the height ranges counted.
	res := actions(LayerAction{Layer: 14, Kind: ActionPause})
	if a := res.Info.Plates[0].Actions[0]; a.Layer != 14 || math.Abs(a.Z-2.08) > 1e-6 {
		t.Errorf("layer 14 is %+v", a)
	}
	if len(res.Problems) != 0 || messageOf(res.Notes, "action_between_layers") != "" {
		t.Errorf("an action on a layer: %+v %+v", res.Problems, res.Notes)
	}
	res = actions(LayerAction{Z: 2, Kind: ActionPause})
	wantFinding(t, res.Notes, "action_between_layers", "the pause at z 2 mm", "layer 14 (z 2.08 mm)", "ends at z 1.96 mm")
	// Two pauses that land on one layer are one; a pause and a filament change are fine.
	wantFinding(t, actions(LayerAction{Z: 2, Kind: ActionPause}, LayerAction{Z: 2.05, Kind: ActionCustom, GCode: "M117 x"}).Problems, "action_lost", "only one", "layer 14")
	wantFinding(t, actions(LayerAction{Z: 2, Kind: ActionToolChange, Filament: 2}, LayerAction{Z: 2.05, Kind: ActionToolChange, Filament: 1}).Problems, "action_lost", "only the last")
	if msg := messageOf(actions(LayerAction{Layer: 14, Kind: ActionPause}, LayerAction{Layer: 14, Kind: ActionToolChange, Filament: 2}).Problems, "action_lost"); msg != "" {
		t.Error(msg)
	}
	// The last layer ends at 9.96 of the 10 mm.
	wantFinding(t, actions(LayerAction{Z: 9.98, Kind: ActionPause}).Problems, "action_lost", "above its last layer")
	// So does a layer number past the last one, however thick the layers are.
	wantFinding(t, actions(LayerAction{Layer: 70, Kind: ActionPause}).Problems, "action_above_model")
	res = actions(LayerAction{Z: 12, Kind: ActionPause})
	if messageOf(res.Problems, "action_above_model") == "" || messageOf(res.Problems, "action_lost") != "" {
		t.Errorf("above the model: %+v", res.Problems)
	}
}

func TestSliceNamesWhatTheSlicerDoesNotSay(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Silent", onePLA()).ID
	e.put(t, id, "good", 60, 60, 0)
	e.put(t, id, "gone", 500, 60, 0)
	out, err := e.st.Slice(id, SliceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ws := strings.Join(out.Warnings, "\n"); !strings.Contains(ws, `"gone"`) || !strings.Contains(ws, "leaves it out") {
		t.Errorf("warnings %q", out.Warnings)
	}
	// A failure names the cause, a crash and another plate do not.
	id = e.newProject(t, "Fails", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 65, 60, 0)
	e.exec.fn = func(slicer.ExecSpec) (slicer.ExecResult, error) { return slicer.ExecResult{ExitCode: -101}, nil }
	_, err = e.st.Slice(id, SliceOptions{})
	if ae := wantCode(t, err, CodeSlicerError); !strings.Contains(ae.Hint, `"a" and "b"`) || !strings.Contains(ae.Hint, "check_project") {
		t.Errorf("hint %q", ae.Hint)
	}
	e.exec.fn = func(slicer.ExecSpec) (slicer.ExecResult, error) { return slicer.ExecResult{ExitCode: -1073741819}, nil }
	_, err = e.st.Slice(id, SliceOptions{})
	if ae := wantCode(t, err, CodeSlicerError); strings.Contains(ae.Hint, "Found in the project") {
		t.Errorf("hint of a crash %q", ae.Hint)
	}
	ws := []Warning{{Code: "floating", Plate: 1, Message: "one"}, {Code: "floating", Plate: 2, Message: "two"}, {Code: "no_settings", Message: "all"}}
	if got := findingsFor(ws, []int{2}, Warning.Problem); strings.Join(got, ",") != "two,all" {
		t.Errorf("findings of plate 2: %q", got)
	}
}

// Every warning of a project is put in one of the two groups on purpose.
func TestEveryWarningIsAProblemOrANote(t *testing.T) {
	notes := map[string]bool{
		"layer_height_profile": true, "prime_tower": true, "stale_slice": true, "painted": true, "other_printer": true, "newer_file": true,
		"missing_preset": true, "incompatible_presets": true, // the project file holds the settings: it slices
		"above_bed": true, "below_bed": true, "tower_near": true, "action_between_layers": true, "empty_plate": true, "not_printable": true, "overlap_not_checked": true, "packed_without_room": true,
	}
	codeRE := regexp.MustCompile(`(?:\badd\(|\baddAt\([^"]*|Code: |c, text = )"([a-z0-9_]+)"`)
	seen := map[string]bool{}
	for _, file := range []string{"state.go", "check.go"} {
		src, err := os.ReadFile(filepath.Clean(file))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range codeRE.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
			if problemCodes[m[1]] == notes[m[1]] {
				t.Errorf("%s: %s must be in problemCodes or in the notes of this test", file, m[1])
			}
		}
	}
	for code := range problemCodes {
		if !seen[code] {
			t.Errorf("no warning has the code %s", code)
		}
	}
}

func TestCheckLeavesOutWhatIsNotPrinted(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Off", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 65, 60, 3)
	e.edit(t, id, func(h *handle) { h.p.Items[1].Printable = false })
	res := check(t, e, id)
	if len(res.Problems) != 0 {
		t.Errorf("an object that is switched off: %+v", res.Problems)
	}
	wantFinding(t, res.Notes, "not_printable", "b")
	// By object neither the clearance nor the lost actions count it.
	e.set(t, id, "", "", map[string]any{"print_sequence": "by object"})
	if _, err := e.st.SetLayerActions(id, 1, []LayerAction{{Layer: 5, Kind: ActionPause}}); err != nil {
		t.Fatal(err)
	}
	if res = check(t, e, id); len(res.Problems) != 0 {
		t.Errorf("by object with one object that prints: %+v", res.Problems)
	}
	e.edit(t, id, func(h *handle) { h.p.Items[0].Printable = false })
	wantFinding(t, check(t, e, id).Problems, "nothing_printable", "-50")

	// An object that no plate lists: printed where it stands on a bed, else not.
	id = e.newProject(t, "Loose", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 160, 60, 0)
	loose := func(x float64) *CheckResult {
		e.edit(t, id, func(h *handle) {
			h.p.Plates[0].Instances = h.p.Plates[0].Instances[:1]
			h.p.Items[1].Transform[9] = x
		})
		return check(t, e, id)
	}
	if res = loose(160); len(res.Problems) != 0 {
		t.Errorf("on the bed: %+v", res.Problems)
	}
	wantFinding(t, loose(65).Problems, "objects_overlap", `"a" and "b"`)
	wantFinding(t, loose(-300).Problems, "outside_bed", `"b"`, "on no plate")
}

func TestCheckOfNegativePartsAndPartFilaments(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Pocket", onePLA()).ID
	e.putBox(t, id, "tray", [3]float64{60, 60, 10}, 100, 100, 0, 1)
	e.put(t, id, "in", 100, 100, 0)
	wantFinding(t, check(t, e, id).Problems, "objects_overlap")
	if _, err := e.st.AddModifier(id, ModifierRequest{Object: "tray", Subtype: threemf.SubtypeNegative, Shape: "box", Size: [3]float64{30, 30, 20}}); err != nil {
		t.Fatal(err)
	}
	if res := check(t, e, id); len(res.Problems) != 0 {
		t.Errorf("an object in a pocket: %+v", res.Problems)
	}

	// Every part prints with filament 2, so the object's own filament 1 is not loaded.
	id = e.newProject(t, "Parts").ID
	e.putBox(t, id, "a", [3]float64{20, 20, 10}, 60, 60, 0, 1)
	e.putBox(t, id, "b", [3]float64{20, 20, 10}, 100, 60, 0, 1)
	if _, err := e.st.GroupObjects(id, GroupRequest{Objects: []string{"a", "b"}, Name: "g"}); err != nil {
		t.Fatal(err)
	}
	used := func(slots ...string) []int {
		var out []int
		e.edit(t, id, func(h *handle) {
			o := h.p.Objects[0]
			for i, s := range slots {
				if err := h.p.SetPartOverride(o.ID, o.Parts[i].ID, "extruder", s); err != nil {
					t.Fatal(err)
				}
			}
			out, _ = h.plateExtruders(1)
		})
		return out
	}
	if got := used("2", "2"); len(got) != 1 || got[0] != 2 {
		t.Errorf("both parts use filament 2: %v", got)
	}
	// A modifier that names no filament brings the object's own one back.
	if _, err := e.st.AddModifier(id, ModifierRequest{Object: "g", Shape: "box", Size: [3]float64{5, 5, 5}, Settings: map[string]any{"wall_loops": 4}}); err != nil {
		t.Fatal(err)
	}
	if got := used("2", "2"); len(got) != 2 {
		t.Errorf("with a modifier: %v", got)
	}
	if got := used("1", "2"); len(got) != 2 {
		t.Errorf("one part each: %v", got)
	}
}

func TestCheckPutsCopiesTogetherAndIgnoresSmallGaps(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Copies", onePLA()).ID
	for i, name := range []string{"a", "b", "c"} {
		e.put(t, id, name, 40+40*float64(i), 60, 3)
	}
	res := check(t, e, id)
	if len(res.Problems) != 1 || !strings.Contains(res.Problems[0].Message, "3 objects (") {
		t.Errorf("three objects in the air are one finding: %+v", res.Problems)
	}
	// The first cut is at half the first layer, so a gap below that is not seen.
	id = e.newProject(t, "Gap", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0.08)
	if res = check(t, e, id); len(res.Problems) != 0 {
		t.Errorf("a gap of 0.08 mm: %+v", res.Problems)
	}
}

func TestFindingsFollowTheOverridesOfARun(t *testing.T) {
	e := newEnv(t)
	id := e.newProject(t, "Run", onePLA()).ID
	e.put(t, id, "a", 60, 60, 0)
	e.put(t, id, "b", 160, 60, 3)
	warned := func(over map[string]any) bool {
		out, err := e.st.Slice(id, SliceOptions{Overrides: over})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(out.Warnings, "\n"), "nothing under the first layer")
	}
	if !warned(nil) {
		t.Error("an object in the air is named after the slice")
	}
	if warned(map[string]any{"enable_support": true}) {
		t.Error("this run printed supports")
	}
	if messageOf(check(t, e, id).Problems, "floating") == "" {
		t.Error("an override does not change the project")
	}
}

package projects

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
)

func secondPlate(t *testing.T, e *testEnv, id string) {
	t.Helper()
	if _, err := e.st.ManagePlates(id, PlatesRequest{Action: PlateAdd}); err != nil {
		t.Fatal(err)
	}
}

// The excluded area of the bed stays free.
func TestPackExclude(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "X")
	e.set(t, info.ID, "", "", map[string]any{"bed_exclude_area": []any{"100x100", "120x100", "120x120", "100x120"}})
	e.pile(t, info.ID, "ell", ellMesh(80, 60, 15, 3), 10, AddModelRequest{})
	if _, err := e.st.AutoPlace(info.ID, 1, false, true); err != nil {
		t.Fatal(err)
	}
	fs, _ := flatsOn(t, e, info.ID, 1)
	for i, f := range fs {
		if f.box.overlaps(rect{100, 100, 120, 120}) {
			t.Errorf("%d in excluded area", i)
		}
	}
}

// An object that stays and has supports of its own keeps its box free.
func TestPackFixedBoxed(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "F")
	a := e.addMesh(t, info.ID, "frame", ringMesh(119, 100, 3, 64), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)}).Added[0]
	e.set(t, info.ID, "object", a.Name, map[string]any{"enable_support": true})
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "b", mesh.Box(60, 30, 3)), Plate: 1})
	wantCode(t, err, CodeConflict)
}

// Settings the new objects are about to get count.
func TestPackAddOverrides(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "O")
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "ell", ellMesh(80, 60, 15, 3)), Copies: 12, Plate: 1, Overrides: map[string]any{"enable_support": true}})
	wantCode(t, err, CodeConflict)
}

// The same mesh in two rotations is two kinds of part.
func TestPackKinds(t *testing.T) {
	bar := mesh.Box(150, 12, 3)
	var ps []part
	for i := 0; i < 20; i++ {
		ps = append(ps, part{m: bar, l: turned(mesh.Identity(), float64(i%2)*90)})
	}
	spots, ok := newPacker(rect{10, 10, 340, 340}, 5).pack(ps, true)
	if !ok {
		t.Fatal("no fit")
	}
	var fs []flat
	for i, s := range spots {
		fs = append(fs, flatOf(ps[i].m, s.apply(ps[i].l)))
	}
	wantApart(t, fs, 350)
}

// Moving to another plate: supports, no turn, and the box place first.
func TestPackMoveBoxed(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "M")
	secondPlate(t, e, info.ID)
	e.addMesh(t, info.ID, "c", mesh.Box(40, 40, 3), AddModelRequest{Plate: 2, X: ptr(130.0), Y: ptr(130.0)})
	a := e.addMesh(t, info.ID, "frame", ringMesh(119, 100, 3, 64), AddModelRequest{Plate: 1}).Added[0]
	e.set(t, info.ID, "object", a.Name, map[string]any{"enable_support": true})
	_, err := e.st.UpdateObject(info.ID, UpdateObjectRequest{Object: a.Name, Plate: ptr(2)})
	wantCode(t, err, CodeConflict)
}

func TestPackMoveNoTurn(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "T")
	secondPlate(t, e, info.ID)
	e.addMesh(t, info.ID, "c", mesh.Box(200, 239, 3), AddModelRequest{Plate: 2, X: ptr(110.0), Y: ptr(130.0)})
	a := e.addMesh(t, info.ID, "bar", mesh.Box(200, 12, 3), AddModelRequest{Plate: 1}).Added[0]
	_, err := e.st.UpdateObject(info.ID, UpdateObjectRequest{Object: a.Name, Plate: ptr(2)})
	wantCode(t, err, CodeConflict)
}

func TestPackMoveBoxFirst(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "B")
	secondPlate(t, e, info.ID)
	a := e.addMesh(t, info.ID, "c", mesh.Box(20, 20, 3), AddModelRequest{Plate: 1}).Added[0]
	was, _ := flatsOn(t, e, info.ID, 1)
	if _, err := e.st.UpdateObject(info.ID, UpdateObjectRequest{Object: a.Name, Plate: ptr(2)}); err != nil {
		t.Fatal(err)
	}
	now, _ := flatsOn(t, e, info.ID, 2)
	if math.Abs(was[0].box.x0-now[0].box.x0) > 1e-3 {
		t.Errorf("%v %v", was[0].box, now[0].box)
	}
}

// Outlines that overlap a little are not apart, whichever way the cells lie.
func TestPackApart(t *testing.T) {
	a, _ := outlineOf(mesh.Box(10, 10, 1), mesh.Identity(), closed, 99, 99)
	for _, d := range [][2]float64{{9.8, 0}, {-9.8, 0}, {0, 9.8}, {0, -9.8}, {9.8, 9.8}, {-9.8, 9.8}} {
		if apart(a, a, 0, 0, d[0], d[1]) {
			t.Errorf("%v overlaps by 0.2 mm", d)
		}
	}
}

// The search and the outlines have a limit that is counted, so a hopeless plate
// ends the same way on every computer.
func TestPackWorkLimit(t *testing.T) {
	pk := newPacker(rect{10, 10, 340, 340}, 5)
	pk.limit = 100_000
	if _, ok := pk.pack(partsOf(blobs(70)), true); ok || pk.work <= pk.limit || pk.work > pk.limit+10_000 {
		t.Errorf("fits %v, work %d", ok, pk.work)
	}
	// 16 of the L need turns, which the limit on outlines leaves out.
	ells := partsOf(times(16, ellMesh(80, 60, 15, 3)))
	pk = newPacker(rect{10, 10, 250, 250}, 5)
	pk.shapes.limit = 1
	if _, ok := pk.pack(ells, true); ok || len(pk.shapes.kinds[0].shapes) != 1 {
		t.Errorf("fits %v with %d outlines", ok, len(pk.shapes.kinds[0].shapes))
	}
}

// Parts larger together than the bed are not turned at all.
func TestPackStopsWhenTheAreaIsTooLarge(t *testing.T) {
	pk := newPacker(rect{10, 10, 250, 250}, 5)
	if _, ok := pk.pack(partsOf(blobs(80)), true); ok || pk.work != 0 {
		t.Errorf("fits %v, work %d", ok, pk.work)
	}
	for _, k := range pk.shapes.kinds {
		if len(k.shapes) != 1 {
			t.Fatalf("%d outlines", len(k.shapes))
		}
		// The bound is below the real area, the outline above it.
		var real float64
		for _, tri := range flatOf(k.m, k.l).tris {
			real += math.Abs(side(tri[0], tri[1], tri[2])) / 4 // top and bottom
		}
		if s := k.shapes[0]; float64(s.core)*outlineCell*outlineCell > real || float64(s.area)*outlineCell*outlineCell < real {
			t.Errorf("core %d, area %d cells, really %.1f mm2", s.core, s.area, real)
		}
	}
}

// A mask of several words: the bound counts the inner cells also at their borders.
func TestMaskCore(t *testing.T) {
	m := newMask(200, 5)
	m.fillRect(rect{0, 0, 200, 5})
	if n := m.core(); n != 198*3 {
		t.Errorf("%d", n)
	}
}

// Full plates leave their share of the work to the one with room.
func TestAddModelPacksOnTheFreePlateAfterFullOnes(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Full")
	for i := 1; i < 14; i++ {
		e.addMesh(t, info.ID, fmt.Sprintf("full_%d", i), mesh.Box(238, 238, 3), AddModelRequest{Plate: i, X: ptr(130.0), Y: ptr(130.0)})
		secondPlate(t, e, info.ID)
	}
	if res := e.addMesh(t, info.ID, "ell", ellMesh(80, 60, 15, 3), AddModelRequest{Copies: 16}); len(res.Added) != 16 {
		t.Fatalf("%d added", len(res.Added))
	}
	fs, _ := flatsOn(t, e, info.ID, 14)
	if len(fs) != 16 {
		t.Fatalf("%d on the free plate", len(fs))
	}
	wantApart(t, fs, 260)
}

// What does not fit is counted, and the way out is named.
func TestPackRefusalsSayHowManyFit(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Refused")
	path := saveMesh(t, "ell", ellMesh(80, 60, 15, 3))
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: path, Copies: 20, Plate: 1})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "the 20 objects do not all fit on plate 1") || !strings.Contains(ae.Message, "room for 16 of them") || strings.Contains(ae.Hint, "rotation") {
		t.Errorf("%v", ae)
	}
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: path, Copies: 16, Plate: 1, KeepRotation: true})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Hint, "leave rotation out") {
		t.Errorf("%v", ae)
	}
	e.pile(t, info.ID, "ell", ellMesh(80, 60, 15, 3), 20, AddModelRequest{})
	_, err = e.st.AutoPlace(info.ID, 1, false, true)
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "cannot arrange plate 1: its 20 objects do not all fit") {
		t.Errorf("%v", ae)
	}
	e.set(t, info.ID, "", "", map[string]any{"print_sequence": "by object"})
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: path, Copies: 16, Plate: 1, KeepRotation: true})
	if ae := wantCode(t, err, CodeConflict); strings.Contains(ae.Hint, "rotation") {
		t.Errorf("%v", ae)
	}
}

// Supports that are switched on after the packing are noticed.
func TestCheckFindsSupportsOnAPackedPlate(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Later")
	e.addMesh(t, info.ID, "frame", ringMesh(50, 43, 3, 48), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	e.addMesh(t, info.ID, "disc", mesh.Cylinder(35, 3), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	e.addMesh(t, info.ID, "far", mesh.Cylinder(20, 3), AddModelRequest{X: ptr(220.0), Y: ptr(220.0)})
	has := func() bool {
		got, err := e.st.GetProject(info.ID)
		if err != nil {
			t.Fatal(err)
		}
		return hasWarning(got, "packed_without_room")
	}
	if has() {
		t.Error("found without supports")
	}
	e.set(t, info.ID, "object", "far", map[string]any{"enable_support": true})
	if has() {
		t.Error("found for an object that stands alone")
	}
	for _, v := range []map[string]any{{"enable_support": true}, {"enforce_support_layers": 3}} {
		e.set(t, info.ID, "object", "disc", v)
		if !has() {
			t.Errorf("not found with %v", v)
		}
		for k := range v {
			e.set(t, info.ID, "object", "disc", map[string]any{k: 0})
		}
	}
	// Boxes that meet are not enough: these bars are 89 mm apart.
	far := e.newProject(t, "Diagonal")
	for i, at := range []float64{90, 160} {
		e.addMesh(t, far.ID, fmt.Sprintf("bar_%d", i), mesh.Box(150, 10, 3), AddModelRequest{X: ptr(at), Y: ptr(at), Rotation: [3]float64{0, 0, 135}})
	}
	e.set(t, far.ID, "", "", map[string]any{"enable_support": true})
	if got, _ := e.st.GetProject(far.ID); hasWarning(got, "packed_without_room") {
		t.Error("found for objects that are far apart")
	}
	// The run that switches them on hears of it.
	out, err := e.st.Slice(info.ID, SliceOptions{Overrides: map[string]any{"enable_support": true}})
	if err != nil || !strings.Contains(strings.Join(out.Warnings, "\n"), "need that room") {
		t.Errorf("%v, %v", out, err)
	}
}

// A slice that fails after arrange says that the arrangement stays.
func TestFailedSliceSaysTheArrangementStays(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Fails")
	e.pile(t, info.ID, "ell", ellMesh(80, 60, 15, 3), 16, AddModelRequest{})
	e.exec.fn = func(slicer.ExecSpec) (slicer.ExecResult, error) { return slicer.ExecResult{ExitCode: -17}, nil }
	_, err := e.st.Slice(info.ID, SliceOptions{Arrange: true})
	ae := wantCode(t, err, CodeSlicerError)
	for _, want := range []string{"are saved in the project", "turned about Z", "undo_change"} {
		if !strings.Contains(ae.Hint, want) {
			t.Errorf("no %q in %q", want, ae.Hint)
		}
	}
	// A job tells the same, and so does its error without an end record.
	out, err := e.st.Slice(info.ID, SliceOptions{Arrange: true, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	<-e.st.cfg.Jobs.Get(out.JobID).Done()
	if st, err := e.st.SliceStatus(out.JobID); err != nil || st.Error == nil || strings.Contains(st.Error.Hint, "saved in the project") {
		t.Errorf("nothing moved the second time: %+v, %v", st, err)
	}
	e.st.hints()["slice-0badbeef"] = crashCtx{moved: []ObjectMove{{Name: "a", Turned: 90}}}
	if ae := e.st.failedJobError("slice-0badbeef", slicer.Result{}); !strings.Contains(ae.Hint, `"a" by 90 degrees`) {
		t.Errorf("%q", ae.Hint)
	}
	// Without arrange there is nothing to tell.
	_, err = e.st.Slice(info.ID, SliceOptions{})
	if ae := wantCode(t, err, CodeSlicerError); strings.Contains(ae.Hint, "saved in the project") {
		t.Errorf("%q", ae.Hint)
	}
}

// A support enforcer counts as supports.
func TestPackEnforcer(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "E")
	a := e.addMesh(t, info.ID, "frame", ringMesh(119, 100, 3, 64), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)}).Added[0]
	if _, err := e.st.AddModifier(info.ID, ModifierRequest{Object: a.Name, Subtype: "support_enforcer", Shape: ShapeBox, Size: [3]float64{5, 5, 5}}); err != nil {
		t.Fatal(err)
	}
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "b", mesh.Box(60, 30, 3)), Plate: 1})
	wantCode(t, err, CodeConflict)
}

// A comparison arranges a copy, so its errors do not speak of the project.
func TestCompareErrorDoesNotSpeakOfSavedPositions(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Copy")
	e.pile(t, info.ID, "c", mesh.Box(20, 20, 3), 2, AddModelRequest{})
	calls := 0
	e.exec.fn = func(spec slicer.ExecSpec) (slicer.ExecResult, error) {
		if calls++; calls == 1 { // the current project
			return (&fakeExec{}).Run(context.Background(), spec)
		}
		return slicer.ExecResult{ExitCode: -17}, nil
	}
	out, err := e.st.Compare(info.ID, CompareRequest{Plate: 1, Variants: []CompareVariant{{Name: "packed", Arrange: true}}, Wait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if r := out.Result.Rows[1]; r.Error == nil || strings.Contains(r.Error.Hint, "undo_change") {
		t.Errorf("%+v", r.Error)
	}
}

// The slice that never starts tells of the arrangement too.
func TestSnapshotErrorSaysTheArrangementStays(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Snapshot")
	e.pile(t, info.ID, "c", mesh.Box(20, 20, 3), 2, AddModelRequest{})
	if err := os.MkdirAll(filepath.Join(e.st.dir(info.ID), outDirName, snapshotFile, "in the way"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := e.st.Slice(info.ID, SliceOptions{Arrange: true})
	if ae := wantCode(t, err, CodeInternal); !strings.Contains(ae.Hint, "undo_change") {
		t.Errorf("%v", ae)
	}
}

// Turned objects are named also when the last ones land on a plate printed by
// object.
func TestAddModelOverMixedPlatesNamesTheTurned(t *testing.T) {
	src := newEnv(t)
	from := src.newProject(t, "From")
	src.pile(t, from.ID, "ell", ellMesh(80, 60, 15, 3), 16, AddModelRequest{})
	src.pile(t, from.ID, "sq", mesh.Box(60, 50, 3), 3, AddModelRequest{})
	path := filepath.Join(t.TempDir(), "from.3mf")
	if _, err := src.st.Export(from.ID, path, false); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	info := e.newProject(t, "Mixed")
	secondPlate(t, e, info.ID)
	e.set(t, info.ID, "plate", "2", map[string]any{"print_sequence": "by object"})
	e.addMesh(t, info.ID, "block", mesh.Box(238, 160, 3), AddModelRequest{Plate: 2, X: ptr(130.0), Y: ptr(91.0)})
	res, err := e.st.AddModel(info.ID, AddModelRequest{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := flatsOn(t, e, info.ID, 2); len(on) < 2 {
		t.Fatal("nothing came to plate 2")
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "turned about Z") {
		t.Errorf("%v", res.Warnings)
	}
}

// By object, objects after the first without a place still get one, and the
// count is right.
func TestAddModelByObjectGoesOnAfterAMisfit(t *testing.T) {
	src := newEnv(t)
	from := src.newProject(t, "From")
	src.addMesh(t, from.ID, "small_a", mesh.Box(20, 20, 3), AddModelRequest{X: ptr(30.0), Y: ptr(30.0)})
	src.addMesh(t, from.ID, "wide", mesh.Box(230, 230, 3), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	src.addMesh(t, from.ID, "small_b", mesh.Box(21, 21, 3), AddModelRequest{X: ptr(90.0), Y: ptr(90.0)})
	path := t.TempDir() + "/from.3mf"
	if _, err := src.st.Export(from.ID, path, false); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	info := e.newProject(t, "To")
	e.set(t, info.ID, "", "", map[string]any{"print_sequence": "by object"})
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: path})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "room for 2 of them") {
		t.Errorf("%v", ae)
	}
}

// One object larger than the bed is named.
func TestRefusalNamesTheObjectThatIsTooLarge(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Huge")
	e.pile(t, info.ID, "small", mesh.Box(20, 20, 3), 3, AddModelRequest{})
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "huge", mesh.Box(300, 300, 3)), Copies: 2})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "huge_1 (300.0 x 300.0 mm) does not fit") {
		t.Errorf("%v", ae)
	}
	// Only a plate printed by layer turns it.
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "bar", mesh.Box(300, 6, 3)), Copies: 90})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "do not all fit") {
		t.Errorf("%v", ae)
	}
	e.set(t, info.ID, "", "", map[string]any{"print_sequence": "by object"})
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "bar", mesh.Box(300, 6, 3)), Copies: 2})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "bar_1 (300.0 x 6.0 mm) does not fit") {
		t.Errorf("%v", ae)
	}
	e.set(t, info.ID, "", "", map[string]any{"print_sequence": "by layer"})
	e.pile(t, info.ID, "huge", mesh.Box(300, 300, 3), 1, AddModelRequest{})
	_, err = e.st.AutoPlace(info.ID, 1, false, true)
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, `"huge_1" (300.0 x 300.0 mm) does not fit`) {
		t.Errorf("%v", ae)
	}
}

// A part whose box is free nowhere is still placed by its outline.
func TestPackGoesOnAfterTheBoxRule(t *testing.T) {
	pk := newPacker(rect{10, 10, 250, 250}, 5)
	pk.block([]part{{m: mesh.Box(180, 180, 3), l: mesh.Translate(160, 160, 0)}})
	if _, placed := pk.packMost(partsOf([]*mesh.Mesh{ellMesh(240, 240, 50, 3)}), 0, false); len(placed) != 1 || !placed[0] {
		t.Errorf("%v", placed)
	}
}

// Shapes shared with a fuller plate turn nothing that fits unturned, and cost
// nothing the second time.
func TestSharedShapesStartAtTheFirstTurnAgain(t *testing.T) {
	bar := mesh.Box(12, 150, 3)
	full := newPacker(rect{10, 10, 340, 340}, 5)
	if _, ok := full.pack(partsOf(times(41, bar)), true); ok {
		t.Fatal("41 fit")
	}
	next := newPacker(full.usable, 5)
	next.shapes = full.shapes
	spots, ok := next.pack(partsOf(times(5, bar)), true)
	if !ok {
		t.Fatal("5 do not fit")
	}
	for _, s := range spots {
		if s.turn != 0 {
			t.Fatalf("turned %g", s.turn)
		}
	}
	next = newPacker(full.usable, 5)
	next.shapes = full.shapes
	next.shapes.limit = 1
	if _, ok := next.pack(partsOf(times(40, bar)), true); !ok {
		t.Error("the shapes that are there were not used")
	}
}

// A packed plate stays as it is when it is arranged again, until something is in
// the way.
func TestArrangeKeepsAPackedPlate(t *testing.T) {
	for name, m := range map[string]*mesh.Mesh{"ell": ellMesh(80, 60, 15, 3), "blob": blobMesh(3, 25, 3)} {
		e := newEnv(t)
		info := e.newProject(t, name)
		e.pile(t, info.ID, name, m, map[string]int{"ell": 16, "blob": 30}[name], AddModelRequest{})
		arrange := func() []flat {
			if _, err := e.st.AutoPlace(info.ID, 1, false, true); err != nil {
				t.Fatal(err)
			}
			fs, _ := flatsOn(t, e, info.ID, 1)
			wantApart(t, fs, 260)
			return fs
		}
		first := arrange()
		if !reflect.DeepEqual(first, arrange()) {
			t.Errorf("%s: another layout the second time", name)
		}
		// One of them 3 mm to the side is too close to another one or the edge.
		at := first[4].box
		if _, err := e.st.UpdateObject(info.ID, UpdateObjectRequest{Object: name + "_5", X: ptr((at.x0+at.x1)/2 - 3), Y: ptr((at.y0 + at.y1) / 2)}); err != nil {
			t.Fatal(err)
		}
		arrange()
	}
	// Outside the margin, too close, or on the space that is kept free.
	box := mesh.Box(20, 20, 3)
	pk := newPacker(rect{10, 10, 250, 250}, 5)
	pk.keep = []rect{{100, 100, 120, 120}}
	for _, tc := range []struct {
		x, y float64
		want bool
	}{{45, 20, true}, {45.2, 20.1, true}, {44.4, 20, false}, {20, 44.9, false}, {245, 20, false}, {95, 95, false}} {
		if got := pk.keeps([]part{{m: box, l: mesh.Translate(20, 20, 0)}, {m: box, l: mesh.Translate(tc.x, tc.y, 0)}}); got != tc.want {
			t.Errorf("%g, %g: %v", tc.x, tc.y, got)
		}
	}
}

// Copies of a STEP file keep their parts, in place, when they are packed and turned.
func TestAddModelPacksSTEPWithItsParts(t *testing.T) {
	e := newEnv(t)
	e.st.cfg.ConvertSTEP = stepParts(
		stepconv.Part{Name: "foot", Mesh: mesh.Box(80, 15, 3).Transformed(mesh.Translate(140, 7.5, 1.5))},
		stepconv.Part{Name: "leg", Mesh: mesh.Box(15, 45, 3).Transformed(mesh.Translate(107.5, 37.5, 1.5))},
	)
	info := e.newProject(t, "STEP")
	res, err := e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "ell.step"), Copies: 16})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "turned about Z") {
		t.Errorf("%v", res.Warnings)
	}
	for _, o := range res.Added {
		if len(o.Parts) != 2 || o.Parts[0].Name != "foot" || o.Parts[1].Name != "leg" {
			t.Fatalf("%s: parts %+v", o.Name, o.Parts)
		}
	}
	fs, _ := flatsOn(t, e, info.ID, 1)
	wantApart(t, fs, 260)
	for i, f := range fs {
		if w, d := f.box.x1-f.box.x0, f.box.y1-f.box.y0; math.Abs(w+d-140) > 1e-2 || math.Abs(w-d) < 19 {
			t.Errorf("object %d is %.2f x %.2f mm", i, w, d)
		}
	}
}

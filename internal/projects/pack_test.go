package projects

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
)

// flat is a placed mesh seen from above: its triangles and its box.
type flat struct {
	tris [][3][2]float64
	box  rect
}

func flatOf(m *mesh.Mesh, t mesh.Matrix) flat {
	w := m.Transformed(t)
	b, _ := w.BBox()
	f := flat{box: footprint(b)}
	for _, tri := range w.Triangles {
		var p [3][2]float64
		for i, v := range tri {
			p[i] = [2]float64{float64(w.Vertices[v][0]), float64(w.Vertices[v][1])}
		}
		f.tris = append(f.tris, p)
	}
	return f
}

func pointSegment(p, a, b [2]float64) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t := 0.0
	if l := dx*dx + dy*dy; l > 0 {
		t = math.Max(0, math.Min(1, ((p[0]-a[0])*dx+(p[1]-a[1])*dy)/l))
	}
	return math.Hypot(p[0]-a[0]-t*dx, p[1]-a[1]-t*dy)
}

func side(a, b, p [2]float64) float64 {
	return (b[0]-a[0])*(p[1]-a[1]) - (b[1]-a[1])*(p[0]-a[0])
}

func inside(t [3][2]float64, p [2]float64) bool {
	a, b, c := side(t[0], t[1], p), side(t[1], t[2], p), side(t[2], t[0], p)
	return a > 0 && b > 0 && c > 0 || a < 0 && b < 0 && c < 0
}

// distance is the exact distance of two shapes in the plane, 0 when they meet.
// It shares nothing with the packing.
func (f flat) distance(o flat) float64 {
	best := math.Inf(1)
	for _, s := range f.tris {
		for _, t := range o.tris {
			if inside(s, t[0]) || inside(t, s[0]) {
				return 0
			}
			for i := 0; i < 3; i++ {
				a, b := s[i], s[(i+1)%3]
				for j := 0; j < 3; j++ {
					c, d := t[j], t[(j+1)%3]
					if side(a, b, c)*side(a, b, d) < 0 && side(c, d, a)*side(c, d, b) < 0 {
						return 0
					}
					best = min(best, pointSegment(a, c, d), pointSegment(b, c, d), pointSegment(c, a, b), pointSegment(d, a, b))
				}
			}
		}
	}
	return best
}

func flatsOn(t *testing.T, e *testEnv, id string, plate int) (out []flat, names []string) {
	t.Helper()
	if err := e.st.read(id, func(h *handle) error {
		for _, p := range h.plateInstances(plate) {
			out, names = append(out, flatOf(p.m, p.transform)), append(names, p.name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out, names
}

// wantApart checks the real distances on a plate: the gap between all outlines
// and the margin to the bed edge.
func wantApart(t *testing.T, fs []flat, bed float64) {
	t.Helper()
	usable := rect{PlacementMargin, PlacementMargin, bed - PlacementMargin, bed - PlacementMargin}.inflate(1e-3)
	for i, f := range fs {
		if !usable.contains(f.box) {
			t.Fatalf("object %d is outside the margin: %+v", i, f.box)
		}
		for j := i + 1; j < len(fs); j++ {
			if rectDistance(f.box, fs[j].box) >= PlacementGap {
				continue
			}
			if d := f.distance(fs[j]); d < PlacementGap-1e-3 {
				t.Fatalf("objects %d and %d are %.4f mm apart", i, j, d)
			}
		}
	}
}

func times(n int, m ...*mesh.Mesh) []*mesh.Mesh {
	var out []*mesh.Mesh
	for i := 0; i < n; i++ {
		out = append(out, m[i%len(m)])
	}
	return out
}

func blobs(n int) []*mesh.Mesh {
	var out []*mesh.Mesh
	for i := 0; i < n; i++ {
		out = append(out, blobMesh(i, 25, 3))
	}
	return out
}

func partsOf(ms []*mesh.Mesh) []part {
	var out []part
	for _, m := range ms {
		out = append(out, part{m: m, l: mesh.Identity()})
	}
	return out
}

func setBed(t *testing.T, e *testEnv, id string, side int) {
	t.Helper()
	if err := e.st.write(id, func(h *handle) error {
		h.p.Settings.SetList("printable_area", "0x0", fmt.Sprintf("%dx0", side), fmt.Sprintf("%dx%d", side, side), fmt.Sprintf("0x%d", side))
		h.changed = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// boxesHold is how many parts of a list the box packing holds.
func boxesHold(t *testing.T, bed int, ms []*mesh.Mesh) int {
	e := newEnv(t)
	info := e.newProject(t, "Boxes")
	setBed(t, e, info.ID, bed)
	n := 0
	if err := e.st.read(info.ID, func(h *handle) error {
		for k := 1; k <= len(ms); k++ {
			var on []placed
			for _, m := range ms[:k] {
				on = append(on, placed{m: m, transform: mesh.Identity()})
			}
			if _, err := h.arrangeBoxes(1, on); err != nil {
				break
			}
			n = k
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// The number of parts on a plate, with the exact distances checked: before is
// what the box packing holds, now what the outline packing holds.
func TestOutlinePackingHoldsMore(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bed         int
		of          []*mesh.Mesh
		before, now int
	}{
		{"rectangle 60x40", 260, times(18, mesh.Box(60, 40, 3)), 15, 18},
		{"L 80x60", 260, times(16, ellMesh(80, 60, 15, 3)), 3, 16},
		{"L 80x60", 350, times(30, ellMesh(80, 60, 15, 3)), 15, 30},
		{"ring 80/60", 350, times(13, ringMesh(40, 30, 3, 48)), 9, 13},
		{"bar 150x12", 350, times(40, mesh.Box(150, 12, 3)), 19, 40},
		{"bar 400x12", 350, times(3, mesh.Box(400, 12, 3)), 0, 3},
		{"triangle 70x60", 350, times(36, triangleMesh(70, 60, 3)), 15, 36},
		{"one irregular part", 350, times(60, blobMesh(3, 25, 3)), 49, 60},
		{"irregular parts, all different", 260, blobs(29), 15, 29},
		{"irregular parts, all different", 350, blobs(54), 36, 54},
		{"ring 100/86 and disc 40", 350, times(18, ringMesh(50, 43, 3, 48), mesh.Cylinder(20, 3)), 14, 18},
		{"ring 100/86 and disc 40", 260, times(8, ringMesh(50, 43, 3, 48), mesh.Cylinder(20, 3)), 2, 8},
	} {
		t.Run(fmt.Sprintf("%s on %d", tc.name, tc.bed), func(t *testing.T) {
			t.Parallel()
			if n := boxesHold(t, tc.bed, tc.of); n != tc.before {
				t.Errorf("the box packing holds %d, was %d", n, tc.before)
			}
			parts := partsOf(tc.of[:tc.now])
			pk := newPacker(rect{10, 10, float64(tc.bed) - 10, float64(tc.bed) - 10}, PlacementGap)
			spots, ok := pk.pack(parts, true)
			if !ok {
				t.Fatalf("%d do not fit", tc.now)
			}
			var fs []flat
			for i, s := range spots {
				fs = append(fs, flatOf(parts[i].m, s.apply(parts[i].l)))
			}
			wantApart(t, fs, float64(tc.bed))
			again, _ := newPacker(pk.usable, PlacementGap).pack(partsOf(tc.of[:tc.now]), true)
			if !reflect.DeepEqual(spots, again) {
				t.Error("a second run gives another result")
			}
		})
	}
}

// The outline covers every point of the mesh, also of small and slanted triangles.
func TestOutlineCoversTheMesh(t *testing.T) {
	for i, m := range append(blobs(6), mesh.Sphere(7), ellMesh(20, 13, 0.3, 1), ringMesh(9, 8.9, 1, 50)) {
		for _, a := range []float64{0, 90, 33} {
			tr := turned(mesh.Translate(0.17, 0.31, 0), a)
			o, ok := outlineOf(m, linear(tr), closed, 1e3, 1e3)
			if !ok {
				t.Fatal("no outline")
			}
			for _, tri := range flatOf(m, linear(tr)).tris {
				for k := 0; k < 60; k++ {
					u, v := float64(k%10)/9, float64(k/10)/5
					if u+v > 1 {
						u, v = 1-u, 1-v
					}
					x := (tri[0][0] + u*(tri[1][0]-tri[0][0]) + v*(tri[2][0]-tri[0][0]) - o.x0) / outlineCell
					y := (tri[0][1] + u*(tri[1][1]-tri[0][1]) + v*(tri[2][1]-tri[0][1]) - o.y0) / outlineCell
					near := false // a point on a border counts for either cell
					for _, d := range [][2]float64{{1e-3, 1e-3}, {-1e-3, 1e-3}, {1e-3, -1e-3}, {-1e-3, -1e-3}} {
						one := newMask(1, 1)
						one.fill(0, 0, 0)
						near = near || o.mask.hits(one, int(math.Floor(x+d[0])), int(math.Floor(y+d[1])))
					}
					if !near {
						t.Fatalf("mesh %d turned %g: %g, %g is not covered", i, a, x, y)
					}
				}
			}
		}
	}
}

func TestMaskRowsAndGrowth(t *testing.T) {
	m := newMask(130, 3)
	m.fill(1, 62, 65)
	one := newMask(1, 1)
	one.fill(0, 0, 0)
	for x := -2; x < 140; x++ {
		if got, want := m.hits(one, x, 1), x >= 62 && x <= 65; got != want {
			t.Fatalf("cell %d: %v", x, got)
		}
	}
	wide := newMask(200, 1)
	wide.fill(0, 100, 150)
	for x := -200; x < 200; x++ { // cells 100+x to 150+x against 62 to 65
		if got, want := m.hits(wide, x, 1), 100+x <= 65 && 150+x >= 62; got != want {
			t.Fatalf("shift %d: %v", x, got)
		}
	}
	g := one.grown(5)
	r := gapCells(5)
	for y := -r; y <= r; y++ {
		for x := -r; x <= r; x++ {
			d := math.Hypot(float64(max(abs(float64(x))-1, 0)), float64(max(abs(float64(y))-1, 0))) * outlineCell
			if got := g.hits(one, x+r, y+r); got != (d < 5-1e-9) {
				t.Fatalf("cell %d, %d at %.2f mm: %v", x, y, d, got)
			}
		}
	}
}

func (e *testEnv) addMesh(t *testing.T, id, name string, m *mesh.Mesh, req AddModelRequest) *AddModelResult {
	t.Helper()
	req.Path, req.Name = saveMesh(t, name, m), name
	res, err := e.st.AddModel(id, req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// pile puts n copies in one place, for an arrange to sort out.
func (e *testEnv) pile(t *testing.T, id, name string, m *mesh.Mesh, n int, req AddModelRequest) {
	t.Helper()
	req.X, req.Y = ptr(130.0), ptr(130.0)
	for i := 0; i < n; i++ {
		e.addMesh(t, id, fmt.Sprintf("%s_%d", name, i+1), m, req)
	}
}

func TestArrangeTurnsOnlyWhereNeededAndSaysSo(t *testing.T) {
	ell := ellMesh(80, 60, 15, 3)
	for _, tc := range []struct {
		n     int
		turns bool
	}{{3, false}, {10, false}, {16, true}} {
		e := newEnv(t)
		info := e.newProject(t, "Ells")
		e.pile(t, info.ID, "ell", ell, tc.n, AddModelRequest{})
		before, _ := flatsOn(t, e, info.ID, 1)
		out, err := e.st.Slice(info.ID, SliceOptions{Arrange: true})
		if err != nil {
			t.Fatalf("%d: %v", tc.n, err)
		}
		fs, names := flatsOn(t, e, info.ID, 1)
		wantApart(t, fs, 260)
		reported := map[string]ObjectMove{}
		for _, m := range out.Last.Moved {
			reported[m.Name] = m
			if m.Rotated {
				t.Errorf("%s is reported as laid flat", m.Name)
			}
		}
		n := 0
		for i, f := range fs {
			m := reported[names[i]]
			if m.Turned != 0 {
				n++
			}
			// The shape is the old one turned by what the reply says: compare a corner
			// that is on no symmetry axis, from the centre of the box.
			rel := func(f flat) [2]float64 {
				p := f.tris[0][1]
				return [2]float64{p[0] - (f.box.x0+f.box.x1)/2, p[1] - (f.box.y0+f.box.y1)/2}
			}
			was, now := rel(before[i]), rel(f)
			s, c := math.Sincos(m.Turned * deg)
			if math.Hypot(was[0]*c-was[1]*s-now[0], was[0]*s+was[1]*c-now[1]) > 1e-2 {
				t.Errorf("%s: turned %g is not what happened (%v to %v)", names[i], m.Turned, was, now)
			}
		}
		if (n > 0) != tc.turns {
			t.Errorf("%d objects: %d turned", tc.n, n)
		}
		got, _ := e.st.GetProject(info.ID)
		if hasWarning(got, "objects_overlap") || hasWarning(got, "outside_bed") || hasWarning(got, "overlap_not_checked") {
			t.Errorf("%d objects: %+v", tc.n, got.Warnings)
		}
	}
}

// What fits as boxes comes out as it always did.
func TestArrangeKeepsTheBoxPackingWhenItFits(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Same")
	e.pile(t, info.ID, "tri", triangleMesh(70, 60, 3), 9, AddModelRequest{})
	if err := e.st.write(info.ID, func(h *handle) error {
		insts := h.plateInstances(1)
		want, err := h.arrangeBoxes(1, insts)
		if err != nil {
			return err
		}
		turns, err := h.autoPlace(1, false, true)
		if err != nil || len(turns) > 0 {
			t.Errorf("turns %v, %v", turns, err)
		}
		for i, p := range insts {
			if h.itemT(p.objectID, p.instanceID) != want[i] {
				t.Errorf("object %d is not where the box packing puts it", i)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOutlinePackingKeepsTheTowerFree(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Tower")
	if _, err := e.st.UpdateSettings(info.ID, SettingsRequest{Values: map[string]any{"enable_prime_tower": true, "prime_tower_brim_width": 7, "wipe_tower_x": []any{100}, "wipe_tower_y": []any{100}}}); err != nil {
		t.Fatal(err)
	}
	e.pile(t, info.ID, "one", ellMesh(80, 60, 15, 3), 6, AddModelRequest{})
	e.pile(t, info.ID, "two", ellMesh(80, 60, 15, 3), 5, AddModelRequest{Filament: 2})
	if _, err := e.st.AutoPlace(info.ID, 1, false, true); err != nil {
		t.Fatal(err)
	}
	var tower rect
	e.st.read(info.ID, func(h *handle) error { tower, _ = h.towerRect(1); return nil })
	fs, _ := flatsOn(t, e, info.ID, 1)
	wantApart(t, fs, 260)
	for i, f := range fs {
		if f.box.overlaps(tower.inflate(7 - 1e-3)) {
			t.Errorf("object %d %+v is too close to the tower %+v", i, f.box, tower)
		}
	}
	got, _ := e.st.GetProject(info.ID)
	if hasWarning(got, "tower_near") || hasWarning(got, "tower_overlap") {
		t.Errorf("%+v", got.Warnings)
	}
}

// Supports, rafts and skirts stand outside the outline: such objects keep their box.
func TestOutlinePackingKeepsBoxesWhereNeeded(t *testing.T) {
	for name, set := range map[string]map[string]any{
		"supports":   {"enable_support": true},
		"raft":       {"raft_layers": 2},
		"own skirts": {"skirt_loops": 2, "skirt_type": "perobject"},
	} {
		e := newEnv(t)
		info := e.newProject(t, name)
		if _, err := e.st.UpdateSettings(info.ID, SettingsRequest{Values: set}); err != nil {
			t.Fatal(name, err)
		}
		e.pile(t, info.ID, "ring", ringMesh(50, 43, 3, 48), 3, AddModelRequest{})
		e.pile(t, info.ID, "disc", mesh.Cylinder(20, 3), 3, AddModelRequest{})
		if _, err := e.st.AutoPlace(info.ID, 1, false, true); err != nil {
			t.Fatal(name, err)
		}
		fs, _ := flatsOn(t, e, info.ID, 1)
		for i := range fs {
			for j := i + 1; j < len(fs); j++ {
				if rectDistance(fs[i].box, fs[j].box) < PlacementGap-1e-3 {
					t.Fatalf("%s: the boxes of %d and %d are too close", name, i, j)
				}
			}
		}
	}
}

// Printing by object goes by the clearance rules only.
func TestByObjectNeverPacksByOutline(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Sequence")
	e.pile(t, info.ID, "ell", ellMesh(80, 60, 15, 3), 10, AddModelRequest{})
	calls := e.exec.count()
	_, err := e.st.Slice(info.ID, SliceOptions{Arrange: true, Overrides: map[string]any{"print_sequence": "by object"}})
	if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "cannot arrange") || e.exec.count() != calls {
		t.Fatalf("%v", ae)
	}
	// The override was for that run and is not saved.
	if v, _ := e.st.SettingValue(info.ID, "print_sequence"); v.Value == "by object" {
		t.Fatal("the override was saved")
	}
	if _, err := e.st.Slice(info.ID, SliceOptions{Arrange: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.UpdateSettings(info.ID, SettingsRequest{Values: map[string]any{"print_sequence": "by object"}}); err != nil {
		t.Fatal(err)
	}
	_, err = e.st.AutoPlace(info.ID, 1, false, true)
	wantCode(t, err, CodeConflict)
}

// Two objects a run prints one after another get their clearance from the
// override of that run, and the override is not saved.
func TestArrangeUsesTheOverridesOfTheRun(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Override")
	e.pile(t, info.ID, "c", mesh.Box(20, 20, 60), 2, AddModelRequest{})
	if _, err := e.st.Slice(info.ID, SliceOptions{Arrange: true, Overrides: map[string]any{"print_sequence": "by object"}}); err != nil {
		t.Fatal(err)
	}
	fs, _ := flatsOn(t, e, info.ID, 1)
	if d := rectDistance(fs[0].box, fs[1].box); d < 40 {
		t.Fatalf("%.1f mm apart", d)
	}
	if v, _ := e.st.SettingValue(info.ID, "print_sequence"); v.Value == "by object" {
		t.Fatal("the override was saved")
	}
}

func TestAddModelPacksCopiesByOutline(t *testing.T) {
	ell := ellMesh(80, 60, 15, 3)
	e := newEnv(t)
	info := e.newProject(t, "Copies")
	e.addMesh(t, info.ID, "stays", mesh.Box(40, 20, 3), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	was, _ := flatsOn(t, e, info.ID, 1)
	res := e.addMesh(t, info.ID, "ell", ell, AddModelRequest{Copies: 12})
	if len(res.Added) != 12 || res.Info.Revision != 3 {
		t.Fatalf("%d added, revision %d", len(res.Added), res.Info.Revision)
	}
	fs, names := flatsOn(t, e, info.ID, 1)
	wantApart(t, fs, 260)
	if !reflect.DeepEqual(fs[0], was[0]) {
		t.Error("the object that was there moved")
	}
	for i, n := range names[1:] {
		if n != fmt.Sprintf("ell_%d", i+1) {
			t.Errorf("names %v", names)
			break
		}
	}
	for _, o := range res.Added {
		if turned := math.Abs(o.Rotation[2]) > 1; turned && !strings.Contains(strings.Join(res.Warnings, "\n"), "turned about Z") {
			t.Fatalf("%s is turned and the reply does not say so: %v", o.Name, res.Warnings)
		}
	}
	if hasWarning(res.Info, "objects_overlap") {
		t.Errorf("%+v", res.Info.Warnings)
	}
	// A rotation that was asked for stays, zero included.
	for _, req := range []AddModelRequest{{Copies: 16, KeepRotation: true}, {Copies: 16, Rotation: [3]float64{0, 0, 90}}} {
		e := newEnv(t)
		info := e.newProject(t, "Kept")
		req.Path = saveMesh(t, "ell", ell)
		_, err := e.st.AddModel(info.ID, req)
		if ae := wantCode(t, err, CodeConflict); !strings.Contains(ae.Message, "do not all fit") {
			t.Fatal(ae)
		}
		if got, _ := e.st.GetProject(info.ID); len(got.Objects) != 0 || got.Revision != 1 {
			t.Fatalf("a failed call left %d objects", len(got.Objects))
		}
	}
	// Without it 16 fit, and some are turned.
	e = newEnv(t)
	info = e.newProject(t, "Turned")
	res = e.addMesh(t, info.ID, "ell", ell, AddModelRequest{Copies: 16})
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "turned about Z") {
		t.Fatalf("warnings %v", res.Warnings)
	}
	fs, _ = flatsOn(t, e, info.ID, 1)
	wantApart(t, fs, 260)
}

// An object sent to a plate where no box is free goes between the outlines there,
// and keeps its rotation.
func TestMoveToPlateUsesOutlines(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Move")
	if _, err := e.st.ManagePlates(info.ID, PlatesRequest{Action: PlateAdd}); err != nil {
		t.Fatal(err)
	}
	e.addMesh(t, info.ID, "frame", ringMesh(119, 100, 3, 64), AddModelRequest{Plate: 2, X: ptr(130.0), Y: ptr(130.0)})
	a := e.addMesh(t, info.ID, "a", mesh.Box(60, 30, 3), AddModelRequest{Plate: 1}).Added[0]
	b := e.addMesh(t, info.ID, "b", mesh.Box(60, 30, 3), AddModelRequest{Plate: 1}).Added[0]
	if _, err := e.st.UpdateObject(info.ID, UpdateObjectRequest{Object: a.Name, Plate: ptr(2)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ManagePlates(info.ID, PlatesRequest{Action: PlateMove, Plate: 2, Object: b.Name}); err != nil {
		t.Fatal(err)
	}
	fs, _ := flatsOn(t, e, info.ID, 2)
	if len(fs) != 3 {
		t.Fatalf("%d objects on plate 2", len(fs))
	}
	wantApart(t, fs, 260)
	for _, f := range fs[1:] {
		if math.Abs(f.box.x1-f.box.x0-60) > 1e-3 {
			t.Errorf("turned: %+v", f.box)
		}
	}
}

// Turning keeps a mirrored or slanted object what it is.
func TestTurnedKeepsMirrorAndShear(t *testing.T) {
	m := mesh.Matrix{-1, 0, 0, 0.3, 1, 0, 0, 0, 2, 7, 8, 9}
	got := spot{turn: 90, dx: 1, dy: 2}.apply(m)
	want := mesh.Matrix{0, -1, 0, -1, 0.3, 0, 0, 0, 2, 1, 2, 9}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%v, want %v", got, want)
		}
	}
}

func TestTurnedText(t *testing.T) {
	if s := turnedText([]ObjectMove{{Name: "a"}}); s != "" {
		t.Errorf("%q", s)
	}
	got := turnedText([]ObjectMove{{Name: "a", Turned: 180}, {Name: "b", Turned: 90}, {Name: "c", Turned: 180}, {Name: "d"}})
	if !strings.HasSuffix(got, `: "b" by 90 degrees; "a", "c" by 180 degrees`) {
		t.Errorf("%q", got)
	}
}

func TestCompareNamesTurnedObjects(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Compare")
	e.pile(t, info.ID, "ell", ellMesh(80, 60, 15, 3), 16, AddModelRequest{})
	e.exec.fn = nil
	out, err := e.st.Compare(info.ID, CompareRequest{Plate: 1, Variants: []CompareVariant{{Name: "packed", Arrange: true}}, Wait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if out.Result == nil || !slices.ContainsFunc(out.Result.Rows[1].Notes, func(s string) bool { return strings.Contains(s, "turned about Z") }) {
		t.Fatalf("%+v", out)
	}
}

// Outlines that are apart need no look at the triangles, so a packed plate of fine
// meshes is still checked in full. The times are logged, not asserted.
func TestPackedPlateOfFineMeshesIsChecked(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Fine")
	ring, disc := ringMesh(50, 43, 3, 60_000), ringMesh(20, 1, 3, 60_000) // 480000 triangles each
	if err := e.st.read(info.ID, func(h *handle) error {
		var on []placed
		h.meshes = map[int]*meshEntry{}
		put := func(m *mesh.Mesh, x, y float64) {
			p := placed{objectID: 1000 + len(on), name: fmt.Sprint(len(on)), m: m, transform: mesh.Translate(x, y, 0)}
			on, h.meshes[p.objectID] = append(on, p), &meshEntry{mesh: m}
		}
		for i := 0; i < 9; i++ { // 9 pairs of 960000 triangles are more than maxOverlapWork
			put(ring, 60+float64(i%3)*105, 60+float64(i/3)*105)
			put(disc, 60+float64(i%3)*105, 60+float64(i/3)*105)
		}
		var boxes []instBox
		for _, p := range on {
			b, _ := bboxOf(p.m, p.transform)
			boxes = append(boxes, instBox{p, b})
		}
		var found []string
		add := func(code, _ string, _ ...any) { found = append(found, code) }
		start := time.Now()
		h.checkOverlaps(boxes, 1, add)
		t.Logf("overlaps of 18 objects with 480000 triangles: %v", time.Since(start))
		if len(found) > 0 {
			t.Errorf("found %v", found)
		}
		start = time.Now()
		if _, _, ok := h.arrangeOutlines(1, on[:8]); !ok {
			t.Error("8 do not fit")
		}
		t.Logf("8 packed in %v", time.Since(start))
		// Two that do run into each other are still found.
		boxes[1].transform[9] += 30
		boxes[1].b, _ = bboxOf(disc, boxes[1].transform)
		if h.checkOverlaps(boxes[:2], 1, add); !slices.Equal(found, []string{"objects_overlap"}) {
			t.Errorf("found %v", found)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// tubeMesh is a box without top and bottom, as surface exports have them.
func tubeMesh(w, d, h float64) *mesh.Mesh {
	m := mesh.Box(w, d, h)
	var walls [][3]uint32
	for _, t := range m.Triangles {
		if z := m.Vertices[t[0]][2]; m.Vertices[t[1]][2] != z || m.Vertices[t[2]][2] != z {
			walls = append(walls, t)
		}
	}
	m.Triangles = walls
	return m
}

func TestSolidityOf(t *testing.T) {
	split := &mesh.Mesh{} // no shared vertices
	for _, tri := range mesh.Box(3, 4, 5).Triangles {
		for _, v := range tri {
			split.Vertices = append(split.Vertices, mesh.Box(3, 4, 5).Vertices[v])
		}
		n := uint32(len(split.Vertices))
		split.Triangles = append(split.Triangles, [3]uint32{n - 3, n - 2, n - 1})
	}
	for i, m := range []*mesh.Mesh{split, mesh.Box(3, 4, 5), mesh.Sphere(4), mesh.Cylinder(4, 2), ringMesh(9, 5, 2, 40), blobMesh(2, 9, 1), ellMesh(9, 8, 2, 1)} {
		if solidityOf(m) != closed {
			t.Errorf("mesh %d is closed", i)
		}
	}
	if solidityOf(tubeMesh(10, 10, 5)) != open {
		t.Error("a tube is open")
	}
}

// The slicer fills a contour, so the inside of a mesh without caps is not free.
func TestOpenMeshIsNotEmptyInside(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Tube")
	e.addMesh(t, info.ID, "tube", tubeMesh(235, 235, 20), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	res := e.addMesh(t, info.ID, "cube", mesh.Box(20, 20, 20), AddModelRequest{X: ptr(130.0), Y: ptr(130.0)})
	if !hasWarning(res.Info, "objects_overlap") {
		t.Errorf("%+v", res.Info.Warnings)
	}
	_, err := e.st.AutoPlace(info.ID, 1, false, true)
	wantCode(t, err, CodeConflict)
	if _, err := e.st.RemoveObject(info.ID, "cube"); err != nil {
		t.Fatal(err)
	}
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: saveMesh(t, "cube", mesh.Box(20, 20, 20))})
	wantCode(t, err, CodeConflict)
}

func TestTurnedTextNamesNoOthers(t *testing.T) {
	var moves []ObjectMove
	for _, n := range []int{2, 3, 5, 9, 10, 11} {
		moves = append(moves, ObjectMove{Name: fmt.Sprintf("ell_%d", n), Turned: 90})
	}
	if got := turnedText(moves); !strings.HasSuffix(got, `: "ell_2" .. "ell_3" (2), "ell_5", "ell_9" .. "ell_11" (3) by 90 degrees`) {
		t.Errorf("%q", got)
	}
}

// Another bed for one run does not move the positions, which are measured on the
// bed of the project.
func TestBedOverrideDoesNotShiftPositions(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Bed")
	if _, err := e.st.ManagePlates(info.ID, PlatesRequest{Action: PlateAdd}); err != nil {
		t.Fatal(err)
	}
	e.addMesh(t, info.ID, "c", mesh.Box(20, 20, 20), AddModelRequest{Plate: 2, X: ptr(50.0), Y: ptr(50.0)})
	if _, err := e.st.Slice(info.ID, SliceOptions{Plate: 2, Arrange: true, Overrides: map[string]any{"printable_area": []any{"0x0", "200x0", "200x200", "0x200"}}}); err != nil {
		t.Fatal(err)
	}
	fs, _ := flatsOn(t, e, info.ID, 2)
	if b := fs[0].box; math.Abs(b.x0-120) > 0.01 || math.Abs(b.y0-120) > 0.01 {
		t.Errorf("at %+v, want the middle of the bed", b)
	}
}

// Without a plate the copies fill one plate and go on to the next.
func TestAddModelPacksOverSeveralPlates(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "Plates")
	if _, err := e.st.ManagePlates(info.ID, PlatesRequest{Action: PlateAdd}); err != nil {
		t.Fatal(err)
	}
	res := e.addMesh(t, info.ID, "ell", ellMesh(80, 60, 15, 3), AddModelRequest{Copies: 28})
	if len(res.Added) != 28 {
		t.Fatalf("%d added", len(res.Added))
	}
	for plate, want := range map[int]int{1: 14, 2: 0} {
		fs, _ := flatsOn(t, e, info.ID, plate)
		if len(fs) < want || len(fs) == 0 {
			t.Errorf("%d on plate %d", len(fs), plate)
		}
		wantApart(t, fs, 260)
	}
}

// What can never fit fails fast and small.
func TestHopelessPackingIsCheap(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, ok := newPacker(rect{10, 10, 340, 340}, 5).pack(partsOf(times(3, mesh.Box(9000, 9000, 3))), true); ok {
		t.Error("nine metres fit")
	}
	e := newEnv(t)
	info := e.newProject(t, "Many")
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: writeSTL(t, "c", 100, 100, 5), Copies: 1_000_000})
	wantCode(t, err, CodeConflict)
	runtime.ReadMemStats(&after)
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 200 {
		t.Errorf("%d MB allocated", got)
	}
}

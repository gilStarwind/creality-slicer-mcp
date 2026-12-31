package projects

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// The check of a project before it is sliced. Every rule here was compared with
// what Creality Print 8.0 does with such a project; the exit codes in the
// messages are the ones it ended with.

// problemCodes are the warnings that stop a slice or spoil the print. Every
// other warning is worth knowing and nothing to fix.
var problemCodes = map[string]bool{
	"no_objects": true, "nothing_printable": true, "no_settings": true, "typed_nozzles": true,
	"missing_filament": true, "outside_bed": true, "objects_overlap": true, "floating": true,
	"sequence_clearance": true, "v72_by_layer_crash": true, "vase_by_layer": true,
	"tower_overlap": true, "tower_outside": true, "filament_temperatures": true, "bed_type_unsupported": true,
	"layer_height_nozzle": true, "range_no_layer_height": true, "change_filament_gcode_empty": true,
	"layer_actions_by_object": true, "layer_tool_change_ignored": true, "action_above_model": true, "action_lost": true,
	"template_gcode_empty": true, "pause_gcode_empty": true, "color_change_no_gcode": true,
}

// silentCodes are the findings the slicer says nothing about when it slices the
// plate anyway, so the reply of the slice names them.
var silentCodes = map[string]bool{
	"outside_bed": true, "objects_overlap": true, "floating": true, "action_lost": true, "action_between_layers": true,
	"packed_without_room": true,
}

// Problem reports whether a warning stops a slice or spoils the print.
func (w Warning) Problem() bool { return problemCodes[w.Code] }

// CheckResult is a project looked over before slicing.
type CheckResult struct {
	Info     *Info
	Problems []Warning
	Notes    []Warning
}

// Check looks a project over without slicing or changing it.
func (s *Store) Check(ref string) (*CheckResult, error) {
	info, err := s.GetProject(ref)
	if err != nil {
		return nil, err
	}
	res := &CheckResult{Info: info}
	if len(info.Objects) == 0 {
		res.Problems = append(res.Problems, Warning{Code: "no_objects", Message: "the project has no objects; add a model with add_model"})
	}
	for _, w := range info.Warnings {
		switch {
		case w.Code == "stale_slice": // about the slice before, not the next one
		case w.Problem() && (len(info.Objects) > 0 || w.Code != "v72_by_layer_crash"): // nothing to crash on yet
			res.Problems = append(res.Problems, w)
		default:
			res.Notes = append(res.Notes, w)
		}
	}
	if len(info.Objects) > 0 {
		for _, pl := range info.Plates {
			if pl.Objects == 0 {
				res.Notes = append(res.Notes, Warning{Code: "empty_plate", Plate: pl.Index, Message: fmt.Sprintf("plate %d has no objects and is not sliced", pl.Index)})
			}
		}
	}
	return res, nil
}

// runFindings are the warnings of the project as one slice runs it, with the
// overrides of that run in place of the project's settings.
func (h *handle) runFindings(over map[string]string) ([]Warning, error) {
	restore, err := h.useOverrides(over)
	if err != nil {
		return nil, err
	}
	defer restore()
	info, err := h.info()
	if err != nil {
		return nil, err
	}
	return info.Warnings, nil
}

// useOverrides puts the overrides of a run in place of the project's settings
// until restore is called; nothing of it may be saved.
func (h *handle) useOverrides(over map[string]string) (restore func(), err error) {
	cfg := h.p.Settings
	restore = func() { h.p.Settings = cfg }
	if cfg != nil && len(over) > 0 {
		run, err := threemf.ParseConfig(cfg.Marshal())
		if err != nil {
			return nil, err
		}
		for k, v := range over {
			if old, ok := run.Get(k); ok && old.IsList {
				typ := ""
				if o, ok := h.s.cfg.Catalog.Get(k); ok {
					typ = o.ValueType
				}
				run.SetList(k, deserializeVector(typ, v)...)
			} else {
				run.SetString(k, v)
			}
		}
		h.p.Settings = run
	}
	return restore, nil
}

// findingsFor are the messages of the findings of a slice of these plates.
func findingsFor(ws []Warning, plates []int, keep func(Warning) bool) []string {
	var out []string
	for _, w := range ws {
		if keep(w) && (w.Plate == 0 || slices.Contains(plates, w.Plate)) {
			out = append(out, w.Message)
		}
	}
	return out
}

// instBox is one instance on a plate with its bounds.
type instBox struct {
	placed
	b mesh.BBox
}

// boundsOf is the bounding box of an object under a transform. The box of a
// rotation and scale is worked out once: many copies differ in place only.
func (h *handle) boundsOf(object int, m *mesh.Mesh, t mesh.Matrix) (mesh.BBox, bool) {
	e, key := h.meshes[object], linear(t)
	b, ok := mesh.BBox{}, false
	if e != nil {
		b, ok = e.bounds[key]
	}
	if !ok {
		if b, ok = bboxOf(m, key); !ok {
			return b, false
		}
		if e != nil {
			if e.bounds == nil {
				e.bounds = map[mesh.Matrix]mesh.BBox{}
			}
			e.bounds[key] = b
		}
	}
	for i := 0; i < 3; i++ {
		b.Min[i] += float32(t[9+i])
		b.Max[i] += float32(t[9+i])
	}
	return b, true
}

// instBoxes lists what the slicer prints on a plate: the instances of the plate
// that are switched on, and those on no plate that stand on its bed (the slicer
// goes by the place, not by the list of the plate).
func (h *handle) instBoxes(plate int) []instBox {
	var out []instBox
	if h.printedCount(plate) == 0 { // slice_project does not slice it, or it fails
		return nil
	}
	for _, p := range h.plateInstances(plate) {
		if !h.printable(p.objectID, p.instanceID) {
			continue
		}
		if b, ok := h.boundsOf(p.objectID, p.m, p.transform); ok {
			out = append(out, instBox{p, b})
		}
	}
	bed, o := h.geometry().rect(), h.origin(plate)
	for _, b := range h.looseBoxes() {
		b.transform[9] -= o[0]
		b.transform[10] -= o[1]
		var ok bool
		if b.b, ok = h.boundsOf(b.objectID, b.m, b.transform); ok && bed.overlaps(footprint(b.b)) {
			out = append(out, b)
		}
	}
	return out
}

// printedCount is how many instances of a plate are switched on.
func (h *handle) printedCount(plate int) int {
	n := 0
	if pl := h.p.Plate(plate); pl != nil {
		for _, in := range pl.Instances {
			if h.p.Object(in.ObjectID) != nil && h.printable(in.ObjectID, in.InstanceID) {
				n++
			}
		}
	}
	return n
}

func (h *handle) printable(object, instance int) bool {
	items := h.p.ItemsOf(object)
	return instance < 0 || instance >= len(items) || items[instance].Printable
}

// looseBoxes lists the instances that are switched on and on no plate, in scene
// coordinates.
func (h *handle) looseBoxes() []instBox {
	var out []instBox
	for _, o := range h.p.Objects {
		for i, it := range h.p.ItemsOf(o.ID) {
			if !it.Printable || h.p.PlateOf(o.ID, i) != nil {
				continue
			}
			m, err := h.objectMesh(o)
			if err != nil {
				continue
			}
			if b, ok := h.boundsOf(o.ID, m, it.Transform); ok {
				out = append(out, instBox{placed{o.ID, i, o.Name, it.Transform, m}, b})
			}
		}
	}
	return out
}

// checkLoose finds the instances that stand on no plate at all, and the ones
// that are switched off.
func (h *handle) checkLoose() []Warning {
	var w []Warning
	bed := h.geometry().rect()
	var lost []instBox
	for _, b := range h.looseBoxes() {
		on := false
		for _, pl := range h.p.Plates {
			o := h.origin(pl.Index)
			on = on || h.printedCount(pl.Index) > 0 && rect{bed.x0 + o[0], bed.y0 + o[1], bed.x1 + o[0], bed.y1 + o[1]}.overlaps(footprint(b.b))
		}
		if !on {
			lost = append(lost, b)
		}
	}
	if len(lost) > 0 {
		who, is, _ := subject(lost)
		w = append(w, Warning{Code: "outside_bed", Message: fmt.Sprintf("%s %s on no plate and not printed: the slicer leaves that out without an error", who, is)})
	}
	var off []string
	for _, o := range h.p.Objects {
		for _, it := range h.p.ItemsOf(o.ID) {
			if !it.Printable {
				off = append(off, o.Name)
			}
		}
	}
	if len(off) > 0 {
		w = append(w, Warning{Code: "not_printable", Message: fmt.Sprintf("switched off in the app (not printable), so not printed: %s", compactNames(off, maxNamedPairs))})
	}
	return w
}

// subject names one object or several for a sentence, with the verb and the
// word for one of them.
func subject(bs []instBox) (who, is, each string) {
	if len(bs) == 1 {
		which := ""
		if bs[0].instanceID > 0 {
			which = fmt.Sprintf(", copy %d", bs[0].instanceID+1)
		}
		return fmt.Sprintf("object %q (id %d%s)", bs[0].name, bs[0].objectID, which), "is", "it"
	}
	names := make([]string, len(bs))
	copies := true
	for i, b := range bs {
		names[i] = b.name
		copies = copies && b.objectID == bs[0].objectID
	}
	if copies {
		return fmt.Sprintf("%d copies of object %q (id %d)", len(bs), bs[0].name, bs[0].objectID), "are", "each"
	}
	return fmt.Sprintf("%d objects (%s)", len(bs), compactNames(names, maxNamedPairs)), "are", "each"
}

// groups puts the instances with the same text together, in order. An empty text
// is left out.
type group struct {
	text string
	of   []instBox
}

func groups(bs []instBox, text func(instBox) string) []group {
	var out []group
	at := map[string]int{}
	for _, b := range bs {
		t := text(b)
		if t == "" {
			continue
		}
		if _, ok := at[t]; !ok {
			at[t] = len(out)
			out = append(out, group{text: t})
		}
		out[at[t]].of = append(out[at[t]].of, b)
	}
	return out
}

const offPlate = "is completely off the plate, and the slicer leaves it out of the print without an error"

// outsideText says what the slicer does with an object that is not fully inside
// the printable area, or is empty when it is inside.
func (g geometry) outsideText(b mesh.BBox) string {
	const eps = 1e-3
	bed, f := g.rect(), footprint(b)
	switch {
	case !bed.overlaps(f):
		return offPlate
	case !bed.inflate(eps).contains(f):
		return "crosses the edge, and the slicer refuses the plate (exit code -52)"
	case g.MaxHeight > 0 && float64(b.Max[2]) > g.MaxHeight+eps:
		return fmt.Sprintf("reaches %s mm, above the printable height of %s mm, and the slicer refuses the plate", mm(float64(b.Max[2])), mm(g.MaxHeight))
	}
	return ""
}

func mm(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

// checkPlates finds what the slicer refuses, or prints in another way than the
// project says, on every plate.
func (h *handle) checkPlates(in *Info, geo geometry) []Warning {
	var w []Warning
	cfg := h.p.Settings
	for _, pl := range in.Plates {
		add := func(code, format string, a ...any) {
			w = append(w, Warning{Code: code, Plate: pl.Index, Message: fmt.Sprintf(format, a...)})
		}
		boxes := h.instBoxes(pl.Index)
		byObject := h.plateSequence(pl.Index) == "by object"
		if pl.Objects > 0 && h.printedCount(pl.Index) == 0 {
			add("nothing_printable", "every object of plate %d is switched off in the app (not printable), and the slicer finds nothing to print (exit code -50): switch one on, or remove them", pl.Index)
		}
		for _, g := range groups(boxes, func(b instBox) string { return geo.outsideText(b.b) }) {
			who, is, each := subject(g.of)
			if g.text == offPlate && len(g.of) == len(boxes) {
				g.text = "is completely off the plate, and the slicer finds nothing to print there (exit code -50)"
			}
			add("outside_bed", "%s %s not fully inside the printable area of plate %d: %s %s", who, is, pl.Index, each, g.text)
		}
		h.checkHeights(boxes, pl.Index, add)
		if !byObject { // by object, sequence_clearance covers it
			h.checkOverlaps(boxes, pl.Index, add)
		}
		if cfg == nil {
			continue
		}
		used := h.usedFilaments(pl)
		if len(used) >= 2 && !byObject {
			h.checkTower(boxes, pl.Index, geo, add)
			h.checkTemperatures(used, in.Filaments, pl.Index, add)
		}
		for _, f := range used {
			if f <= len(pl.BedTemps) && f <= len(in.Filaments) && strings.TrimSpace(pl.BedTemps[f-1]) == "0" && len(boxes) > 0 {
				add("bed_type_unsupported", "filament %d (%s) does not support the %s of plate %d (its bed temperature there is 0), and the slicer refuses the plate (exit code -61): choose another bed type (curr_bed_type) or another filament", f, in.Filaments[f-1].Preset, pl.BedType, pl.Index)
			}
		}
		spiral := cfg.String("spiral_mode")
		if v := h.p.Plate(pl.Index).Config.Value("spiral_mode"); v != "" {
			spiral = v
		}
		if (spiral == "1" || spiral == "true") && !byObject && len(boxes) >= 2 {
			add("vase_by_layer", "plate %d has %d objects in vase mode (spiral_mode) printed by layer, and the slicer refuses that (exit code -51): set print_sequence to by object, or put them on their own plates", pl.Index, len(boxes))
		}
		h.checkActions(pl, add)
	}
	return append(append(w, h.checkLoose()...), h.checkLayerHeights()...)
}

type addFunc func(code, format string, a ...any)

// checkHeights looks for objects that do not stand on the bed. The slicer cuts
// the first layer at half its height, so a smaller gap prints as usual.
func (h *handle) checkHeights(boxes []instBox, plate int, add addFunc) {
	tol := max(cfgFloat(h, "initial_layer_print_height", 0)/2, 0.05)
	code := map[string]string{}
	for _, g := range groups(boxes, func(b instBox) string {
		z, top := float64(b.b.Min[2]), float64(b.b.Max[2])
		o := h.p.Object(b.objectID)
		c, text := "", ""
		switch {
		case top <= 0:
			c, text = "floating", fmt.Sprintf("completely below the bed of plate %d and cannot be printed; put it on the bed with update_object", plate)
		case z > tol && (h.objectSetting(o, "enable_support") == "1" || atoi0(h.objectSetting(o, "raft_layers")) > 0):
			c, text = "above_bed", fmt.Sprintf("%s mm above the bed of plate %d and printed on supports", mm(z), plate)
		case z > tol:
			c, text = "floating", fmt.Sprintf("%s mm above the bed of plate %d with nothing under the first layer: the slicer refuses more than a small gap (exit code -100) and prints a small one in the air; put it on the bed (update_object with lay_flat, or position z), use group_objects when it belongs on top of another object, or set enable_support with update_settings", mm(z), plate)
		case z < -0.05:
			c, text = "below_bed", fmt.Sprintf("%s mm into the bed of plate %d: that part is cut off", mm(-z), plate)
		}
		code[text] = c
		return text
	}) {
		who, is, _ := subject(g.of)
		add(code[g.text], "%s %s %s", who, is, g.text)
	}
}

// objectSetting is a setting as an object uses it: its own, else the project's.
func (h *handle) objectSetting(o *threemf.Object, key string) string {
	if o != nil {
		if v := o.Config.Value(key); v != "" {
			return v
		}
	}
	if h.p.Settings == nil {
		return ""
	}
	return h.p.Settings.String(key)
}

const (
	// maxOverlapWork is how many triangles checkOverlaps looks at for a plate. The
	// check runs whenever a project is read, so with very fine meshes packed box
	// in box the last pairs are left to the slicer.
	maxOverlapWork = 8_000_000
	maxNamedPairs  = 5
)

// checkOverlaps looks for objects that run into each other. Boxes that meet are
// only a reason to look closer: nested shapes are fine. An object with a negative
// part is left out, since another one may stand in the space it cuts away.
func (h *handle) checkOverlaps(boxes []instBox, plate int, add addFunc) {
	var pairs []string
	work, found, skipped := 0, 0, 0
	tight := map[string]bool{}
	var tightNames []string
	for i := range boxes {
		for j := i + 1; j < len(boxes); j++ {
			common, ok := commonBox(boxes[i].b, boxes[j].b)
			if !ok || h.hasNegative(boxes[i].objectID) || h.hasNegative(boxes[j].objectID) {
				continue
			}
			if away, near := h.outlinesApart(boxes[i], boxes[j]); away {
				for _, b := range []instBox{boxes[i], boxes[j]} {
					if !tight[b.name] && h.needsBox(h.p.Object(b.objectID), nil) && near() {
						tight[b.name], tightNames = true, append(tightNames, b.name)
					}
				}
				continue
			}
			if work += len(boxes[i].m.Triangles) + len(boxes[j].m.Triangles); work > maxOverlapWork {
				skipped++
				continue
			}
			if z, hit := solidsMeet(boxes[i].near(common), boxes[j].near(common), common); hit {
				if found++; found <= maxNamedPairs {
					pairs = append(pairs, fmt.Sprintf("%q and %q (at z %s mm)", boxes[i].name, boxes[j].name, mm(z)))
				}
			}
		}
	}
	if len(tightNames) > 0 {
		add("packed_without_room", "objects on plate %d stand in the notches or holes of others, and these have supports, a raft or their own skirt, which may need that room: %s. Call slice_project with arrange true to place them again, or switch that off", plate, compactNames(tightNames, maxNamedPairs))
	}
	if skipped > 0 {
		add("overlap_not_checked", "%d pairs of close objects on plate %d were not compared for an overlap: their meshes are too large to do that each time", skipped, plate)
	}
	if found == 0 {
		return
	}
	if found > maxNamedPairs {
		pairs = append(pairs, fmt.Sprintf("and %d more", found-maxNamedPairs))
	}
	add("objects_overlap", "objects on plate %d run into each other: %s. With more than a slight overlap the slicer refuses the plate (exit code -101); move them apart with update_object, call slice_project with arrange true, or group_objects when they are one thing", plate, strings.Join(pairs, ", "))
}

// outlinesApart reports whether two instances are apart seen from above, as on a
// plate packed by outline; close tells whether they are near each other then. The
// outline of an object is worked out once.
func (h *handle) outlinesApart(a, b instBox) (away bool, close func() bool) {
	oa, ob := h.outlineFor(a), h.outlineFor(b)
	if oa == nil || ob == nil || oa.mask == nil || ob.mask == nil {
		return false, nil
	}
	ax, ay, bx, by := oa.x0+a.transform[9], oa.y0+a.transform[10], ob.x0+b.transform[9], ob.y0+b.transform[10]
	return apart(oa, ob, ax, ay, bx, by), func() bool { return closeBy(oa, ob, ax, ay, bx, by) }
}

func (h *handle) outlineFor(b instBox) *outline {
	e, key := h.meshes[b.objectID], linear(b.transform)
	if e == nil {
		return nil
	}
	o, ok := e.outlines[key]
	if !ok {
		o, _ = outlineOf(b.m, key, solidityOf(b.m), 1000, 1000)
		if e.outlines == nil {
			e.outlines = map[mesh.Matrix]*outline{}
		}
		e.outlines[key] = o
	}
	return o
}

func (h *handle) hasNegative(object int) bool {
	if o := h.p.Object(object); o != nil {
		for _, p := range o.Parts {
			if p.Subtype == threemf.SubtypeNegative {
				return true
			}
		}
	}
	return false
}

// near is the part of the placed mesh that matters in a box: the triangles at
// its heights and depths, whatever their x (cutLines counts crossings along x).
func (b instBox) near(c mesh.BBox) *mesh.Mesh {
	t := b.transform
	at := func(v [3]float32) [3]float32 {
		x, y, z := float64(v[0]), float64(v[1]), float64(v[2])
		return [3]float32{float32(x*t[0] + y*t[3] + z*t[6] + t[9]), float32(x*t[1] + y*t[4] + z*t[7] + t[10]), float32(x*t[2] + y*t[5] + z*t[8] + t[11])}
	}
	out := &mesh.Mesh{}
	for _, tri := range b.m.Triangles {
		p := [3][3]float32{at(b.m.Vertices[tri[0]]), at(b.m.Vertices[tri[1]]), at(b.m.Vertices[tri[2]])}
		in := true
		for _, k := range []int{1, 2} {
			in = in && max(p[0][k], p[1][k], p[2][k]) >= c.Min[k] && min(p[0][k], p[1][k], p[2][k]) <= c.Max[k]
		}
		if in {
			n := uint32(len(out.Vertices))
			out.Vertices = append(out.Vertices, p[:]...)
			out.Triangles = append(out.Triangles, [3]uint32{n, n + 1, n + 2})
		}
	}
	return out
}

// overlapMin is the overlap in the plane that counts, in mm.
const overlapMin = 0.5

func commonBox(a, b mesh.BBox) (mesh.BBox, bool) {
	var c mesh.BBox
	for i := 0; i < 3; i++ {
		c.Min[i], c.Max[i] = max(a.Min[i], b.Min[i]), min(a.Max[i], b.Max[i])
	}
	return c, c.Max[0]-c.Min[0] > overlapMin && c.Max[1]-c.Min[1] > overlapMin && c.Max[2]-c.Min[2] > 0.05
}

// solidsMeet cuts two meshes at a few heights of their common box and compares
// the cuts along lines: they meet where two neighbouring lines are inside both
// for more than overlapMin.
func solidsMeet(a, b *mesh.Mesh, c mesh.BBox) (float64, bool) {
	const levels = 9
	n := int(float64(c.Max[1]-c.Min[1])/(overlapMin/2)) + 1
	n = min(n, 400)
	step := float64(c.Max[1]-c.Min[1]) / float64(n)
	ys := make([]float64, n)
	for i := range ys {
		ys[i] = float64(c.Min[1]) + (float64(i)+0.5)*step
	}
	for k := 0; k < levels; k++ {
		z := float64(c.Min[2]) + float64(c.Max[2]-c.Min[2])*(float64(k)+0.5)/levels
		la, lb := cutLines(a, z, ys), cutLines(b, z, ys)
		run := false
		for i := range ys {
			meet := linesMeet(la[i], lb[i])
			if meet && run {
				return z, true
			}
			run = meet
		}
	}
	return 0, false
}

// cutLines cuts a mesh at height z and returns, for every y, the sorted x where
// the line at y crosses its outline.
func cutLines(m *mesh.Mesh, z float64, ys []float64) [][]float64 {
	out := make([][]float64, len(ys))
	for _, t := range m.Triangles {
		var p [3][3]float64
		up := 0
		for i, vi := range t {
			v := m.Vertices[vi]
			p[i] = [3]float64{float64(v[0]), float64(v[1]), float64(v[2])}
			if p[i][2] > z {
				up++
			}
		}
		if up == 0 || up == 3 {
			continue
		}
		var s [][2]float64
		for i := 0; i < 3; i++ {
			q, r := p[i], p[(i+1)%3]
			if (q[2] > z) == (r[2] > z) {
				continue
			}
			if q[2] > r[2] { // the same edge gives the same point from both triangles
				q, r = r, q
			}
			f := (z - q[2]) / (r[2] - q[2])
			s = append(s, [2]float64{q[0] + f*(r[0]-q[0]), q[1] + f*(r[1]-q[1])})
		}
		if len(s) != 2 {
			continue
		}
		if s[0][1] > s[1][1] {
			s[0], s[1] = s[1], s[0]
		}
		for i := sort.SearchFloat64s(ys, s[0][1]); i < len(ys) && ys[i] < s[1][1]; i++ {
			f := (ys[i] - s[0][1]) / (s[1][1] - s[0][1])
			out[i] = append(out[i], s[0][0]+f*(s[1][0]-s[0][0]))
		}
	}
	for i := range out {
		sort.Float64s(out[i])
	}
	return out
}

// linesMeet reports whether the insides of two lines share more than overlapMin.
// A line with an odd number of crossings (a mesh with a hole) says nothing.
func linesMeet(a, b []float64) bool {
	if len(a)%2 != 0 || len(b)%2 != 0 {
		return false
	}
	for i := 0; i < len(a); i += 2 {
		for j := 0; j < len(b); j += 2 {
			if min(a[i+1], b[j+1])-max(a[i], b[j]) > overlapMin {
				return true
			}
		}
	}
	return false
}

// usedFilaments are the filaments a plate prints with, its layer changes included.
func (h *handle) usedFilaments(pl PlateInfo) []int {
	used, _ := h.plateExtruders(pl.Index)
	if len(used) == 1 { // with more, the layer changes are ignored
		for _, a := range pl.Actions {
			if a.Kind == ActionToolChange && a.Filament > 0 && !slices.Contains(used, a.Filament) {
				used = append(used, a.Filament)
			}
		}
	}
	sort.Ints(used)
	return used
}

// The size of the prime tower depends on the purge volumes and is known only
// after slicing. towerCore is the part that is always there: with rib walls (the
// K2 presets) the tower is a square, 16 to 24 mm in the slices looked at, else it
// is as wide as prime_tower_width.
const (
	towerCoreRib   = 12.0
	towerCoreDepth = 3.0
)

func (h *handle) checkTower(boxes []instBox, plate int, geo geometry, add addFunc) {
	area, ok := h.towerRect(plate)
	if !ok || len(boxes) == 0 {
		return
	}
	brim := max(cfgFloat(h, "prime_tower_brim_width", 0), 0)
	core := rect{area.x0, area.y0, area.x1, area.y0 + towerCoreDepth}
	if h.p.Settings.String("prime_tower_rib_wall") == "1" {
		core = rect{area.x0, area.y0, area.x0 + towerCoreRib, area.y0 + towerCoreRib}
	}
	if !geo.rect().contains(core) {
		add("tower_outside", "the prime tower of plate %d starts at x %s, y %s and is not inside the printable area: the slicer refuses the plate (exit code -51); change wipe_tower_x and wipe_tower_y", plate, mm(area.x0), mm(area.y0))
		return
	}
	var hit, near []string
	for _, b := range boxes {
		switch {
		case h.hasNegative(b.objectID):
		case stands(b, core.inflate(brim)):
			hit = append(hit, b.name)
		case stands(b, area.inflate(brim)):
			near = append(near, b.name)
		}
	}
	const fix = "move it, change wipe_tower_x and wipe_tower_y, or call slice_project with arrange true"
	if len(hit) > 0 {
		add("tower_overlap", "%s on plate %d is where the prime tower stands (from x %s, y %s), and the slicer refuses the plate (exit code -101); %s", compactNames(hit, maxNamedPairs), plate, mm(area.x0), mm(area.y0), fix)
	}
	if len(near) > 0 {
		add("tower_near", "%s on plate %d is close to the prime tower (from x %s, y %s), whose size depends on the purge volumes, so they may touch (exit code -101); if they do, %s", compactNames(near, maxNamedPairs), plate, mm(area.x0), mm(area.y0), fix)
	}
}

// stands reports whether the lowest millimetre of an object is on an area of the
// bed: the shape itself, not its box.
func stands(b instBox, r rect) bool {
	post := mesh.Box(r.x1-r.x0, r.y1-r.y0, 1).Transformed(mesh.Translate((r.x0+r.x1)/2, (r.y0+r.y1)/2, 0.5))
	pb, _ := post.BBox()
	common, ok := commonBox(b.b, pb)
	if !ok {
		return false
	}
	_, hit := solidsMeet(b.near(common), post, common)
	return hit
}

// The filament types the slicer never prints together by layer, one from each
// group (exit code -62). It goes by the type, not by the temperatures that are
// set; every type of the K2 Plus presets was tried against PLA and ABS, and the
// ones not listed went with both.
var (
	coolTypes = []string{"PLA", "PLA-CF", "TPU", "PVA", "BVOH"}
	hotTypes  = []string{"ABS", "ABS-GF", "ASA", "PA", "PA-CF", "PA-GF", "PC", "PET-CF", "PPS", "PPS-CF"}
)

func (h *handle) checkTemperatures(used []int, fils []FilamentInfo, plate int, add addFunc) {
	var cool, hot []string
	for _, f := range used {
		if f > len(fils) {
			continue
		}
		name := fmt.Sprintf("%d (%s)", f, fils[f-1].Type)
		if slices.Contains(coolTypes, fils[f-1].Type) {
			cool = append(cool, name)
		}
		if slices.Contains(hotTypes, fils[f-1].Type) {
			hot = append(hot, name)
		}
	}
	if len(cool) > 0 && len(hot) > 0 {
		add("filament_temperatures", "plate %d prints filament %s and filament %s by layer, and the slicer refuses to mix these materials (exit code -62): put them on separate plates, or use materials of one kind", plate, strings.Join(cool, ", "), strings.Join(hot, ", "))
	}
}

// checkLayerHeights looks for layers thicker than the nozzle is wide.
func (h *handle) checkLayerHeights() []Warning {
	nozzle := cfgFloat(h, "nozzle_diameter", 0)
	if nozzle <= 0 {
		return nil
	}
	var w []Warning
	look := func(plate int, where, key, value, code string) {
		if v, err := strconv.ParseFloat(value, 64); err == nil && v > nozzle+1e-6 {
			w = append(w, Warning{Code: "layer_height_nozzle", Plate: plate, Message: fmt.Sprintf("%s has %s %s mm, more than the %s mm nozzle, and the slicer refuses it (exit code %s)", where, key, mm(v), mm(nozzle), code)})
		}
	}
	for _, key := range []string{"layer_height", "initial_layer_print_height"} {
		look(0, "the project", key, h.p.Settings.String(key), "-51")
	}
	for _, o := range h.p.Objects {
		plate := 0
		if pl := h.p.PlateOf(o.ID, 0); pl != nil {
			plate = pl.Index
		}
		look(plate, fmt.Sprintf("object %q", o.Name), "layer_height", o.Config.Value("layer_height"), "-51")
		for i, r := range o.LayerRanges {
			look(plate, fmt.Sprintf("height range %d of object %q", i+1, o.Name), "layer_height", r.Options.Value("layer_height"), "-100")
		}
	}
	return w
}

// zEps is how far a height may be from the top of a layer and still be on it.
const zEps = 1e-3

// checkActions compares the layer actions of a plate with its real layers. The
// slicer runs an action at the first layer whose top is at or above its height,
// and there it writes one filament change (the last) and one other action.
func (h *handle) checkActions(pl PlateInfo, add addFunc) {
	if len(pl.Actions) == 0 {
		return
	}
	tops := h.layerTops(pl.Index)
	if tops == nil {
		return
	}
	type slot struct {
		layer int
		tool  bool
	}
	taken := map[slot][]ActionInfo{}
	var order []slot
	for _, a := range pl.Actions {
		kind := strings.ReplaceAll(a.Kind, "_", " ")
		i := layerAt(tops, a.Z)
		if i == len(tops) {
			if h.plateTop(pl.Index) > a.Z-1e-6 { // higher ones are action_above_model
				add("action_lost", "the %s at z %s mm on plate %d is above its last layer (layer %d, z %s mm) and does nothing", kind, mm(a.Z), pl.Index, len(tops), mm(tops[len(tops)-1]))
			}
			continue
		}
		if tops[i]-a.Z > zEps {
			below := ""
			if i > 0 {
				below = fmt.Sprintf("The layer below ends at z %s mm. ", mm(tops[i-1]))
			}
			add("action_between_layers", "the %s at z %s mm on plate %d is not at the top of a layer: it happens at layer %d (z %s mm), %s mm higher. %sGive set_layer_actions a layer number to be exact", kind, mm(a.Z), pl.Index, i+1, mm(tops[i]), mm(tops[i]-a.Z), below)
		}
		s := slot{i + 1, a.Kind == ActionToolChange}
		if len(taken[s]) == 0 {
			order = append(order, s)
		}
		taken[s] = append(taken[s], a)
	}
	for _, s := range order {
		n := len(taken[s])
		if n < 2 {
			continue
		}
		if s.tool {
			add("action_lost", "plate %d has %d filament changes at layer %d (z %s mm), and only the last one happens: move or remove the others", pl.Index, n, s.layer, mm(tops[s.layer-1]))
		} else {
			add("action_lost", "plate %d has %d pauses or custom actions at layer %d (z %s mm), and the slicer writes only one of them: move them to different layers, or put everything into one custom action", pl.Index, n, s.layer, mm(tops[s.layer-1]))
		}
	}
}

// layerAt is the index of the layer an action at height z happens at, or
// len(tops) when it is above the last one.
func layerAt(tops []float64, z float64) int { return sort.SearchFloat64s(tops, z-zEps) }

// plateTop is the height of the tallest object of a plate.
func (h *handle) plateTop(plate int) float64 {
	top := 0.0
	for _, b := range h.instBoxes(plate) {
		top = max(top, float64(b.b.Max[2]))
	}
	return top
}

// layerTops are the heights where the layers of a plate end, as the slicer lays
// them out (Slicing.cpp generate_object_layers), or nil when they cannot be
// worked out here: a raft, a variable layer height, an object that does not
// stand on the bed, several objects printed one after another.
func (h *handle) layerTops(plate int) []float64 {
	cfg := h.p.Settings
	if cfg == nil {
		return nil
	}
	first := cfgFloat(h, "initial_layer_print_height", 0)
	base := cfgFloat(h, "layer_height", 0)
	boxes := h.instBoxes(plate)
	if first <= 0 || base <= 0 || len(boxes) == 0 || (len(boxes) > 1 && h.plateSequence(plate) == "by object") {
		return nil
	}
	minH := cfgFloat(h, "min_layer_height", 0)
	if minH <= 0 {
		minH = 0.07
	}
	var all []float64
	for _, b := range boxes {
		o := h.p.Object(b.objectID)
		if o.LayerHeightProfile != "" || h.objectSetting(o, "precise_z_height") == "1" || math.Abs(float64(b.b.Min[2])) > 0.02 || atoi0(h.objectSetting(o, "raft_layers")) > 0 {
			return nil
		}
		lh := base
		if v, err := strconv.ParseFloat(o.Config.Value("layer_height"), 64); err == nil && v > 0 {
			lh = v
		}
		probe := min(minH, lh) / 2
		z, height := first, float64(b.b.Max[2])
		for z+probe < height {
			layer := lh
			for _, r := range o.LayerRanges {
				if at := z + probe; at >= r.MinZ-1e-9 && at < r.MaxZ-1e-9 {
					if v, err := strconv.ParseFloat(r.Options.Value("layer_height"), 64); err == nil && v > 0 {
						layer = v
					}
				}
			}
			if z+layer/2 >= height-1e-9 {
				break
			}
			all = append(all, z)
			z += layer
		}
		all = append(all, z)
	}
	sort.Float64s(all)
	out := all[:1]
	for _, z := range all[1:] {
		if z-out[len(out)-1] > zEps {
			out = append(out, z)
		}
	}
	return out
}

// layerZ is the height where a layer (1 based) of a plate ends. One past the
// last layer lies above it, never on an earlier one.
func (h *handle) layerZ(tops []float64, top float64, layer int) (float64, error) {
	switch n := len(tops); {
	case layer <= n:
		return round6(tops[layer-1]), nil
	case n > 0:
		return round6(max(tops[n-1], top) + float64(layer-n)*cfgFloat(h, "layer_height", 0.2)), nil
	}
	return layerToZ(h.p.Settings, layer)
}

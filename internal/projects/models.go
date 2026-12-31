package projects

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/catalog"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// Placement rules of add_model: objects keep this gap between them, this
// margin from the bed edge and stay clear of the wipe tower.
const (
	PlacementGap    = 5.0
	PlacementMargin = 10.0
)

// AddModelRequest is add_model.
type AddModelRequest struct {
	// Ctx ends a running STEP conversion; nil never does.
	Ctx  context.Context
	Path string // .stl, .obj, .3mf, .step or .stp (absolute)
	Name string // default: the file name
	// Copies is how many objects to add (default 1).
	Copies int
	// Filament is the slot all of the object prints with (1 based). 0 keeps the
	// filaments an object has in a slicer project, and is slot 1 for other files.
	Filament int
	// Plate is the plate to put it on; 0 uses the first plate it fits on.
	Plate int
	// X and Y place the centre of the bounding box; nil places automatically.
	X, Y *float64
	// Z lifts the lowest point off the bed (default 0).
	Z *float64
	// Rotation is Euler degrees applied about X, then Y, then Z.
	Rotation [3]float64
	// KeepRotation says that Rotation was asked for: the placement never turns the
	// objects to make them fit. A Rotation other than zero says so too.
	KeepRotation bool
	// Scale per axis; a zero axis means 1. ScaleAll multiplies all three.
	Scale    [3]float64
	ScaleAll float64
	// LayFlat puts the model on its largest flat face first.
	LayFlat bool
	// Overrides are per object settings.
	Overrides map[string]any
	// Objects names the objects of a .3mf input to take (case insensitive); empty
	// takes them all. An unknown name is an error that lists the names of the file.
	Objects []string
	// Names gives the objects taken from the file their names, one per object in
	// file order (after Objects filtering); they win over the names of the file.
	Names []string
	// KeepPositions keeps the XY of the file: the centre of each object's
	// bounding box in file coordinates is its centre on the plate. No automatic
	// placement; Z still drops to the bed.
	KeepPositions bool
}

// AddModelResult reports the objects that were added.
type AddModelResult struct {
	Info     *Info
	Added    []ObjectInfo
	Warnings []string
	// STEP says how a STEP file was converted; nil for a mesh file.
	STEP *stepconv.Result
}

// checkModelPath refuses a path that is not absolute or names no readable file.
func checkModelPath(path string) error {
	if !filepath.IsAbs(path) {
		return invalidf("pass an absolute path to an existing .stl, .obj, .3mf, .step or .stp file", "%q is not an absolute path", path)
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return invalidf("pass an absolute path to an existing .stl, .obj, .3mf, .step or .stp file", "the model file %q does not exist", path)
		}
		return invalidf("pass an absolute path to an existing .stl, .obj, .3mf, .step or .stp file", "the model file %q cannot be read: %v", path, err)
	}
	return nil
}

// loadModel reads the objects of a model file.
func loadModel(path string) (file modelFile, err error) {
	if err := checkModelPath(path); err != nil {
		return file, err
	}
	var m *mesh.Mesh
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	switch strings.ToLower(filepath.Ext(path)) {
	case ".stl":
		m, err = mesh.ReadSTL(path)
	case ".obj":
		m, err = mesh.ReadOBJ(path)
	case ".3mf":
		items, e := mesh.Read3MF(path)
		unreadable := func(e error) (modelFile, error) {
			return modelFile{}, invalidf("export the file from Creality Print as a 3MF project, or add_model a mesh (STL, OBJ, 3MF) instead", "%q is not a readable 3MF: %v", path, e)
		}
		if errors.Is(e, mesh.ErrTooLarge) {
			return unreadable(e)
		}
		if e == nil && len(items) == 0 {
			return file, invalidf("the file has no model objects; add_model another file", "%q holds no models", path)
		}
		// A slicer project keeps the object names in its own settings, not in the
		// model file: take them from there when the items line up.
		sp, oerr := threemf.Open(path)
		if errors.Is(oerr, mesh.ErrTooLarge) {
			return unreadable(oerr)
		}
		if oerr == nil {
			defer sp.Close()
			// A slicer project: its objects keep their parts and settings. Modifiers,
			// negative parts and support blockers or enforcers are volumes that shape
			// the print, not geometry (Read3MF would merge them into the solid).
			if sp.IsSlicerProject {
				own, err := modelPartsOf(sp)
				if err != nil {
					return unreadable(err)
				}
				if len(own.objects) > 0 {
					for i := range own.objects {
						if o := &own.objects[i]; o.Unnamed {
							o.Name, o.Unnamed = fmt.Sprintf("%s %d", name, i+1), false
						}
					}
					return own, nil
				}
				file.warnings = append(file.warnings, "no object of this slicer project has a model part that can be read as one, so each was added as a single plain mesh: its parts, filaments and settings are lost")
			}
			if sp.IsSlicerProject && len(sp.Items) == len(items) {
				w, d := bedSize(sp.Settings)
				seen := map[int]int{}
				for i, it := range sp.Items {
					if o := sp.Object(it.ObjectID); o != nil && o.Name != "" {
						items[i].Name, items[i].Unnamed = o.Name, false
					}
					// The plate the item sits on gives the origin its file coordinates are
					// measured from (a slicer project lays its plates side by side).
					if pl := sp.PlateOf(it.ObjectID, seen[it.ObjectID]); pl != nil && w > 0 {
						items[i].Origin = threemf.PlateOrigin(pl.Index, len(sp.Plates), w, d)
					}
					seen[it.ObjectID]++
				}
			}
		} else if threemf.HasObjectSettings(path) {
			file.warnings = append(file.warnings, fmt.Sprintf("the file cannot be read as a slicer project (%v): it was added as plain meshes, and any parts, filaments and settings it has are lost", oerr))
		}
		if e != nil {
			return unreadable(e)
		}
		// An object the file does not name (FreeCAD exports carry no names) gets
		// the file name and its place in the file: "bracket 1", "bracket 2".
		for i := range items {
			if items[i].Unnamed {
				items[i].Name, items[i].Unnamed = fmt.Sprintf("%s %d", name, i+1), false
			}
		}
		for _, it := range items {
			file.objects = append(file.objects, fileObject{Placed: it})
		}
		return file, nil
	default:
		return file, invalidf("add_model reads .stl, .obj, .3mf, .step and .stp files", "%q is not a supported model file", path)
	}
	if err != nil {
		return file, invalidf("add_model takes STL, OBJ or 3MF meshes; check the path is absolute and the file is not empty", "%q is not a readable model: %v", path, err)
	}
	return modelFile{objects: []fileObject{{Placed: mesh.Placed{Name: name, Mesh: m}}}}, nil
}

// occupied returns the footprints of the instances on a plate, except the
// given instance.
func (h *handle) occupied(plate, skipObject, skipInstance int) []rect {
	pl := h.p.Plate(plate)
	if pl == nil {
		return nil
	}
	var out []rect
	var heights []float64
	for _, in := range pl.Instances {
		if in.ObjectID == skipObject && in.InstanceID == skipInstance {
			continue
		}
		o := h.p.Object(in.ObjectID)
		items := h.p.ItemsOf(in.ObjectID)
		if o == nil || in.InstanceID < 0 || in.InstanceID >= len(items) {
			continue
		}
		m, err := h.objectMesh(o)
		if err != nil {
			continue
		}
		if b, ok := bboxOf(m, h.itemT(in.ObjectID, in.InstanceID)); ok {
			out = append(out, footprint(b))
			heights = append(heights, float64(b.Max[2]))
		}
	}
	h.takenHeights = heights // aligned with the result, for findSpot
	return out
}

// findSpot looks for a place for a w by d footprint on a plate: the free spot
// nearest the bed centre, spiralling outward (margin from the edge, gap to
// the other objects, wipe tower kept free). It returns the centre.
//
// The candidates are the combinations of a left edge from xs and a bottom edge
// from ys. They are visited nearest to the bed centre first without building
// or sorting all of them: xs and ys are sorted by their own distance from the
// centre, and a heap walks the grid of pairs outward, so a free spot is found
// after looking at a few more candidates than there are objects around the
// centre. Obstacles sit in a grid, so one candidate costs a few cell lookups.
func (h *handle) findSpot(plate int, w, d float64, taken []rect) (cx, cy float64, ok bool) {
	usable := h.geometry().rect()
	usable = rect{usable.x0 + PlacementMargin, usable.y0 + PlacementMargin, usable.x1 - PlacementMargin, usable.y1 - PlacementMargin}
	obstacles := append([]rect(nil), taken...)
	if t, has := h.towerRect(plate); has {
		obstacles = append(obstacles, t)
	}
	// Objects printed one after another keep the printer's clearance between them.
	gap := math.Max(PlacementGap, h.seqGap(plate))
	// By object, an object taller than the rod height cannot share a Y band with
	// another one (the slicer's too-tall rule): keep the bands apart.
	byObject := h.plateSequence(plate) == "by object"
	rod := cfgFloat(h, "extruder_clearance_height_to_rod", 1e9)
	half := math.Max(0, (gap-1)/2)
	tallNew := byObject && h.placeHeight > rod
	heights := h.takenHeights
	var bands []rect // the obstacles whose Y band a candidate must keep clear
	if byObject {
		for i, t := range taken {
			if tallNew || (i < len(heights) && len(heights) == len(taken) && heights[i] > rod) {
				bands = append(bands, t)
			}
		}
	}
	rodOK := func(c rect) bool {
		for _, t := range bands {
			if c.y0 < t.y1+half && t.y0 < c.y1+half {
				return false
			}
		}
		return true
	}
	ccx, ccy := (usable.x0+usable.x1)/2, (usable.y0+usable.y1)/2
	// Candidate left and bottom edges: the bed centre, the usable edges, and
	// the spots touching each obstacle's clearance zone on either side.
	xs := []float64{ccx - w/2, usable.x0, usable.x1 - w}
	ys := []float64{ccy - d/2, usable.y0, usable.y1 - d}
	for _, r := range obstacles {
		xs = append(xs, r.x1+gap, r.x0-gap-w)
		ys = append(ys, r.y1+gap, r.y0-gap-d)
	}
	sx, sy := sortedEdges(xs, w, ccx), sortedEdges(ys, d, ccy)
	grid := newRectGrid(obstacles, gap-1e-6, usable)
	// The heap holds, for every row of the y list, the next x to try.
	type item struct {
		i, j int // index in sy, sx
		dist float64
	}
	less := func(a, b item) bool {
		if a.dist != b.dist {
			return a.dist < b.dist
		}
		if sy[a.i].orig != sy[b.i].orig {
			return sy[a.i].orig < sy[b.i].orig
		}
		return sx[a.j].orig < sx[b.j].orig
	}
	var heap []item
	push := func(it item) {
		heap = append(heap, it)
		for k := len(heap) - 1; k > 0; {
			p := (k - 1) / 2
			if !less(heap[k], heap[p]) {
				break
			}
			heap[k], heap[p] = heap[p], heap[k]
			k = p
		}
	}
	pop := func() item {
		top := heap[0]
		last := len(heap) - 1
		heap[0] = heap[last]
		heap = heap[:last]
		for k := 0; ; {
			l, r, m := 2*k+1, 2*k+2, k
			if l < len(heap) && less(heap[l], heap[m]) {
				m = l
			}
			if r < len(heap) && less(heap[r], heap[m]) {
				m = r
			}
			if m == k {
				break
			}
			heap[k], heap[m] = heap[m], heap[k]
			k = m
		}
		return top
	}
	distOf := func(i, j int) float64 { return math.Hypot(sx[j].off, sy[i].off) }
	// Only the first column of each row starts in the heap; a popped item adds
	// the next one to its right. That visits the pairs in increasing distance.
	for i := range sy {
		push(item{i, 0, distOf(i, 0)})
	}
	for len(heap) > 0 && len(sx) > 0 {
		it := pop()
		if it.j+1 < len(sx) {
			push(item{it.i, it.j + 1, distOf(it.i, it.j+1)})
		}
		x, y := sx[it.j].v, sy[it.i].v
		c := rect{x, y, x + w, y + d}
		if !usable.contains(c) || !rodOK(c) || grid.hits(c) {
			continue
		}
		return x + w/2, y + d/2, true
	}
	return 0, 0, false
}

// rectGrid finds rectangles by position: each one, grown by a margin, is listed
// in every cell it touches.
type rectGrid struct {
	cell  float64
	cells map[[2]int][]rect
}

func newRectGrid(rs []rect, grow float64, clip rect) *rectGrid {
	g := &rectGrid{cell: 25, cells: map[[2]int][]rect{}}
	for _, r := range rs {
		r = r.inflate(grow)
		// Only the part inside the clip rectangle can be asked about: a huge
		// obstacle (a bad bounding box) must not fill millions of cells.
		x0, x1 := math.Max(r.x0, clip.x0), math.Min(r.x1, clip.x1)
		y0, y1 := math.Max(r.y0, clip.y0), math.Min(r.y1, clip.y1)
		if x0 > x1 || y0 > y1 {
			continue
		}
		for ix := g.at(x0); ix <= g.at(x1); ix++ {
			for iy := g.at(y0); iy <= g.at(y1); iy++ {
				k := [2]int{ix, iy}
				g.cells[k] = append(g.cells[k], r)
			}
		}
	}
	return g
}

func (g *rectGrid) at(v float64) int { return int(math.Floor(v / g.cell)) }

// hits reports whether c overlaps any rectangle of the grid.
func (g *rectGrid) hits(c rect) bool {
	for ix := g.at(c.x0); ix <= g.at(c.x1); ix++ {
		for iy := g.at(c.y0); iy <= g.at(c.y1); iy++ {
			for _, r := range g.cells[[2]int{ix, iy}] {
				if c.overlaps(r) {
					return true
				}
			}
		}
	}
	return false
}

// modelPartsOf builds one fileObject per printable build item of a slicer project
// in file coordinates, with the origin of its plate. Its Mesh is the normal
// (model) parts only. A part that cannot be read is left out, and so is an object
// without a model part. With no objects the caller falls back to the plain 3MF
// reader. A mesh over the size limit is an error.
func modelPartsOf(sp *threemf.Project) (file modelFile, err error) {
	w, d := bedSize(sp.Settings)
	file.warnings = unreadData(sp)
	seen := map[int]int{}
	for _, it := range sp.Items {
		inst := seen[it.ObjectID]
		seen[it.ObjectID]++
		if !it.Printable {
			continue
		}
		o := sp.Object(it.ObjectID)
		if o == nil {
			o = &threemf.Object{ID: it.ObjectID} // an instance of nothing
		}
		parts, skipped, err := fileParts(sp, o, it.Transform)
		if err != nil {
			return modelFile{}, err
		}
		if len(parts) == 0 {
			name := strconv.Quote(o.Name)
			if o.Name == "" {
				name = strconv.Itoa(o.ID)
			}
			text := fmt.Sprintf("object %s was left out: it has no model part that can be read", name)
			if len(skipped) > 0 {
				text += " (" + strings.Join(skipped, "; ") + ")"
			}
			if l := (leftObject{o.Name, text}); !slices.Contains(file.left, l) {
				file.left = append(file.left, l)
			}
			continue
		}
		merged := &mesh.Mesh{}
		for _, p := range parts {
			if p.subtype == threemf.SubtypeNormal {
				merged.Append(p.mesh)
			}
		}
		pl := fileObject{Placed: mesh.Placed{Name: o.Name, Mesh: merged, Unnamed: o.Name == ""}, parts: parts, from: settingsOf(sp, o)}
		pl.from.skipped = skipped
		if plate := sp.PlateOf(it.ObjectID, inst); plate != nil && w > 0 {
			pl.Origin = threemf.PlateOrigin(plate.Index, len(sp.Plates), w, d)
		}
		file.objects = append(file.objects, pl)
	}
	return file, nil
}

// bedSize is the width and depth of the printable area in whole millimetres
// (0 when the settings do not say), as the plate layout uses it.
func bedSize(cfg *threemf.Config) (w, d float64) {
	if cfg == nil {
		return 0, 0
	}
	b := bedOf(cfg)
	return math.Round(b.X1 - b.X0), math.Round(b.Y1 - b.Y0)
}

func linearFor(scale [3]float64, rot [3]float64) mesh.Matrix {
	return mesh.Compose(mesh.Scale(scale[0], scale[1], scale[2]), eulerMatrix(rot[0], rot[1], rot[2]))
}

func orOne(v float64) float64 {
	if v == 0 {
		return 1
	}
	return v
}

// AddModel adds one or more objects from a model file.
func (s *Store) AddModel(ref string, req AddModelRequest) (*AddModelResult, error) {
	var (
		file  modelFile
		items []fileObject
		step  *stepconv.Result
		err   error
	)
	if isSTEP(req.Path) {
		items, step, err = s.loadSTEP(req.Ctx, req.Path)
	} else {
		file, err = loadModel(req.Path)
		items = file.objects
	}
	if err != nil {
		return nil, err
	}
	if len(req.Objects) > 0 {
		if items, file.left, err = pickObjects(file, req.Objects, req.Path); err != nil {
			return nil, err
		}
	}
	if len(req.Names) > 0 && len(req.Names) != len(items) {
		var have []string
		for _, it := range items {
			have = append(have, it.Name)
		}
		return nil, invalidf("give one name per object, in file order: "+strings.Join(have, "; "), "names has %d entries but %d object(s) are taken from the file", len(req.Names), len(items))
	}
	for i, n := range req.Names {
		if strings.TrimSpace(n) == "" {
			return nil, invalidf("every name needs text", "name %d is empty", i+1)
		}
		items[i].Name = strings.TrimSpace(n)
	}
	copies := req.Copies
	if copies == 0 {
		copies = 1
	}
	if req.KeepPositions && (req.X != nil || req.Y != nil || copies > 1) {
		return nil, invalidf("keep_positions places every object where the file has it: leave out position and copies", "keep_positions cannot go with position or copies above 1")
	}
	if copies < 1 {
		return nil, invalidf("give copies of 1 or more", "copies must be at least 1")
	}
	if (req.X != nil || req.Y != nil) && (copies > 1 || len(items) > 1) {
		return nil, invalidf("add the models one at a time, or leave x and y out for automatic placement", "x and y place one object; %d objects were requested", copies*len(items))
	}
	if (req.X == nil) != (req.Y == nil) {
		return nil, invalidf("give both x and y, or neither", "x and y go together")
	}
	// Factors are above 0: ScaleAll 0 means "not given", and an array with any
	// axis given needs every axis above 0 (a zero axis would flatten the model).
	if req.ScaleAll < 0 {
		return nil, invalidf("scale factors must be above 0", "scale %g is not valid", req.ScaleAll)
	}
	if req.Scale != [3]float64{} {
		for _, v := range req.Scale {
			if v <= 0 {
				return nil, invalidf("scale factors must be above 0", "scale %g is not valid", v)
			}
		}
	}
	res := &AddModelResult{STEP: step, Warnings: file.warnings}
	for _, l := range file.left {
		res.Warnings = append(res.Warnings, l.why)
	}
	if step != nil {
		res.Warnings = append(res.Warnings, step.Warnings...)
	}
	var addedIDs []int
	err = s.write(ref, func(h *handle) error {
		h.what = "added a model"
		if req.Path != "" {
			h.what = "added " + filepath.Base(req.Path)
		}
		cfg, err := h.cfg()
		if err != nil {
			return err
		}
		nfil := len(cfg.List("filament_settings_id"))
		if slot := req.Filament; slot < 0 || slot > nfil {
			return invalidf(fmt.Sprintf("use a filament from 1 to %d", nfil), "the project has %d filament(s); filament %d does not exist", nfil, slot)
		}
		var errs keyErrors
		ov := map[string]string{}
		for _, key := range sortedValueKeys(req.Overrides) {
			v := req.Overrides[key]
			if v == nil {
				errs.add(key, "needs a value")
				continue
			}
			if o, ok := h.validate(key, v, catalog.ScopeObject, false, &errs); ok {
				ov[key] = objectValue(o, v)
			}
		}
		if err := errs.err("call describe_setting for the valid values of a setting"); err != nil {
			return err
		}
		plateFor := req.Plate
		if plateFor != 0 && h.p.Plate(plateFor) == nil {
			return notFoundf("call get_project to see the plates", "project %s has no plate %d", h.id, plateFor)
		}
		// add puts one object on a plate, its transform relative to the plate.
		add := func(a newObject, T mesh.Matrix, plate int) (int, error) {
			abs := h.absolute(T, plate)
			o, err := h.addPlaced(threemf.ObjectSpec{Name: a.name, Mesh: a.m, Transform: &abs, Plate: plate}, a.own)
			if err != nil {
				return 0, invalidf("", "adding %q failed: %v", a.name, err)
			}
			for _, key := range sortedKeys(keysOf(ov)) {
				if err := h.p.SetObjectOverride(o.ID, key, ov[key]); err != nil {
					return 0, errf(CodeInternal, "", "%v", err)
				}
			}
			if err := h.addRanges(o, a.own.ranges); err != nil {
				return 0, errf(CodeInternal, "", "%v", err)
			}
			addedIDs = append(addedIDs, o.ID)
			h.touchPlate(plate)
			return o.ID, nil
		}
		// The objects placed automatically so far, and from the first one that does
		// not fit as a box (full) the ones that are still to be placed.
		var auto, rest []newObject
		var full *Error
		total := copies * len(items)
		where := "any plate"
		if plateFor != 0 {
			where = fmt.Sprintf("plate %d", plateFor)
		}
		// refuse is the answer when not everything fits; found is how many do, or 0
		// when that was not worked out.
		refuse := func(found int) error {
			if total == 1 {
				return full
			}
			kept := req.Rotation != [3]float64{} || req.KeepRotation
			byLayer := slices.ContainsFunc(h.p.Plates, func(pl *threemf.Plate) bool {
				return (plateFor == 0 || pl.Index == plateFor) && h.plateSequence(pl.Index) != "by object"
			})
			for i, a := range rest {
				if i > 0 && a.m == rest[i-1].m || !h.tooLarge(part{a.m, a.l, a.boxed}, byLayer && !kept) {
					continue
				}
				b, _ := bboxOf(a.m, a.l)
				s := size3(b)
				return conflictf("scale it down, or leave it out", "%s (%.1f x %.1f mm) does not fit on %s, even an empty one, with a %g mm margin to the bed edge", a.name, s[0], s[1], where, PlacementMargin)
			}
			e := *full
			e.Message = fmt.Sprintf("the %d objects do not all fit on %s with a %g mm gap between objects and a %g mm margin to the bed edge", total, where, PlacementGap, PlacementMargin)
			if found > 0 {
				e.Message += fmt.Sprintf(": there is room for %d of them", found)
			}
			if byLayer && kept {
				e.Hint = "leave rotation out if the copies may be turned about Z, or " + e.Hint
			}
			return &e
		}
		var owns []carried // of the items
		for i, it := range items {
			base := req.Name
			if len(req.Names) > 0 {
				base = req.Names[i]
			}
			if base == "" {
				base = it.Name
			}
			if base == "" {
				base = strings.TrimSuffix(filepath.Base(req.Path), filepath.Ext(req.Path))
			}
			L := linearFor([3]float64{orOne(req.Scale[0]) * orOne(req.ScaleAll), orOne(req.Scale[1]) * orOne(req.ScaleAll), orOne(req.Scale[2]) * orOne(req.ScaleAll)}, req.Rotation)
			if req.LayFlat {
				if rot, ok := mesh.LayFlat(it.Mesh.Transformed(L)); ok {
					L = L.Then(rot)
				} else {
					res.Warnings = append(res.Warnings, fmt.Sprintf("%s: no flat face was found to lay it on", base))
				}
			}
			bb, ok := bboxOf(it.Mesh, L)
			if !ok {
				return invalidf("", "%q holds no triangles", base)
			}
			if g := mesh.GuessUnits(bb); g.Suspicious {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s", base, g.Reason))
			}
			own, notes, clashes := h.carry(it, L, req.Filament, nfil)
			owns = append(owns, own)
			for i, n := range notes {
				notes[i] = fmt.Sprintf("%s: %s", base, n)
			}
			for _, n := range append(notes, clashes...) { // the same for every instance, the clashes for every object
				if !slices.Contains(res.Warnings, n) {
					res.Warnings = append(res.Warnings, n)
				}
			}
			boxed := h.boxed(own, ov)
			size := size3(bb)
			c := center3(bb)
			for k := 0; k < copies; k++ {
				name := base
				if copies > 1 {
					name = fmt.Sprintf("%s_%d", base, k+1)
				}
				z := 0.0
				if req.Z != nil {
					z = *req.Z
				}
				fresh := newObject{name: name, m: it.Mesh, own: own, boxed: boxed, l: L.Then(mesh.Translate(0, 0, z-float64(bb.Min[2])))}
				if full != nil {
					if rest = append(rest, fresh); len(rest) > maxPacked {
						return refuse(0)
					}
					continue
				}
				plate := plateFor
				var cx, cy float64
				if req.X != nil || req.KeepPositions {
					cx, cy = c[0]-it.Origin[0], c[1]-it.Origin[1] // keep_positions: the file's own XY, plate relative
					if req.X != nil {
						cx, cy = *req.X, *req.Y
					}
					if plate == 0 {
						plate = 1
					}
					if r := (rect{cx - size[0]/2, cy - size[1]/2, cx + size[0]/2, cy + size[1]/2}); !h.geometry().rect().contains(r) {
						res.Warnings = append(res.Warnings, fmt.Sprintf("%s is not fully inside the printable area at (%g, %g)", name, cx, cy))
					}
				} else {
					plates := []int{plate}
					if plate == 0 {
						plates = plates[:0]
						for _, pl := range h.p.Plates {
							plates = append(plates, pl.Index)
						}
					}
					placed := false
					for _, pi := range plates {
						h.placeHeight = size[2]
						if x, y, ok := h.findSpot(pi, size[0], size[1], h.occupied(pi, -1, -1)); ok {
							plate, cx, cy, placed = pi, x, y, true
							break
						}
					}
					if !placed {
						full = conflictf("add a plate with manage_plates, remove objects, or scale the model down",
							"%s (%.1f x %.1f mm) does not fit on %s with a %g mm gap between objects and a %g mm margin to the bed edge", name, size[0], size[1], where, PlacementGap, PlacementMargin)
						rest = append(rest, fresh)
						continue
					}
				}
				fresh.plate = plate
				fresh.l = fresh.l.Then(mesh.Translate(cx-c[0], cy-c[1], 0))
				if fresh.id, err = add(fresh, fresh.l, plate); err != nil {
					return err
				}
				auto = append(auto, fresh)
			}
		}
		if req.Filament == 0 {
			if text := h.rolesBehind(items, owns, ov); text != "" {
				res.Warnings = append(res.Warnings, text)
			}
		}
		if full == nil {
			return nil
		}
		// Not all fit as boxes: pack the outlines of the objects of this call, around
		// what was there before, one plate after another.
		var plates []int
		for _, pl := range h.p.Plates {
			if plateFor == 0 || pl.Index == plateFor {
				plates = append(plates, pl.Index)
			}
		}
		// Each object keeps a circle as wide as the gap to itself, so more than this
		// never fit.
		u := h.geometry().rect().inflate(PlacementGap/2 - PlacementMargin)
		if room := (u.x1 - u.x0) * (u.y1 - u.y0) / (math.Pi * PlacementGap * PlacementGap / 4); float64(len(rest)) > room*float64(len(plates)) {
			return refuse(0)
		}
		// What one plate leaves of the work limit is for the next ones.
		left, outlines := maxPackWork, &shapes{limit: maxShapeWork}
		var turns []ObjectMove
		for i, plate := range plates {
			if len(rest) == 0 {
				break
			}
			var on []newObject
			for _, a := range auto {
				if a.plate == plate {
					on = append(on, a)
				}
			}
			if h.plateSequence(plate) == "by object" { // the boxes count: go on with the ones after the first that did not fit
				var out []newObject
				for i, a := range rest {
					if n := len(out); i > 0 && n > 0 && out[n-1].m == a.m && rest[i-1].m == a.m {
						out = append(out, a) // as large as the one before
						continue
					}
					b, _ := bboxOf(a.m, a.l)
					s, c := size3(b), center3(b)
					h.placeHeight = s[2]
					x, y, ok := h.findSpot(plate, s[0], s[1], h.occupied(plate, -1, -1))
					if !ok {
						out = append(out, a)
						continue
					}
					if _, err := add(a, a.l.Then(mesh.Translate(x-c[0], y-c[1], 0)), plate); err != nil {
						return err
					}
				}
				rest = out
				continue
			}
			had := len(on)
			on = append(on, rest...)
			spots, placed, work := h.packNew(plate, on, had, req.Rotation == [3]float64{} && !req.KeepRotation, left/(len(plates)-i), outlines)
			left -= work
			if !slices.Contains(placed[min(had, len(placed)):], true) {
				continue
			}
			rest = nil
			for i, a := range on {
				if !placed[i] {
					rest = append(rest, a)
					continue
				}
				T := spots[i].apply(a.l)
				turns = append(turns, ObjectMove{Name: a.name, Turned: spots[i].turn})
				if a.id != 0 { // the project may hold the mesh in another frame: turn and move what is there
					was, now := turned(a.l, spots[i].turn), turned(h.itemT(a.id, 0), spots[i].turn)
					now[9] += T[9] - was[9]
					now[10] += T[10] - was[10]
					err = h.setItemT(a.id, 0, now)
				} else {
					_, err = add(a, T, plate)
				}
				if err != nil {
					return err
				}
			}
		}
		if len(rest) > 0 {
			return refuse(total - len(rest))
		}
		if text := turnedText(turns); text != "" {
			res.Warnings = append(res.Warnings, text)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.read(ref, func(h *handle) error {
		var ierr error
		res.Info, ierr = h.info()
		for _, id := range addedIDs {
			for _, oi := range res.Info.Objects {
				if oi.ID == id {
					res.Added = append(res.Added, oi)
				}
			}
		}
		return ierr
	})
	return res, err
}

// newObject is an object add_model is placing: its rotation, scale and height in
// l. The ones that are in the project already have an id and a plate.
type newObject struct {
	name  string
	m     *mesh.Mesh
	own   carried
	boxed bool // it takes the room of its whole box
	l     mesh.Matrix
	id    int
	plate int
}

// maxPacked is how many objects add_model packs by outline at most.
const maxPacked = 20_000

// packNew packs new objects by outline on a plate, around the ones that were
// there before: the first must of them, and as many of the others as it can. It
// also returns the work that took.
func (h *handle) packNew(plate int, on []newObject, must int, mayTurn bool, limit int, outlines *shapes) ([]spot, []bool, int) {
	fresh := map[int]bool{}
	for _, a := range on {
		fresh[a.id] = true // 0 for the ones without an id, which no object has
	}
	pk := h.packerFor(plate, h.fixedParts(plate, func(object, _ int) bool { return fresh[object] }))
	if pk == nil {
		return nil, nil, 0
	}
	pk.limit, pk.shapes = limit, outlines
	parts := make([]part, len(on))
	for i, a := range on {
		parts[i] = part{a.m, linear(a.l), a.boxed}
	}
	spots, placed := pk.packMost(parts, must, mayTurn)
	return spots, placed, pk.work
}

func keysOf(m map[string]string) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// UpdateObjectRequest is update_object. Nil fields are left as they are.
type UpdateObjectRequest struct {
	Object   string
	Instance int // 0 based, default the first
	Name     *string
	// X, Y move the centre of the bounding box, Z the lowest point.
	X, Y, Z *float64
	// Rotation is absolute Euler degrees (X, then Y, then Z); Scale absolute
	// per axis factors; ScaleAll sets all three axes to one factor.
	Rotation *[3]float64
	Scale    *[3]float64
	ScaleAll *float64
	LayFlat  bool
	Filament *int
	// Plate moves the instance to another plate (placed automatically unless
	// x and y are given).
	Plate *int
}

// UpdateObjectResult reports an object change.
type UpdateObjectResult struct {
	Info     *Info
	Object   ObjectInfo
	Warnings []string
}

// UpdateObject renames, moves, rotates, scales, lays flat, re-assigns the
// filament of, or moves to another plate one instance of an object.
func (s *Store) UpdateObject(ref string, req UpdateObjectRequest) (*UpdateObjectResult, error) {
	res := &UpdateObjectResult{}
	var objectID int
	err := s.write(ref, func(h *handle) error {
		h.what = "changed object " + req.Object
		o, err := h.objectByRef(req.Object)
		if err != nil {
			return err
		}
		objectID = o.ID
		items := h.p.ItemsOf(o.ID)
		if req.Instance < 0 || req.Instance >= len(items) {
			return notFoundf("", "object %q has %d instance(s); instance %d does not exist", o.Name, len(items), req.Instance)
		}
		m, err := h.objectMesh(o)
		if err != nil {
			return invalidf("", "object %q has no usable geometry: %v", o.Name, err)
		}
		cur := h.itemT(o.ID, req.Instance)
		if req.Name != nil {
			if strings.TrimSpace(*req.Name) == "" {
				return invalidf("give a name with at least one character", "the name cannot be empty")
			}
			if err := h.p.RenameObject(o.ID, *req.Name); err != nil {
				return threemfError(err)
			}
		}
		if req.Filament != nil {
			cfg, cerr := h.cfg()
			if cerr != nil {
				return cerr
			}
			n := len(cfg.List("filament_settings_id"))
			if *req.Filament < 1 || *req.Filament > n {
				return invalidf(fmt.Sprintf("use a filament from 1 to %d", n), "the project has %d filament(s); filament %d does not exist", n, *req.Filament)
			}
			if err := h.p.SetObjectOverride(o.ID, "extruder", strconv.Itoa(*req.Filament)); err != nil {
				return errf(CodeInternal, "", "%v", err)
			}
			h.touchObject(o.ID)
		}
		scale, rot := decompose(cur)
		linearChanged := req.Rotation != nil || req.Scale != nil || req.ScaleAll != nil || req.LayFlat
		if req.Rotation != nil {
			rot = *req.Rotation
		}
		if req.Scale != nil {
			for i, v := range req.Scale {
				if v <= 0 {
					return invalidf("scale factors must be above 0", "scale %g is not valid", v)
				}
				scale[i] = v
			}
		}
		if req.ScaleAll != nil {
			if *req.ScaleAll <= 0 {
				return invalidf("scale factors must be above 0", "scale %g is not valid", *req.ScaleAll)
			}
			scale = [3]float64{*req.ScaleAll, *req.ScaleAll, *req.ScaleAll}
		}
		L := linear(cur)
		if linearChanged {
			L = linearFor(scale, rot)
			if req.LayFlat {
				if r, ok := mesh.LayFlat(m.Transformed(L)); ok {
					L = L.Then(r)
				} else {
					res.Warnings = append(res.Warnings, "no flat face was found to lay the object on")
				}
			}
		}
		oldB, ok := bboxOf(m, cur)
		if !ok {
			return invalidf("", "object %q has no geometry", o.Name)
		}
		newB, _ := bboxOf(m, L)
		oc := center3(oldB)
		cx, cy := oc[0], oc[1]
		z := float64(oldB.Min[2])
		if linearChanged && req.LayFlat && req.Z == nil {
			z = 0
		}
		if req.X != nil {
			cx = *req.X
		}
		if req.Y != nil {
			cy = *req.Y
		}
		if req.Z != nil {
			z = *req.Z
		}
		curPlate := 0
		if pl := h.p.PlateOf(o.ID, req.Instance); pl != nil {
			curPlate = pl.Index
		}
		target := curPlate
		if req.Plate != nil && *req.Plate != curPlate {
			if h.p.Plate(*req.Plate) == nil {
				return notFoundf("call get_project to see the plates", "project %s has no plate %d", h.id, *req.Plate)
			}
			target = *req.Plate
			if req.X == nil && req.Y == nil {
				sz := size3(newB)
				x, y, fits := h.spotFor(target, o, req.Instance, m, L)
				if !fits {
					return conflictf("make room on that plate, or give x and y", "%q (%.1f x %.1f mm) does not fit on plate %d", o.Name, sz[0], sz[1], target)
				}
				cx, cy = x, y
			}
			if err := h.p.MoveInstance(o.ID, req.Instance, target); err != nil {
				return errf(CodeInternal, "", "%v", err)
			}
			h.touchPlate(curPlate)
			h.touchPlate(target)
		}
		nc := center3(newB)
		T := L
		T[9], T[10], T[11] = cx-nc[0], cy-nc[1], z-float64(newB.Min[2])
		if req.X != nil || req.Y != nil || req.Z != nil || linearChanged || target != curPlate {
			if T != cur || target != curPlate { // a moved instance always gets the origin of its new plate
				if err := h.setItemT(o.ID, req.Instance, T); err != nil {
					return errf(CodeInternal, "", "%v", err)
				}
			}
		}
		h.touchObject(o.ID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.read(ref, func(h *handle) error {
		var ierr error
		res.Info, ierr = h.info()
		for _, oi := range res.Info.Objects {
			if oi.ID == objectID {
				res.Object = oi
			}
		}
		return ierr
	})
	return res, err
}

// RemoveObject removes an object with all its instances.
func (s *Store) RemoveObject(ref, object string) (*Info, error) {
	err := s.write(ref, func(h *handle) error {
		h.what = "removed object " + object
		o, err := h.objectByRef(object)
		if err != nil {
			return err
		}
		h.touchObject(o.ID)
		if err := h.p.RemoveObject(o.ID); err != nil {
			return errf(CodeInternal, "", "%v", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var info *Info
	err = s.read(ref, func(h *handle) error {
		var ierr error
		info, ierr = h.info()
		return ierr
	})
	return info, err
}

// Modifier shapes.
const (
	ShapeBox      = "box"
	ShapeCylinder = "cylinder"
	ShapeSphere   = "sphere"
)

// ModifierRequest is add_modifier: a shaped volume inside an object that
// changes the settings there (or blocks or forces supports, or cuts).
type ModifierRequest struct {
	Object string
	// Subtype is modifier (default), negative, support_blocker or support_enforcer.
	Subtype string
	Name    string
	// Shape is box, cylinder or sphere. Size is the extent in mm along bed X, Y
	// and Z (a cylinder uses X as its diameter and Z as its height, a sphere X
	// as its diameter).
	Shape string
	Size  [3]float64
	// X, Y, Z place the centre of the shape on the bed (default: the centre of
	// the object).
	X, Y, Z *float64
	// Settings are the part overrides of a modifier.
	Settings map[string]any
	// Rotation turns the shape about its centre before it is placed: Euler degrees
	// applied about X, then Y, then Z of the bed.
	Rotation [3]float64
	// Relative places the shape relative to the centre of the object's bounding box
	// (mm, in the frame of its plate), resolved under the project lock (a concurrent move cannot race), with the
	// object found by the same case insensitive name rule as everywhere. It wins
	// over X, Y and Z.
	Relative *[3]float64
}

// ModifierResult reports the new part.
type ModifierResult struct {
	Info   *Info
	PartID int
}

var subtypeNames = map[string]string{
	"modifier": threemf.SubtypeModifier, "negative": threemf.SubtypeNegative, "negative_part": threemf.SubtypeNegative,
	"support_blocker": threemf.SubtypeSupportBlocker, "support_enforcer": threemf.SubtypeSupportEnforcer,
}

// AddModifier adds a modifier volume to an object.
func (s *Store) AddModifier(ref string, req ModifierRequest) (*ModifierResult, error) {
	res := &ModifierResult{}
	err := s.write(ref, func(h *handle) error {
		h.what = "added a modifier to " + req.Object
		o, err := h.objectByRef(req.Object)
		if err != nil {
			return err
		}
		subtype := req.Subtype
		if subtype == "" {
			subtype = "modifier"
		}
		st, ok := subtypeNames[subtype]
		if !ok {
			return invalidf("subtypes: modifier, negative, support_blocker, support_enforcer", "%q is not a part subtype", req.Subtype)
		}
		if req.Size[0] <= 0 || (req.Shape != ShapeSphere && req.Size[2] <= 0) || (req.Shape != ShapeCylinder && req.Shape != ShapeSphere && req.Size[1] <= 0) {
			return invalidf("give size as [x, y, z] in mm; a cylinder uses [diameter, -, height], a sphere [diameter]", "the modifier size %v is not valid", req.Size)
		}
		var shape *mesh.Mesh
		switch req.Shape {
		case ShapeBox, "":
			shape = mesh.Box(req.Size[0], req.Size[1], req.Size[2])
		case ShapeCylinder:
			shape = mesh.Cylinder(req.Size[0]/2, req.Size[2])
		case ShapeSphere:
			shape = mesh.Sphere(req.Size[0] / 2)
		default:
			return invalidf("shapes: box, cylinder, sphere", "%q is not a modifier shape", req.Shape)
		}
		if st == threemf.SubtypeModifier && len(req.Settings) == 0 {
			return invalidf("give settings: {key: value} the modifier should apply", "a modifier without settings changes nothing")
		}
		if st != threemf.SubtypeModifier && len(req.Settings) > 0 {
			return invalidf("only a modifier carries settings", "a %s part takes no settings", subtype)
		}
		var errs keyErrors
		cfgKV := threemf.KVs{}
		for _, key := range sortedValueKeys(req.Settings) {
			v := req.Settings[key]
			if v == nil {
				errs.add(key, "needs a value")
				continue
			}
			if opt, ok := h.validate(key, v, catalog.ScopePart, false, &errs); ok {
				if isFilamentKey(key) {
					h.checkExtruder(key, opt, v, 0, &errs)
				}
				cfgKV.Set(key, objectValue(opt, v))
			}
		}
		if err := errs.err("call describe_setting for the valid values of a setting"); err != nil {
			return err
		}
		items := h.p.ItemsOf(o.ID)
		if len(items) == 0 {
			return invalidf("", "object %q has no instance", o.Name)
		}
		m, err := h.objectMesh(o)
		if err != nil {
			return invalidf("", "object %q has no usable geometry: %v", o.Name, err)
		}
		itemT := items[0].Transform // scene coordinates: the part lives in the frame of this transform
		b, _ := bboxOf(m, h.itemT(o.ID, 0))
		c := center3(b)
		px, py, pz := c[0], c[1], c[2]
		if req.Relative != nil {
			px, py, pz = c[0]+req.Relative[0], c[1]+req.Relative[1], c[2]+req.Relative[2]
		}
		if req.X != nil {
			px = *req.X
		}
		if req.Y != nil {
			py = *req.Y
		}
		if req.Z != nil {
			pz = *req.Z
		}
		inv, ok := itemT.Inverse()
		if !ok {
			return invalidf("", "object %q has a degenerate transform", o.Name)
		}
		// The shape is axis aligned on the bed; its transform in the object frame
		// undoes the object's own scale and rotation.
		var org [2]float64
		if pl := h.p.PlateOf(o.ID, 0); pl != nil {
			org = h.origin(pl.Index)
		}
		pt := eulerMatrix(req.Rotation[0], req.Rotation[1], req.Rotation[2]).Then(mesh.Translate(px+org[0], py+org[1], pz)).Then(inv)
		name := req.Name
		if name == "" {
			name = subtype
		}
		part, err := h.p.AddPart(o.ID, threemf.PartSpec{Subtype: st, Name: name, Mesh: shape, Transform: &pt, Config: cfgKV})
		if err != nil {
			return invalidf("", "adding the modifier failed: %v", err)
		}
		res.PartID = part.ID
		h.touchObject(o.ID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = s.read(ref, func(h *handle) error {
		var ierr error
		res.Info, ierr = h.info()
		return ierr
	})
	return res, err
}

// pickObjects keeps the objects of a model file that the request names, and
// those of them that cannot be added.
func pickObjects(file modelFile, names []string, path string) (out []fileObject, left []leftObject, err error) {
	if !strings.EqualFold(filepath.Ext(path), ".3mf") {
		return nil, nil, invalidf("objects picks objects out of a .3mf file; leave it out for an STL, OBJ or STEP file", "%q holds a single model, objects does not apply", path)
	}
	for _, want := range names {
		found := false
		var asked []leftObject
		for _, l := range file.left {
			if strings.EqualFold(strings.TrimSpace(l.name), strings.TrimSpace(want)) {
				asked = append(asked, l)
			}
		}
		left = append(left, asked...)
		for _, it := range file.objects {
			if strings.EqualFold(strings.TrimSpace(it.Name), strings.TrimSpace(want)) {
				out = append(out, it)
				found = true
			}
		}
		if !found {
			var have []string
			for _, it := range file.objects {
				have = append(have, it.Name)
			}
			hint := "the file holds: " + strings.Join(have, "; ")
			for _, l := range asked {
				hint += ". " + l.why
			}
			return nil, nil, invalidf(hint, "the 3MF has no object named %q", want)
		}
	}
	return out, left, nil
}

// RemovePartResult reports a removed part.
type RemovePartResult struct {
	Info    *Info
	Part    PartInfo
	Object  string
	Removed string
	// Note says what else changed: the filament of the part left alone moved to
	// the object.
	Note string
}

// RemovePart removes one part (a modifier, negative part, support blocker or
// enforcer, or an extra model part) from an object. The last model part cannot
// go: remove the object instead.
func (s *Store) RemovePart(ref, object, part string) (*RemovePartResult, error) {
	res := &RemovePartResult{}
	err := s.write(ref, func(h *handle) error {
		h.what = "removed part " + part + " of " + object
		o, err := h.objectByRef(object)
		if err != nil {
			return err
		}
		pt, err := h.partByRef(o, part)
		if err != nil {
			return err
		}
		if pt.Subtype == threemf.SubtypeNormal {
			normal := 0
			for _, p := range o.Parts {
				if p.Subtype == threemf.SubtypeNormal {
					normal++
				}
			}
			if normal <= 1 {
				return invalidf("remove the whole object with remove_object", "part %q is the only model part of object %q", pt.Name, o.Name)
			}
		}
		res.Part = PartInfo{ID: pt.ID, Name: pt.Name, Subtype: pt.Subtype}
		res.Object, res.Removed = o.Name, pt.Name
		h.touchObject(o.ID)
		if h.meshes != nil {
			delete(h.meshes, o.ID)
		}
		if err := h.p.RemovePart(o.ID, pt.ID); err != nil {
			return threemfError(err)
		}
		// One part left: the importer would erase its own filament, so it moves to the object.
		if len(o.Parts) == 1 {
			if v := o.Parts[0].Config.Value("extruder"); v != "" {
				if n := atoi0(v); n > 0 {
					if err := h.p.SetObjectOverride(o.ID, "extruder", strconv.Itoa(n)); err != nil {
						return errf(CodeInternal, "", "%v", err)
					}
					res.Note = fmt.Sprintf("object %q has one part left, which kept its own filament %d: Creality Print keeps the filament of a single part on the object, so it was moved there", o.Name, n)
				}
				if _, err := h.p.DeletePartOverride(o.ID, o.Parts[0].ID, "extruder"); err != nil {
					return errf(CodeInternal, "", "%v", err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	res.Info, err = s.info(ref)
	return res, err
}

// edge is one candidate left or bottom edge of a footprint.
type edge struct {
	v    float64
	off  float64 // distance of the footprint centre from the bed centre, on this axis
	orig int     // position in the unsorted list: the tie break the old full sort had
}

// sortedEdges orders candidate edges by how far the footprint centre is from the
// bed centre. Equal edges give the same candidates: the first of each value is
// kept, so a grid of copies (the same few columns and rows over and over) costs
// little. Only bit-identical values are equal: two edges a fraction of a micron
// apart are different candidates, and one of them may be the free one.
func sortedEdges(vs []float64, size, centre float64) []edge {
	seen := map[uint64]bool{}
	var out []edge
	for i, v := range vs {
		k := math.Float64bits(v)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, edge{v, math.Abs(v + size/2 - centre), i})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].off != out[j].off {
			return out[i].off < out[j].off
		}
		return out[i].orig < out[j].orig
	})
	return out
}

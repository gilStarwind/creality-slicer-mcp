package projects

import (
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

// Packing by outline: the second try of the automatic placement, for objects
// that do not fit side by side as boxes. The objects keep PlacementGap between
// their outlines, PlacementMargin to the bed edge, and with their whole box stay
// clear of the prime tower and the excluded area of the bed. Everything is
// counted in cells and tried in a fixed order, so equal input gives equal output.

// part is one object the packing places: its geometry, rotation and scale. A
// boxed one takes the room of its whole bounding box.
type part struct {
	m     *mesh.Mesh
	l     mesh.Matrix
	boxed bool
}

// spot is where a part goes: turned about Z by turn degrees, then moved.
type spot struct{ turn, dx, dy float64 }

// apply is the transform of a part at its spot; the height stays.
func (s spot) apply(t mesh.Matrix) mesh.Matrix {
	z := t[11]
	t = turned(linear(t), s.turn)
	t[9], t[10], t[11] = s.dx, s.dy, z
	return t
}

// turned is a transform followed by a rotation about Z, exact for right angles.
func turned(t mesh.Matrix, degrees float64) mesh.Matrix {
	if degrees == 0 {
		return t
	}
	r := mesh.RotateZ(degrees * deg)
	if math.Mod(degrees, 90) == 0 {
		for i := range r {
			r[i] = math.Round(r[i])
		}
	}
	return t.Then(r)
}

// maxPackWork limits how many places one packing tries, counted in rows of cells
// compared; it is the same on every computer, unlike a time limit.
const maxPackWork = 400_000_000

// maxShapeWork limits how many outlines one call works out, counted in triangles:
// with many different fine meshes the smaller turns are left out.
const maxShapeWork = 60_000_000

// shapeCells is how many cells of an outline take as long as one triangle.
const shapeCells = 40

// packer is the free area of a plate.
type packer struct {
	usable rect
	gap    float64
	limit  int    // on work
	keep   []rect // kept free by the box of every part, the gap included
	pad    int    // cells around the usable area
	bed    *mask  // what the objects that stay where they are take, the gap included
	work   int
	shapes *shapes
}

// shapes are the outlines worked out so far. Packings with the same usable area
// and gap may share them.
type shapes struct {
	kinds []*kind
	limit int // on work
	work  int
}

func newPacker(usable rect, gap float64) *packer {
	p := &packer{usable: usable, gap: gap, limit: maxPackWork, pad: gapCells(gap) + 1, shapes: &shapes{limit: maxShapeWork}}
	cells := func(v float64) int { return max(0, int(math.Ceil(v/outlineCell))) + 2*p.pad }
	p.bed = newMask(cells(usable.x1-usable.x0), cells(usable.y1-usable.y0))
	return p
}

// block keeps the parts away from objects that stay where they are; their
// transforms are relative to the plate.
func (p *packer) block(fixed []part) {
	if len(fixed) == 0 {
		return
	}
	// An open mesh counts as its box here: its holes may be cut by the edge of the bed.
	x, y := p.usable.x0-float64(p.pad)*outlineCell, p.usable.y0-float64(p.pad)*outlineCell
	taken := newMask(p.bed.w, p.bed.h)
	for _, f := range fixed {
		if !f.boxed && solidityOf(f.m) == closed {
			taken.fillMesh(f.m, f.l, x, y)
		} else if b, ok := bboxOf(f.m, f.l); ok {
			r := footprint(b)
			taken.fillRect(rect{(r.x0 - x) / outlineCell, (r.y0 - y) / outlineCell, (r.x1 - x) / outlineCell, (r.y1 - y) / outlineCell})
		}
	}
	g, r := taken.grown(p.gap), gapCells(p.gap)
	for i := 0; i < p.bed.h; i++ { // the part of the grown mask that is on the bed
		row, src := p.bed.row(i), g.row(i+r)
		for j := range row {
			at := j + r/64
			row[j] |= src[at] >> (r % 64)
			if r%64 > 0 && at+1 < len(src) {
				row[j] |= src[at+1] << (64 - r%64)
			}
		}
	}
}

// turnedShape is a part turned by one angle.
type turnedShape struct {
	*outline
	turn   float64
	full   *mask // the whole box
	grown  *mask
	nx, ny int // how many places there are along x and along y
	next   int // the places before it are taken, and stay taken
}

// kind is a group of equal parts.
type kind struct {
	part
	solid  solidity
	box    float64 // the area of its box, for the order
	cost   int     // of one outline, in triangles
	shapes []*turnedShape
	upto   []int          // how many of the shapes belong to each set of packTurns and the ones before
	now    []*turnedShape // the ones that are tried now
}

func sameMesh(a, b *mesh.Mesh) bool {
	return a == b || slices.Equal(a.Vertices, b.Vertices) && slices.Equal(a.Triangles, b.Triangles)
}

// The turns that are tried, each set only when the ones before it do not hold
// everything. The last one is for long and irregular parts.
var packTurns = func() [][]float64 {
	fine := make([]float64, 24)
	for i := range fine {
		fine[i] = float64(i) * 15
	}
	return [][]float64{{0}, {0, 90, 180, 270}, fine}
}()

// pack finds a place for every part, or reports false. Turning is only tried
// when mayTurn is true and the parts do not fit as they are.
func (p *packer) pack(parts []part, mayTurn bool) ([]spot, bool) {
	out, placed := p.packMost(parts, len(parts), mayTurn)
	return out, placed != nil
}

// keeps reports whether the parts stand well where they are, as after an earlier
// packing: apart, inside and clear of what is kept free.
func (p *packer) keeps(parts []part) bool {
	type at struct {
		s   *turnedShape
		box rect
	}
	on := make([]at, len(parts))
	var kinds []*kind
	for i, q := range parts {
		k := p.shapes.kindOf(part{q.m, linear(q.l), q.boxed})
		if kinds = append(kinds[:0], k); len(k.upto) == 0 {
			if ok, _ := p.addShapes(kinds, 0); !ok {
				return false
			}
		}
		if k.upto[0] == 0 {
			return false
		}
		s := k.shapes[0]
		x, y := s.x0+q.l[9], s.y0+q.l[10]
		on[i] = at{s, rect{x, y, x + s.w, y + s.d}}
		if !p.usable.inflate(1e-3).contains(on[i].box) || slices.ContainsFunc(p.keep, func(r rect) bool { return r.overlaps(on[i].box.inflate(-1e-3)) }) {
			return false
		}
	}
	// cells are the steps between two corners: one when the cells line up, as they
	// do after a packing, else the two around it.
	cells := func(v float64) []int {
		n := int(math.Round(v / outlineCell))
		if math.Abs(v/outlineCell-float64(n)) < 0.01 {
			return []int{n}
		}
		n = int(math.Floor(v / outlineCell))
		return []int{n, n + 1}
	}
	r := gapCells(p.gap)
	for i, a := range on {
		for _, b := range on[i+1:] {
			if rectDistance(a.box, b.box) >= p.gap {
				continue
			}
			for _, x := range cells(b.box.x0 - a.box.x0) {
				for _, y := range cells(b.box.y0 - a.box.y0) {
					if a.s.grown.hits(b.s.mask, x+r, y+r) {
						return false
					}
				}
			}
		}
	}
	return true
}

// packMost finds places for as many parts as it can, the first must of them
// always. placed says which ones have one; it is nil when that cannot be done.
func (p *packer) packMost(parts []part, must int, mayTurn bool) (best []spot, placed []bool) {
	most := 0
	var kinds []*kind // of these parts
	kindOf := make([]int, len(parts))
	for i, q := range parts {
		k := slices.IndexFunc(kinds, func(k *kind) bool { return k.boxed == q.boxed && k.l == q.l && sameMesh(k.m, q.m) })
		if k < 0 {
			k = len(kinds)
			kinds = append(kinds, p.shapes.kindOf(q))
		}
		kindOf[i] = k
	}
	for set := range packTurns {
		if set > 0 && !mayTurn {
			break
		}
		switch ok, enough := p.addShapes(kinds, set); {
		case !ok:
			return nil, nil
		case !enough:
			return best, placed
		}
		for _, k := range kinds {
			k.now = k.shapes[:k.upto[set]]
		}
		area, core, fits := 0, 0, true
		for i, k := range kindOf {
			if i < must {
				if now := kinds[k].now; len(now) > 0 {
					area += now[0].area
					core += now[0].core
				} else {
					fits = false
				}
			}
		}
		if core > p.bed.w*p.bed.h { // turning does not make them smaller
			return nil, nil
		}
		if !fits || area > p.bed.w*p.bed.h {
			continue
		}
		for _, r := range packRules {
			none := false
			for _, way := range []scanWay{byRows, byColumns, byCorner} {
				out, on, n := p.try(kinds, kindOf, must, r, way)
				if n > most {
					best, placed, most = out, on, n
				}
				if most == len(parts) || p.work > p.limit {
					return best, placed
				}
				if none = n == 0 && must == 0; none {
					break // another way finds no place for them either
				}
			}
			if none && !r.square { // nor does another rule
				break
			}
		}
	}
	return best, placed
}

// kindOf is the kind of a part.
func (s *shapes) kindOf(q part) *kind {
	for _, k := range s.kinds {
		if k.boxed == q.boxed && k.l == q.l && sameMesh(k.m, q.m) {
			return k
		}
	}
	k := &kind{part: q, solid: boxed, cost: len(q.m.Triangles)}
	if !q.boxed {
		k.solid = solidityOf(q.m)
	}
	if b, ok := bboxOf(q.m, q.l); ok {
		sz := size3(b)
		k.cost += int(math.Min((sz[0]*sz[0]+sz[1]*sz[1])/(outlineCell*outlineCell), 1e7)) / shapeCells
	}
	s.kinds = append(s.kinds, k)
	return k
}

// addShapes adds the kinds turned by a set of packTurns, without the ones that are
// too large that way or look the same as at another angle. ok is false for a part
// without geometry, enough when the set would take too long.
func (p *packer) addShapes(all []*kind, set int) (ok, enough bool) {
	var turns []float64
	for _, a := range packTurns[set] {
		if set == 0 || !slices.Contains(packTurns[set-1], a) {
			turns = append(turns, a)
		}
	}
	var kinds []*kind
	cost := 0
	for _, k := range all {
		if len(k.upto) == set {
			kinds = append(kinds, k)
			cost += k.cost * len(turns)
		}
	}
	if set > 0 && cost > 0 && p.shapes.work+cost > p.shapes.limit {
		return true, false
	}
	p.shapes.work += cost
	w, d := p.usable.x1-p.usable.x0, p.usable.y1-p.usable.y0
	made := make([]*turnedShape, len(kinds)*len(turns))
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for i := range made {
		k, turn := kinds[i/len(turns)], turns[i%len(turns)]
		if k.solid == boxed && math.Mod(turn, 90) != 0 {
			continue // the box of a turned box only grows
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			made[i] = &turnedShape{turn: turn}
			if o, ok := outlineOf(k.m, turned(k.l, turn), k.solid, w+1e-6, d+1e-6); ok {
				made[i].outline = o
				if o.mask == nil { // larger than the bed
					return
				}
				made[i].grown = o.mask.grown(p.gap)
				made[i].full = newMask(o.mask.w, o.mask.h)
				made[i].full.fillRect(rect{0, 0, float64(o.mask.w), float64(o.mask.h)})
			}
		}()
	}
	wg.Wait()
	places := func(free float64) int { return int(math.Max(free, 0)/outlineCell+cellEps) + 1 }
	for i, s := range made {
		if s == nil {
			continue
		}
		if s.outline == nil {
			return false, false
		}
		k := kinds[i/len(turns)]
		if s.turn == 0 {
			k.box = s.w * s.d
		}
		if s.mask == nil || slices.ContainsFunc(k.shapes, func(t *turnedShape) bool {
			return s.mask.w == t.mask.w && s.mask.h == t.mask.h && slices.Equal(s.mask.bits, t.mask.bits)
		}) {
			continue
		}
		s.nx, s.ny = places(w-s.w), places(d-s.d)
		k.shapes = append(k.shapes, s)
	}
	for _, k := range kinds {
		k.upto = append(k.upto, len(k.shapes))
	}
	return true, true
}

// packRule is a way to choose among the places. Which one holds the most depends
// on the shapes, so all are tried.
type packRule struct {
	byArea   bool // the largest outline first, not the largest box
	byMiddle bool // compare how far the middle of a part reaches, not its far side
	square   bool // the box of a part must be free, not only its outline: straight rows, small parts in holes
}

var packRules = []packRule{{square: true}, {}, {byMiddle: true}, {byArea: true}, {byArea: true, byMiddle: true}}

// scanWay is the order in which the places of a plate are tried.
type scanWay int

const (
	byRows    scanWay = iota // from the front to the back
	byColumns                // from the left to the right
	byCorner                 // in growing squares from the front left corner
)

// try places the parts one after another, largest first, each at the first free
// place and turned so that it reaches least far into the free area. It says which
// parts have a place and how many, and gives up (0) when one of the first must
// parts has none.
func (p *packer) try(kinds []*kind, kindOf []int, must int, r packRule, way scanWay) (out []spot, placed []bool, n int) {
	bed := *p.bed
	bed.bits = slices.Clone(p.bed.bits)
	for _, k := range kinds {
		for _, s := range k.now {
			s.next = 0
		}
	}
	order := make([]int, len(kindOf))
	for i := range order {
		order[i] = i
	}
	size := func(i int) float64 {
		if k := kinds[kindOf[i]]; !r.byArea || len(k.now) == 0 {
			return k.box
		} else {
			return float64(k.now[0].area)
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return size(order[a]) > size(order[b]) })
	out, placed = make([]spot, len(kindOf)), make([]bool, len(kindOf))
	for _, i := range order {
		var best *turnedShape
		var bx, by int
		far, side := math.Inf(1), 0
		for _, s := range kinds[kindOf[i]].now {
			x, y, ok := p.scan(&bed, s, way, r.square)
			if !ok {
				continue
			}
			w, d := float64(s.mask.w), float64(s.mask.h)
			if r.byMiddle {
				w, d = s.cx, s.cy
			}
			f, other := float64(y)+d, x
			switch way {
			case byColumns:
				f, other = float64(x)+w, y
			case byCorner:
				f, other = max(float64(x)+w, float64(y)+d), x+y
			}
			if f < far-1e-9 || f < far+1e-9 && other < side {
				best, bx, by, far, side = s, x, y, f, other
			}
		}
		if best == nil {
			if i < must {
				return nil, nil, 0
			}
			continue
		}
		off := p.pad - gapCells(p.gap)
		bed.add(best.grown, bx+off, by+off)
		x, y := p.at(bx, by)
		out[i], placed[i] = spot{best.turn, x - best.x0, y - best.y0}, true
		n++
	}
	return out, placed, n
}

// at is the corner of a place on the plate.
func (p *packer) at(x, y int) (float64, float64) {
	return p.usable.x0 + float64(x)*outlineCell, p.usable.y0 + float64(y)*outlineCell
}

// place is number n of the places of a shape, or false for one that is not on
// the plate; n runs to the square of the longer side.
func (s *turnedShape) place(n int, way scanWay) (x, y int, ok bool) {
	switch way {
	case byRows:
		x, y = n%s.nx, n/s.nx
	case byColumns:
		x, y = n/s.ny, n%s.ny
	default:
		k := int(math.Sqrt(float64(n)))
		if x, y = k, n-k*k; y > k {
			x, y = y-k-1, k
		}
	}
	return x, y, x < s.nx && y < s.ny
}

// scan finds the first free place of a shape. What is taken only grows, so the
// next equal part goes on where this one stopped.
func (p *packer) scan(bed *mask, s *turnedShape, way scanWay, square bool) (x, y int, ok bool) {
	need := s.mask
	if square {
		need = s.full
	}
	n := s.nx * s.ny
	if way == byCorner {
		n = max(s.nx, s.ny) * max(s.nx, s.ny)
	}
	for ; s.next < n; s.next++ {
		if x, y, ok = s.place(s.next, way); ok && p.free(bed, s, need, x, y) {
			return x, y, true
		}
		if p.work > p.limit {
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func (p *packer) free(bed *mask, s *turnedShape, need *mask, x, y int) bool {
	p.work++
	cx, cy := p.at(x, y)
	for _, k := range p.keep {
		if k.overlaps(rect{cx, cy, cx + s.w, cy + s.d}) {
			return false
		}
	}
	for i := 0; i < need.h; i++ {
		if rowsMeet(bed.row(y+p.pad+i), need.row(i), x+p.pad) {
			p.work += i
			return false
		}
	}
	p.work += need.h
	return true
}

// packerFor is the packing of a plate around the objects that stay, or nil when
// the plate is printed by object: there the box rules of findSpot are the ones
// that count.
func (h *handle) packerFor(plate int, fixed []part) *packer {
	if h.plateSequence(plate) == "by object" {
		return nil
	}
	u := h.geometry().rect().inflate(-PlacementMargin)
	if !(u.x1 > u.x0 && u.y1 > u.y0) {
		return nil
	}
	p := newPacker(u, PlacementGap)
	if t, ok := h.towerRect(plate); ok {
		p.keep = append(p.keep, t.inflate(math.Max(PlacementGap, cfgFloat(h, "prime_tower_brim_width", 0))-1e-6))
	}
	for _, r := range h.excludeRects() {
		p.keep = append(p.keep, r.inflate(PlacementGap-1e-6))
	}
	p.block(fixed)
	return p
}

// needsBox reports whether an object takes the room of its whole box: supports,
// a raft and a skirt of its own stand outside its outline. own are settings the
// object is about to get.
func (h *handle) needsBox(o *threemf.Object, own map[string]string) bool {
	get := func(key string) string {
		if v := own[key]; v != "" {
			return v
		}
		return h.objectSetting(o, key)
	}
	if get("enable_support") == "1" || atoi0(get("enforce_support_layers")) > 0 || atoi0(get("raft_layers")) > 0 ||
		cfgFloat(h, "skirt_loops", 0) > 0 && h.objectSetting(nil, "skirt_type") == "perobject" {
		return true
	}
	if o != nil {
		for _, p := range o.Parts {
			if p.Subtype == threemf.SubtypeSupportEnforcer {
				return true
			}
		}
	}
	return false
}

// tooLarge reports whether an object does not even fit on the empty bed, turned
// about Z or not.
func (h *handle) tooLarge(q part, mayTurn bool) bool {
	u := h.geometry().rect().inflate(-PlacementMargin + 1e-6)
	turns := packTurns[0]
	if mayTurn {
		turns = packTurns[len(packTurns)-1]
	}
	for _, a := range turns {
		if q.boxed && math.Mod(a, 90) != 0 {
			continue
		}
		if b, ok := bboxOf(q.m, turned(linear(q.l), a)); ok {
			if s := size3(b); s[0] <= u.x1-u.x0 && s[1] <= u.y1-u.y0 {
				return false
			}
		}
	}
	return true
}

// fixedParts are the instances of a plate that stay where they are.
func (h *handle) fixedParts(plate int, moves func(object, instance int) bool) []part {
	var out []part
	for _, p := range h.plateInstances(plate) {
		if !moves(p.objectID, p.instanceID) {
			out = append(out, part{p.m, p.transform, h.needsBox(h.p.Object(p.objectID), nil)})
		}
	}
	return out
}

// spotFor finds a place for one object on another plate, without turning it:
// beside the others as a box, else between their outlines. It returns the centre
// of the box.
func (h *handle) spotFor(plate int, o *threemf.Object, instance int, m *mesh.Mesh, l mesh.Matrix) (cx, cy float64, ok bool) {
	b, ok := bboxOf(m, linear(l))
	if !ok {
		return 0, 0, false
	}
	sz, c := size3(b), center3(b)
	h.placeHeight = sz[2]
	if x, y, ok := h.findSpot(plate, sz[0], sz[1], h.occupied(plate, o.ID, instance)); ok {
		return x, y, true
	}
	pk := h.packerFor(plate, h.fixedParts(plate, func(id, inst int) bool { return id == o.ID && inst == instance }))
	if pk == nil {
		return 0, 0, false
	}
	at, ok := pk.pack([]part{{m, linear(l), h.needsBox(o, nil)}}, false)
	if !ok {
		return 0, 0, false
	}
	return c[0] + at[0].dx, c[1] + at[0].dy, true
}

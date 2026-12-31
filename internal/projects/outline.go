package projects

import (
	"math"
	"math/bits"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
)

// The outline of an object as the packing sees it: everything the object covers
// seen from above, over its whole height, in cells of outlineCell. A cell counts
// as soon as the object touches it, so a distance measured between two outlines
// is never larger than the real one.

// outlineCell is the size of a cell in mm.
const outlineCell = 0.5

// cellEps keeps a coordinate that is on a cell border but for the rounding of a
// float from touching the next cell. In cells.
const cellEps = 1e-4

// mask is a grid of cells, one bit each.
type mask struct {
	w, h, stride int
	bits         []uint64
}

func newMask(w, h int) *mask {
	w, h = max(w, 1), max(h, 1)
	s := (w + 63) / 64
	return &mask{w: w, h: h, stride: s, bits: make([]uint64, s*h)}
}

func (m *mask) row(y int) []uint64 { return m.bits[y*m.stride : (y+1)*m.stride] }

// fill sets the cells x0 to x1 of row y, both included and clipped to the mask.
func (m *mask) fill(y, x0, x1 int) {
	x0, x1 = max(x0, 0), min(x1, m.w-1)
	if y < 0 || y >= m.h || x0 > x1 {
		return
	}
	row := m.row(y)
	a, b := x0/64, x1/64
	lo, hi := ^uint64(0)<<(x0%64), ^uint64(0)>>(63-x1%64)
	if a == b {
		row[a] |= lo & hi
		return
	}
	row[a] |= lo
	for i := a + 1; i < b; i++ {
		row[i] = ^uint64(0)
	}
	row[b] |= hi
}

// span is the cells from lo to hi (in cells), at least one.
func span(lo, hi float64) (int, int) {
	a := int(math.Floor(lo + cellEps))
	return a, max(a, int(math.Ceil(hi-cellEps))-1)
}

// fillRect sets every cell a rectangle (in cells) touches.
func (m *mask) fillRect(r rect) {
	r = rect{math.Max(r.x0, 0), math.Max(r.y0, 0), math.Min(r.x1, float64(m.w)), math.Min(r.y1, float64(m.h))}
	if !(r.x0 < r.x1 && r.y0 < r.y1) {
		return
	}
	x0, x1 := span(r.x0, r.x1)
	y0, y1 := span(r.y0, r.y1)
	for y := y0; y <= y1; y++ {
		m.fill(y, x0, x1)
	}
}

// fillTriangle sets every cell a triangle (in cells) touches: for each row the
// part of the triangle between the borders of the row.
func (m *mask) fillTriangle(p [3][2]float64) {
	w, h := float64(m.w), float64(m.h)
	lo, hi := min(p[0][1], p[1][1], p[2][1]), max(p[0][1], p[1][1], p[2][1])
	left, right := min(p[0][0], p[1][0], p[2][0]), max(p[0][0], p[1][0], p[2][0])
	if !(hi >= 0 && lo <= h && right >= 0 && left <= w) { // also a coordinate that is no number
		return
	}
	y0, y1 := span(max(lo, 0), min(hi, h))
	y0 = min(y0, m.h-1) // a wall on the far edge belongs to the last cells
	if y0 >= y1 {       // most triangles of a fine mesh
		a, z := span(max(left, 0), min(right, w))
		m.fill(y0, min(a, m.w-1), z)
		return
	}
	for y := y0; y <= y1; y++ {
		b, t := float64(y), float64(y+1)
		x0, x1 := math.Inf(1), math.Inf(-1)
		for i := 0; i < 3; i++ {
			q, r := p[i], p[(i+1)%3]
			if q[1] > r[1] {
				q, r = r, q
			}
			if r[1] < b-cellEps || q[1] > t+cellEps {
				continue
			}
			qx, rx := q[0], r[0]
			if q[1] < b && r[1] > q[1] {
				qx = q[0] + (min(b, r[1])-q[1])/(r[1]-q[1])*(r[0]-q[0])
			}
			if r[1] > t && r[1] > q[1] {
				rx = q[0] + (max(t, q[1])-q[1])/(r[1]-q[1])*(r[0]-q[0])
			}
			x0, x1 = min(x0, qx, rx), max(x1, qx, rx)
		}
		if x1 >= 0 && x0 <= w {
			a, z := span(max(x0, 0), min(x1, w))
			m.fill(y, min(a, m.w-1), z)
		}
	}
}

// fillMesh sets the cells a mesh covers under a transform; the corner of the
// mask is at x0, y0 (mm).
func (m *mask) fillMesh(ms *mesh.Mesh, t mesh.Matrix, x0, y0 float64) {
	at := make([][2]float64, len(ms.Vertices))
	for i, v := range ms.Vertices {
		x, y, z := float64(v[0]), float64(v[1]), float64(v[2])
		at[i] = [2]float64{(x*t[0] + y*t[3] + z*t[6] + t[9] - x0) / outlineCell, (x*t[1] + y*t[4] + z*t[7] + t[10] - y0) / outlineCell}
	}
	for _, tri := range ms.Triangles {
		m.fillTriangle([3][2]float64{at[tri[0]], at[tri[1]], at[tri[2]]})
	}
}

// outline is the shape of an object under a rotation and scale, its lower left
// corner at the corner of the first cell.
type outline struct {
	mask   *mask
	x0, y0 float64  // the corner of the box in the frame of the transform, mm
	w, d   float64  // the box, mm
	area   int      // cells
	core   int      // cells with only covered ones around them
	cx, cy float64  // the middle of the covered cells, from the corner
	wide   *outline // grown by nestedGap, worked out when it is needed
}

// solidity is how much of an object its triangles show.
type solidity int

const (
	closed solidity = iota // the triangles cover all of it
	open                   // a face is missing (a tube without ends), so what they enclose may be solid too
	boxed                  // the whole bounding box counts
)

// solidityOf tells a closed mesh, where every edge is used once in each
// direction, from an open one. The edges are compared by the place of their ends,
// so it does not matter whether triangles share vertices.
func solidityOf(m *mesh.Mesh) solidity {
	mix := func(h uint64) uint64 {
		h = (h ^ h>>32) * 0xd6e8feb86659fd93
		h = (h ^ h>>32) * 0xd6e8feb86659fd93
		return h ^ h>>32
	}
	at := make([]uint64, len(m.Vertices))
	for i, v := range m.Vertices {
		for _, c := range v {
			at[i] = mix(at[i] + uint64(math.Float32bits(c+0)) + 0x9e3779b97f4a7c15) // + 0 makes -0 a 0
		}
	}
	var sum uint64
	for _, t := range m.Triangles {
		for i := range t {
			a, b := at[t[i]], at[t[(i+1)%3]]
			sum += mix(a+3*b) - mix(b+3*a)
		}
	}
	if sum != 0 {
		return open
	}
	return closed
}

// fillHoles sets the cells that cannot be reached from outside.
func (m *mask) fillHoles() {
	out := newMask(m.w+2, m.h+2) // the cells reached, with a free border
	var todo [][2]int
	visit := func(x, y int) {
		if x < 0 || y < 0 || x >= out.w || y >= out.h || out.bits[y*out.stride+x/64]>>(x%64)&1 != 0 {
			return
		}
		if i, j := x-1, y-1; i >= 0 && j >= 0 && i < m.w && j < m.h && m.bits[j*m.stride+i/64]>>(i%64)&1 != 0 {
			return
		}
		out.fill(y, x, x)
		todo = append(todo, [2]int{x, y})
	}
	for visit(0, 0); len(todo) > 0; {
		c := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		visit(c[0]-1, c[1])
		visit(c[0]+1, c[1])
		visit(c[0], c[1]-1)
		visit(c[0], c[1]+1)
	}
	for y := 0; y < m.h; y++ {
		for x := 0; x < m.w; x++ {
			if out.bits[(y+1)*out.stride+(x+1)/64]>>((x+1)%64)&1 == 0 {
				m.fill(y, x, x)
			}
		}
	}
}

// outlineOf is the outline of a mesh under a transform. A box wider or deeper
// than the limits (mm) gets no mask. It reports false for a mesh without geometry.
func outlineOf(ms *mesh.Mesh, t mesh.Matrix, solid solidity, maxW, maxD float64) (*outline, bool) {
	b, ok := bboxOf(ms, t)
	if !ok {
		return nil, false
	}
	f := footprint(b)
	o := &outline{x0: f.x0, y0: f.y0, w: f.x1 - f.x0, d: f.y1 - f.y0}
	if !(o.w <= maxW && o.d <= maxD) {
		return o, true
	}
	cells := func(v float64) int { return int(math.Ceil(v/outlineCell - cellEps)) }
	o.mask = newMask(cells(o.w), cells(o.d))
	if solid == boxed {
		o.mask.fillRect(rect{0, 0, float64(o.mask.w), float64(o.mask.h)})
	} else {
		o.mask.fillMesh(ms, t, o.x0, o.y0)
		if solid == open {
			o.mask.fillHoles()
		}
	}
	sx, sy := 0, 0
	for y := 0; y < o.mask.h; y++ {
		for i, v := range o.mask.row(y) {
			for ; v != 0; v &= v - 1 {
				o.area++
				sx += i*64 + bits.TrailingZeros64(v)
				sy += y
			}
		}
	}
	if o.area == 0 {
		return nil, false
	}
	o.core = o.mask.core()
	o.cx, o.cy = float64(sx)/float64(o.area), float64(sy)/float64(o.area)
	return o, true
}

// core counts the cells whose eight neighbours are covered too. A covered cell is
// within the width of two cells of the object, less than half the gap. So however
// objects are turned, as long as they keep the gap their cores together are not
// larger than the bed.
func (m *mask) core() int {
	n := 0
	for y := 1; y+1 < m.h; y++ {
		up, row, down := m.row(y-1), m.row(y), m.row(y+1)
		var before uint64
		at := func(i int) uint64 {
			if i < len(row) {
				return up[i] & row[i] & down[i]
			}
			return 0
		}
		for i := range row {
			v := at(i)
			n += bits.OnesCount64(v & (v<<1 | before>>63) & (v>>1 | at(i+1)<<63))
			before = v
		}
	}
	return n
}

// orShifted puts src, moved up by n cells, on top of dst.
func orShifted(dst, src []uint64, n int) {
	k, s := n/64, n%64
	for i, v := range src {
		if v == 0 {
			continue
		}
		if i+k < len(dst) {
			dst[i+k] |= v << s
		}
		if s > 0 && i+k+1 < len(dst) {
			dst[i+k+1] |= v >> (64 - s)
		}
	}
}

// gapCells is how far a gap reaches in cells: two cells n apart in a row have
// n-1 cells between them.
func gapCells(gap float64) int { return int(math.Ceil(gap/outlineCell - cellEps)) }

// grown is the mask with every cell added that is closer to it than gap. It is
// larger by gapCells on every side.
func (m *mask) grown(gap float64) *mask {
	r := gapCells(gap)
	out := newMask(m.w+2*r, m.h+2*r)
	// reach is how far the cells of a row dy away are taken along x.
	reach := func(dy int) int {
		y := float64(max(dy-1, 0)) * outlineCell
		k := 0
		for k < r && math.Hypot(float64(k)*outlineCell, y) < gap-outlineCell*cellEps {
			k++
		}
		return k
	}
	wide, tmp := make([]uint64, out.stride), make([]uint64, out.stride)
	for dy := 0; dy <= r; {
		k, end := reach(dy), dy+1 // the rows dy to end-1 have the same reach
		for end <= r && reach(end) == k {
			end++
		}
		for y := 0; y < m.h; y++ {
			clear(wide)
			orShifted(wide, m.row(y), r-k)
			for have := 0; have < 2*k; {
				s := min(have+1, 2*k-have)
				copy(tmp, wide)
				orShifted(wide, tmp, s)
				have += s
			}
			for e := dy; e < end; e++ {
				orShifted(out.row(y+r-e), wide, 0)
				orShifted(out.row(y+r+e), wide, 0)
			}
		}
		dy = end
	}
	return out
}

// add puts a mask on top with its corner at x, y (0 or more). It must fit but for
// empty cells.
func (m *mask) add(o *mask, x, y int) {
	for i := 0; i < o.h && y+i < m.h; i++ {
		orShifted(m.row(y+i), o.row(i), x)
	}
}

// hits reports whether a mask with its corner at x, y shares a cell with m.
func (m *mask) hits(o *mask, x, y int) bool {
	for i := max(0, -y); i < o.h && y+i < m.h; i++ {
		if rowsMeet(m.row(y+i), o.row(i), x) {
			return true
		}
	}
	return false
}

// rowsMeet reports whether two rows share a cell, b moved by n cells.
func rowsMeet(a, b []uint64, n int) bool {
	if n < 0 {
		return rowsMeet(b, a, -n)
	}
	k, s := n/64, n%64
	for i, v := range b {
		if i+k >= len(a) {
			return false
		}
		if a[i+k]&(v<<s) != 0 || s > 0 && i+k+1 < len(a) && a[i+k+1]&(v>>(64-s)) != 0 {
			return true
		}
	}
	return false
}

// nestedGap is how close (mm) an object stands to one it was packed into.
const nestedGap = 2 * PlacementGap

// closeBy reports whether two outlines at the given corners (mm) are closer than
// nestedGap.
func closeBy(a, b *outline, ax, ay, bx, by float64) bool {
	if a.wide == nil {
		a.wide = &outline{mask: a.mask.grown(nestedGap)}
	}
	r := float64(gapCells(nestedGap)) * outlineCell
	return !apart(a.wide, b, ax-r, ay-r, bx, by)
}

// apart reports whether two outlines at the given corners (mm) cannot touch. The
// cells of the two need not line up, so each cell of b counts for the two of a it
// may lie on along each axis.
func apart(a, b *outline, ax, ay, bx, by float64) bool {
	x, y := int(math.Floor((bx-ax)/outlineCell-cellEps)), int(math.Floor((by-ay)/outlineCell-cellEps))
	for _, d := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		if a.mask.hits(b.mask, x+d[0], y+d[1]) {
			return false
		}
	}
	return true
}

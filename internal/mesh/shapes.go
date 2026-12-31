package mesh

// Shapes of the calibration prints: plain boxes, prisms and raised labels. They
// are generated, so a calibration print needs no file of the installed app. The
// closed bodies of one mesh may overlap: the slicer merges them.

// BoxAt returns an axis aligned box between two corners (lo below hi).
func BoxAt(lo, hi [3]float64) *Mesh {
	return Box(hi[0]-lo[0], hi[1]-lo[1], hi[2]-lo[2]).
		Transformed(Translate((lo[0]+hi[0])/2, (lo[1]+hi[1])/2, (lo[2]+hi[2])/2))
}

// PrismY returns the prism of a convex polygon in the XZ plane, given counter
// clockwise as seen from the front (X to the right, Z up), between y0 and y1.
func PrismY(poly [][2]float64, y0, y1 float64) *Mesh {
	n := uint32(len(poly))
	m := &Mesh{}
	for _, y := range []float64{y0, y1} {
		for _, p := range poly {
			m.Vertices = append(m.Vertices, [3]float32{float32(p[0]), float32(y), float32(p[1])})
		}
	}
	for i := uint32(1); i+1 < n; i++ {
		m.Triangles = append(m.Triangles, [3]uint32{0, i, i + 1}, [3]uint32{n, n + i + 1, n + i})
	}
	for i := uint32(0); i < n; i++ {
		j := (i + 1) % n
		m.Triangles = append(m.Triangles, [3]uint32{i, n + i, n + j}, [3]uint32{i, n + j, j})
	}
	return m
}

// PrismZ returns the prism of a convex polygon in the XY plane, given counter
// clockwise as seen from above, between z0 and z1.
func PrismZ(poly [][2]float64, z0, z1 float64) *Mesh {
	n := uint32(len(poly))
	m := &Mesh{}
	for _, z := range []float64{z0, z1} {
		for _, p := range poly {
			m.Vertices = append(m.Vertices, [3]float32{float32(p[0]), float32(p[1]), float32(z)})
		}
	}
	for i := uint32(1); i+1 < n; i++ {
		m.Triangles = append(m.Triangles, [3]uint32{0, i + 1, i}, [3]uint32{n, n + i, n + i + 1})
	}
	for i := uint32(0); i < n; i++ {
		j := (i + 1) % n
		m.Triangles = append(m.Triangles, [3]uint32{i, j, n + j}, [3]uint32{i, n + j, n + i})
	}
	return m
}

// Label sizes, as parts of the height of a digit.
const (
	labelBar = 0.22 // thickness of a horizontal stroke
	labelGap = 0.35 // space between two digits
)

// segments lists the strokes of a seven segment digit: top, upper right, lower
// right, bottom, lower left, upper left, middle.
var segments = map[rune][7]bool{
	'0': {true, true, true, true, true, true, false},
	'1': {false, true, true, false, false, false, false},
	'2': {true, true, false, true, true, false, true},
	'3': {true, true, true, true, false, false, true},
	'4': {false, true, true, false, false, true, true},
	'5': {true, false, true, true, false, true, true},
	'6': {true, false, true, true, true, true, true},
	'7': {true, true, true, false, false, false, false},
	'8': {true, true, true, true, true, true, true},
	'9': {true, true, true, true, false, true, true},
}

// Label holds the strokes of a number (digits and a decimal point) as
// rectangles in a plane, from (0, 0) at the lower left corner.
type Label struct {
	Strokes       [][4]float64 // x0, y0, x1, y1
	Width, Height float64
}

// NewLabel lays out a number with digits of the given height. stroke is the
// least width of a vertical stroke: a wall line has to fit in it twice.
func NewLabel(text string, height, stroke float64) Label {
	bar := labelBar * height
	v := max(stroke, bar)
	w := 2*v + max(0.9*v, 0.28*height) // the hollow of a 0 stays open
	l := Label{Height: height}
	x := 0.0
	for _, r := range text {
		if r == '.' {
			l.Strokes = append(l.Strokes, [4]float64{x, 0, x + v, bar})
			x += v + labelGap*height
			continue
		}
		mid := height / 2
		all := [7][4]float64{
			{x, height - bar, x + w, height},
			{x + w - v, mid, x + w, height},
			{x + w - v, 0, x + w, mid},
			{x, 0, x + w, bar},
			{x, 0, x + v, mid},
			{x, mid, x + v, height},
			{x, mid - bar/2, x + w, mid + bar/2},
		}
		for i, on := range segments[r] {
			if on {
				l.Strokes = append(l.Strokes, all[i])
			}
		}
		x += w + labelGap*height
	}
	l.Width = max(0, x-labelGap*height)
	return l
}

// OnFront raises the label from a wall that faces the front (-Y) at y: centred
// on cx, its lower edge at z, standing out by raise and reaching sink into the
// wall.
func (l Label) OnFront(cx, y, z, raise, sink float64) *Mesh {
	m := &Mesh{}
	for _, s := range l.Strokes {
		m.Append(BoxAt([3]float64{cx - l.Width/2 + s[0], y - raise, z + s[1]}, [3]float64{cx - l.Width/2 + s[2], y + sink, z + s[3]}))
	}
	return m
}

// OnTop raises the label from a face that looks up at z, centred on (cx, cy),
// readable from the front.
func (l Label) OnTop(cx, cy, z, raise, sink float64) *Mesh {
	m := &Mesh{}
	for _, s := range l.Strokes {
		m.Append(BoxAt([3]float64{cx - l.Width/2 + s[0], cy - l.Height/2 + s[1], z - sink}, [3]float64{cx - l.Width/2 + s[2], cy - l.Height/2 + s[3], z + raise}))
	}
	return m
}

// Cone returns a cone frustum standing on z0 with its axis at (cx, cy).
func Cone(cx, cy, z0, z1, r0, r1 float64) *Mesh {
	m := Cylinder(1, 1)
	for i, v := range m.Vertices {
		r, z := r0, z0
		if v[2] > 0 {
			r, z = r1, z1
		}
		m.Vertices[i] = [3]float32{float32(cx + float64(v[0])*r), float32(cy + float64(v[1])*r), float32(z)}
	}
	return m
}

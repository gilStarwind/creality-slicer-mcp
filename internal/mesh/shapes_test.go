package mesh

import (
	"math"
	"testing"
)

// closed fails unless every edge is used once in each direction and the
// triangles face outward (a positive volume).
func closed(t *testing.T, name string, m *Mesh, volume float64) {
	t.Helper()
	edges := map[[2]uint32]int{}
	for _, tr := range m.Triangles {
		for i := range tr {
			edges[[2]uint32{tr[i], tr[(i+1)%3]}]++
		}
	}
	for e, n := range edges {
		if n != 1 || edges[[2]uint32{e[1], e[0]}] != 1 {
			t.Fatalf("%s: edge %v is not shared by two triangles", name, e)
		}
	}
	if v := m.SignedVolume(); math.Abs(v-volume) > 0.01*volume {
		t.Errorf("%s: volume %g, want %g", name, v, volume)
	}
}

func TestCalibrationShapesAreClosedAndFaceOutward(t *testing.T) {
	closed(t, "box", BoxAt([3]float64{1, 2, 3}, [3]float64{4, 6, 8}), 60)
	closed(t, "prism y", PrismY([][2]float64{{0, 0}, {4, 4}, {0, 4}}, 1, 3), 16)
	closed(t, "prism z", PrismZ([][2]float64{{0, 0}, {4, 0}, {2, 2}}, 1, 3), 8)
	closed(t, "cone", Cone(5, 5, 1, 4, 2, 1), math.Pi*3*7/3)
	b, _ := Cone(5, 5, 1, 4, 2, 1).BBox()
	if b.Min != [3]float32{3, 3, 1} || b.Max != [3]float32{7, 7, 4} {
		t.Errorf("cone box %v", b)
	}
}

func TestLabelsDifferAndStayInTheirBox(t *testing.T) {
	seen := map[int]string{}
	for _, d := range "0123456789" {
		l := NewLabel(string(d), 10, 1)
		key := 0
		for _, s := range l.Strokes {
			if s[0] < -1e-9 || s[1] < -1e-9 || s[2] > l.Width+1e-9 || s[3] > l.Height+1e-9 || s[0] >= s[2] || s[1] >= s[3] {
				t.Errorf("%c: stroke %v leaves the box %g x %g", d, s, l.Width, l.Height)
			}
		}
		for i, on := range segments[d] {
			if on {
				key |= 1 << i
			}
		}
		if other, ok := seen[key]; ok {
			t.Errorf("%c looks like %s", d, other)
		}
		seen[key] = string(d)
	}
	one, three := NewLabel("1", 10, 1), NewLabel("1.5", 10, 1)
	if three.Width <= one.Width {
		t.Error("a longer number is not wider")
	}
	m := three.OnFront(50, 2, 5, 0.5, 0.3)
	if b, _ := m.BBox(); b.Min[1] != 1.5 || math.Abs(float64(b.Max[1])-2.3) > 1e-4 || b.Min[2] != 5 ||
		float64(b.Min[0]) < 50-three.Width/2-1e-3 || math.Abs(float64(b.Max[0])-50-three.Width/2) > 1e-3 { // a leading 1 has no left stroke
		t.Errorf("label on the front: %v", b)
	}
}

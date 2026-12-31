package projects

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
)

// The shapes the packing is measured with.

// prism is a closed prism over a polygon that is star shaped around the origin.
func prism(pts [][2]float64, h float64) *mesh.Mesh {
	m := &mesh.Mesh{Vertices: [][3]float32{{0, 0, 0}, {0, 0, float32(h)}}}
	n := uint32(len(pts))
	for _, p := range pts {
		m.Vertices = append(m.Vertices, [3]float32{float32(p[0]), float32(p[1]), 0}, [3]float32{float32(p[0]), float32(p[1]), float32(h)})
	}
	for i := uint32(0); i < n; i++ {
		a, b := 2+2*i, 2+2*((i+1)%n)
		m.Triangles = append(m.Triangles, [3]uint32{0, b, a}, [3]uint32{1, a + 1, b + 1}, [3]uint32{a, b, b + 1}, [3]uint32{a, b + 1, a + 1})
	}
	return m
}

// ringMesh is a flat ring.
func ringMesh(outer, inner, h float64, n int) *mesh.Mesh {
	m := &mesh.Mesh{}
	for i := 0; i < n; i++ {
		s, c := math.Sincos(2 * math.Pi * float64(i) / float64(n))
		for _, r := range []float64{outer, inner} {
			m.Vertices = append(m.Vertices, [3]float32{float32(r * c), float32(r * s), 0}, [3]float32{float32(r * c), float32(r * s), float32(h)})
		}
	}
	for i := 0; i < n; i++ {
		a, b := uint32(4*i), uint32(4*((i+1)%n)) // outer low, outer high, inner low, inner high
		quad := func(p, q, r, s uint32) {
			m.Triangles = append(m.Triangles, [3]uint32{p, q, r}, [3]uint32{p, r, s})
		}
		quad(a, b, b+1, a+1)
		quad(b+2, a+2, a+3, b+3)
		quad(a+1, b+1, b+3, a+3)
		quad(b, a, a+2, b+2)
	}
	return m
}

// ellMesh is an L: two legs of length a and b, t wide. The legs are two boxes
// that share a face, as many exports have them.
func ellMesh(a, b, t, h float64) *mesh.Mesh {
	m := mesh.Box(a, t, h).Transformed(mesh.Translate(a/2, t/2, h/2))
	m.Append(mesh.Box(t, b-t, h).Transformed(mesh.Translate(t/2, t+(b-t)/2, h/2)))
	return m
}

// blobMesh is an irregular star shaped part of about 2 r across, another one
// for every seed.
func blobMesh(seed int, r, h float64) *mesh.Mesh {
	const n = 48
	pts := make([][2]float64, n)
	for i := range pts {
		a := 2 * math.Pi * float64(i) / n
		k := r * (0.62 + 0.23*math.Sin(2*a+float64(seed)*1.3) + 0.15*math.Sin(3*a+float64(seed)*2.1))
		pts[i] = [2]float64{k * math.Cos(a) * 1.3, k * math.Sin(a)}
	}
	return prism(pts, h)
}

func triangleMesh(w, d, h float64) *mesh.Mesh {
	return prism([][2]float64{{-w / 3, -d / 3}, {2 * w / 3, -d / 3}, {-w / 3, 2 * d / 3}}, h)
}

func saveMesh(t testing.TB, name string, m *mesh.Mesh) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name+".stl")
	if err := os.WriteFile(p, mesh.WriteBinarySTL(m), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

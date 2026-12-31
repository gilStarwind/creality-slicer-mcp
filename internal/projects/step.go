package projects

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

func isSTEP(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".step" || ext == ".stp"
}

// loadSTEP converts a STEP file to one object named after the file. Its solids
// are the parts of the object and keep their places: an assembly stays together,
// and each part can have its own filament and settings.
func (s *Store) loadSTEP(ctx context.Context, path string) ([]mesh.Placed, *stepconv.Result, error) {
	if err := checkModelPath(path); err != nil {
		return nil, nil, err
	}
	res, err := s.cfg.ConvertSTEP(ctx, path)
	if err != nil {
		var se *stepconv.Error
		switch {
		case errors.As(err, &se):
			return nil, nil, invalidf(se.Hint, "%s", se.Message)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, nil, invalidf("call add_model again", "the request ended while the STEP file was being converted; nothing was added")
		}
		return nil, nil, errf(CodeInternal, "", "converting the STEP file failed: %v", err)
	}
	it := mesh.Placed{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), Mesh: &mesh.Mesh{}}
	for _, p := range res.Parts {
		it.Mesh.Append(p.Mesh)
		it.Parts = append(it.Parts, mesh.NamedMesh{Name: p.Name, Mesh: p.Mesh})
	}
	return []mesh.Placed{it}, res, nil
}

// addPlaced adds an object to the project. With two or more parts, which together
// are spec.Mesh, the object gets a part for each of them in its place.
func (h *handle) addPlaced(spec threemf.ObjectSpec, parts []mesh.NamedMesh) (*threemf.Object, error) {
	if len(parts) < 2 {
		return h.p.AddObject(spec)
	}
	spec.Mesh = parts[0].Mesh
	o, err := h.p.AddObject(spec)
	if err != nil {
		return nil, err
	}
	o.Parts[0].Name = parts[0].Name
	// AddObject centres the first mesh: that point is the origin of the object.
	origin := centreOf(parts[0].Mesh)
	for _, p := range parts[1:] {
		c := centreOf(p.Mesh)
		tr := mesh.Translate(c[0]-origin[0], c[1]-origin[1], c[2]-origin[2])
		centred := p.Mesh.Transformed(mesh.Translate(-c[0], -c[1], -c[2]))
		if _, err := h.p.AddPart(o.ID, threemf.PartSpec{Subtype: threemf.SubtypeNormal, Name: p.Name, Mesh: centred, Transform: &tr}); err != nil {
			return nil, err
		}
	}
	return o, nil
}

func centreOf(m *mesh.Mesh) [3]float64 {
	b, _ := m.BBox()
	c := b.Center()
	return [3]float64{float64(c[0]), float64(c[1]), float64(c[2])}
}

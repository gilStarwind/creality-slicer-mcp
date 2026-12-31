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
func (s *Store) loadSTEP(ctx context.Context, path string) ([]fileObject, *stepconv.Result, error) {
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
	it := fileObject{Placed: mesh.Placed{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), Mesh: &mesh.Mesh{}}}
	for _, p := range res.Parts {
		it.Mesh.Append(p.Mesh)
		it.parts = append(it.parts, filePart{name: p.Name, subtype: threemf.SubtypeNormal, mesh: p.Mesh})
	}
	return []fileObject{it}, res, nil
}

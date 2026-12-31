package mcpserver

import (
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/projects"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

func TestStepNote(t *testing.T) {
	part := func(name, colour string) stepconv.Part {
		return stepconv.Part{Name: name, Colour: colour, Mesh: mesh.Box(1, 1, 1)}
	}
	one := stepNote(&stepconv.Result{Parts: []stepconv.Part{part("a", "#FF0000")}, Triangles: 12, Tolerance: 0.01}, false)
	if !strings.Contains(one, "Converted from STEP") || !strings.Contains(one, "at most 0.01 mm") || !strings.Contains(one, "unchanged") || strings.Contains(one, "Colours") || strings.Contains(one, "scaling") {
		t.Errorf("one solid: %s", one)
	}
	two := stepNote(&stepconv.Result{Parts: []stepconv.Part{part("a", "#FF0000"), part("b", ""), part("c", "#0000FF"), part("d", "#FF0000")}, Tolerance: 0.01}, true)
	for _, want := range []string{"4 solids", "from the true surface before scaling.", "not applied", "- #FF0000: a, d\n", "- #0000FF: c\n"} {
		if !strings.Contains(two, want) {
			t.Errorf("%q is not in %s", want, two)
		}
	}
}

// stepStore reports every added model as a converted STEP file.
type stepStore struct{ ProjectStore }

func (s stepStore) AddModel(ref string, req projects.AddModelRequest) (*projects.AddModelResult, error) {
	res, err := s.ProjectStore.AddModel(ref, req)
	if err == nil {
		res.STEP = &stepconv.Result{Parts: []stepconv.Part{{Name: "a", Mesh: mesh.Box(1, 1, 1)}}, Triangles: 12, Tolerance: 0.01}
	}
	return res, err
}

// The scale of the request reaches the note about the deviation.
func TestAddModelStepNoteKnowsTheScale(t *testing.T) {
	pf := newProjFixture(t)
	pf.wrap = func(s ProjectStore) ProjectStore { return stepStore{s} }
	id := pf.create(t, "Steps")
	for _, tc := range []struct {
		scale any
		want  bool
	}{{nil, false}, {1, false}, {[]float64{1, 1, 1}, false}, {0.5, true}, {[]float64{1, 1, 2}, true}} {
		args := map[string]any{"project": id, "path": pf.stl, "include_screenshot": false}
		if tc.scale != nil {
			args["scale"] = tc.scale
		}
		out := pf.ok(t, "add_model", args)
		if !strings.Contains(out, "converted_from: step") || strings.Contains(out, "surface before scaling.") != tc.want {
			t.Errorf("scale %v: want before scaling %v in\n%s", tc.scale, tc.want, out)
		}
	}
}

func TestGetProjectListsTheSolids(t *testing.T) {
	info := &projects.Info{Objects: []projects.ObjectInfo{
		{Name: "asm", Parts: []projects.PartInfo{{ID: 1, Name: "block", Subtype: threemf.SubtypeNormal}, {ID: 2, Name: "ball", Subtype: threemf.SubtypeNormal}}},
		{Name: "cube", Parts: []projects.PartInfo{{ID: 4, Name: "single", Subtype: threemf.SubtypeNormal}}},
	}}
	var b strings.Builder
	writeParts(&b, info)
	if got := b.String(); !strings.Contains(got, "asm | 2 | normal_part | ball | - | - | 0 | -\n") || strings.Contains(got, "single") {
		t.Errorf("parts:\n%s", got)
	}
	for i := 3; i < 50; i++ {
		info.Objects[0].Parts = append(info.Objects[0].Parts, projects.PartInfo{ID: i, Name: "p", Subtype: threemf.SubtypeNormal})
	}
	b.Reset()
	writeParts(&b, info)
	if got := b.String(); !strings.Contains(got, "asm | 9 more parts") {
		t.Errorf("parts:\n%s", got)
	}
}

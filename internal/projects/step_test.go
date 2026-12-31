package projects

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
)

func fakeStep(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("ISO-10303-21;"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func stepParts(ps ...stepconv.Part) func(context.Context, string) (*stepconv.Result, error) {
	return func(context.Context, string) (*stepconv.Result, error) {
		return &stepconv.Result{Parts: ps, Tolerance: stepconv.Tolerance, Warnings: []string{"a note of the converter"}}, nil
	}
}

func boxAt(size, x, y, z float64) *mesh.Mesh {
	return mesh.Box(size, size, size).Transformed(mesh.Translate(x, y, z))
}

func TestAddSTEPKeepsTheSolidsAsParts(t *testing.T) {
	e := newEnv(t)
	e.st.cfg.ConvertSTEP = stepParts(
		stepconv.Part{Name: "base", Mesh: boxAt(10, 100, 200, 300)},
		stepconv.Part{Name: "lid", Mesh: boxAt(20, 140, 200, 320)},
	)
	info := e.newProject(t, "p")
	res, err := e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "Housing.STP"), Copies: 2, ScaleAll: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.STEP == nil || len(res.Warnings) == 0 || res.Warnings[0] != "a note of the converter" {
		t.Errorf("STEP = %v, warnings = %q", res.STEP, res.Warnings)
	}
	if len(res.Added) != 2 || res.Added[0].Name != "Housing_1" {
		t.Fatalf("added = %+v", res.Added)
	}
	want, _ := func() (mesh.BBox, bool) {
		m := boxAt(10, 100, 200, 300)
		m.Append(boxAt(20, 140, 200, 320))
		return m.BBox()
	}()
	for _, o := range res.Added {
		// The box around both parts is right only when they keep their distance.
		for i, v := range want.Size() {
			if math.Abs(o.Size[i]-2*float64(v)) > 1e-3 {
				t.Errorf("%s: size %v, want twice %v", o.Name, o.Size, want.Size())
				break
			}
		}
		if len(o.Parts) != 2 || o.Parts[0].Name != "base" || o.Parts[1].Name != "lid" || o.Parts[1].Subtype != "normal_part" {
			t.Fatalf("%s: parts = %+v", o.Name, o.Parts)
		}
	}
}

// The names of the solids address their parts, whatever the CAD program called them.
func TestAddSTEPPartsAreFoundByName(t *testing.T) {
	e := newEnv(t)
	// The names the converter gives to solids named 3, 2 and 1.
	names := []string{"solid 3", "solid 2", "solid 1"}
	var ps []stepconv.Part
	for i, n := range names {
		ps = append(ps, stepconv.Part{Name: n, Mesh: boxAt(10, float64(20*i), 0, 0)})
	}
	e.st.cfg.ConvertSTEP = stepParts(ps...)
	info := e.newProject(t, "p")
	res, err := e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "asm.step")})
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range names {
		if _, err := e.st.UpdateSettings(info.ID, SettingsRequest{Scope: ScopePart, Target: res.Added[0].Name + "/" + n, Values: map[string]any{"extruder": 1}}); err != nil {
			t.Fatal(err)
		}
		now, err := e.st.GetProject(info.ID)
		if err != nil {
			t.Fatal(err)
		}
		for j, p := range now.Objects[0].Parts {
			if set := p.Filament != 0; set != (j <= i) {
				t.Errorf("after %q part %q has filament %d", n, p.Name, p.Filament)
			}
		}
	}
}

func TestAddSTEPOneSolid(t *testing.T) {
	e := newEnv(t)
	e.st.cfg.ConvertSTEP = stepParts(stepconv.Part{Name: "x", Mesh: boxAt(10, 0, 0, 0)})
	info := e.newProject(t, "p")
	res, err := e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "one.step")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Added) != 1 || res.Added[0].Name != "one" || len(res.Added[0].Parts) > 1 {
		t.Errorf("added = %+v", res.Added)
	}
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "one.step"), Objects: []string{"x"}})
	wantCode(t, err, CodeInvalidInput)
}

func TestAddSTEPErrors(t *testing.T) {
	e := newEnv(t)
	info := e.newProject(t, "p")
	e.st.cfg.ConvertSTEP = func(context.Context, string) (*stepconv.Result, error) {
		return nil, &stepconv.Error{Message: "it is 100% damaged", Hint: "export it again"}
	}
	_, err := e.st.AddModel(info.ID, AddModelRequest{Path: fakeStep(t, "a.step")})
	if ae := wantCode(t, err, CodeInvalidInput); ae.Message != "it is 100% damaged" || ae.Hint != "export it again" {
		t.Errorf("error = %+v", ae)
	}
	e.st.cfg.ConvertSTEP = func(ctx context.Context, _ string) (*stepconv.Result, error) { return nil, ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = e.st.AddModel(info.ID, AddModelRequest{Ctx: ctx, Path: fakeStep(t, "a.step")})
	if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message, "nothing was added") {
		t.Errorf("error = %+v", ae)
	}
	_, err = e.st.AddModel(info.ID, AddModelRequest{Path: "/no/such/file.step"})
	wantCode(t, err, CodeInvalidInput)
	if now, err := e.st.GetProject(info.ID); err != nil || len(now.Objects) != 0 || now.Revision != info.Revision {
		t.Errorf("the project changed: %+v, %v", now, err)
	}
}

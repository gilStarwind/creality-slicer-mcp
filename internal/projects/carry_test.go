package projects

import (
	"archive/zip"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/catalog"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/threemf"
)

func threeFilaments() []FilamentSpec {
	return append(twoFilaments(), FilamentSpec{Preset: testPLA, Colour: "#FF0000"})
}

// twoColourFile exports a project with one object, a tag of 40 x 20 x 3 mm on
// filament 1 with 1.3 mm letters on top on the filament given, five walls on the
// object, two on the letters and a height range over the letters.
func twoColourFile(t *testing.T, e *testEnv, letters int, change func(h *handle, o *threemf.Object) error) string {
	t.Helper()
	src := e.newProject(t, "Source", threeFilaments()...)
	x, y, top := 100.0, 100.0, 3.0
	for _, req := range []AddModelRequest{
		{Path: writeSTL(t, "tag", 40, 20, 3), Name: "tag", X: &x, Y: &y},
		{Path: writeSTL(t, "letters", 10, 5, 1.3), Name: "letters", X: &x, Y: &y, Z: &top, Filament: letters},
	} {
		if _, err := e.st.AddModel(src.ID, req); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.st.GroupObjects(src.ID, GroupRequest{Objects: []string{"tag", "letters"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SetHeightRanges(src.ID, "tag", []RangeSpec{{From: 3, To: 4.3, Settings: map[string]any{"layer_height": 0.1}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.write(src.ID, func(h *handle) error {
		o, err := h.objectByRef("tag")
		if err != nil {
			return err
		}
		h.touchObject(o.ID)
		if err := h.p.SetObjectOverride(o.ID, "wall_loops", "5"); err != nil {
			return err
		}
		if err := h.p.SetPartOverride(o.ID, o.Parts[1].ID, "wall_loops", "2"); err != nil {
			return err
		}
		if change != nil {
			return change(h, o)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "tag.3mf")
	if _, err := e.st.Export(src.ID, file, false); err != nil {
		t.Fatal(err)
	}
	return file
}

// objectsOf returns the objects as they are stored.
func objectsOf(t *testing.T, e *testEnv, id string) []*threemf.Object {
	t.Helper()
	var out []*threemf.Object
	if err := e.st.read(id, func(h *handle) error { out = h.p.Objects; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func near3(a, b [3]float64) bool {
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-3 {
			return false
		}
	}
	return true
}

// Every copy keeps its parts, their filaments and settings and the height ranges.
func TestAddModelFromAProjectKeepsPartsAndFilaments(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, nil)
	dst := e.newProject(t, "Target")
	res, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file, Copies: 3, Overrides: map[string]any{"wall_loops": 4}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Added) != 3 || len(res.Warnings) != 0 {
		t.Fatalf("added %d, warnings %q", len(res.Added), res.Warnings)
	}
	for _, o := range res.Added {
		if !near3(o.Size, [3]float64{40, 20, 4.3}) || o.Filament != 1 || len(o.Parts) != 2 || o.Parts[1].Name != "letters" || o.Parts[1].Filament != 2 || o.Ranges != 1 {
			t.Errorf("%+v", o)
		}
	}
	for _, o := range objectsOf(t, e, dst.ID) {
		// The setting of the request wins over that of the file.
		if o.Config.Value("wall_loops") != "4" || o.Parts[1].Config.Value("wall_loops") != "2" {
			t.Errorf("%s: %v, %v", o.Name, o.Config, o.Parts[1].Config)
		}
		if r := o.LayerRanges[0]; r.MinZ != 3 || r.MaxZ != 4.3 || r.Options.Value("layer_height") != "0.1" {
			t.Errorf("%s: %+v", o.Name, r)
		}
	}
	// The copies read back the same from an exported file.
	again := filepath.Join(t.TempDir(), "again.3mf")
	if _, err := e.st.Export(dst.ID, again, false); err != nil {
		t.Fatal(err)
	}
	opened, err := e.st.OpenProject(OpenRequest{Path: again, Name: "Again"})
	if err != nil {
		t.Fatal(err)
	}
	if o := opened.Info.Objects[2]; len(o.Parts) != 2 || o.Parts[1].Filament != 2 || o.Ranges != 1 {
		t.Errorf("reopened: %+v", o)
	}
}

// A filament that is asked for is the filament of all of the object.
func TestAddModelFromAProjectWithAFilament(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, nil)
	dst := e.newProject(t, "Target")
	res, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file, Filament: 2})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Added[0]; o.Filament != 2 || len(o.Parts) != 2 || o.Parts[0].Filament != 0 || o.Parts[1].Filament != 0 {
		t.Errorf("%+v", o)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "prints with filament 2 as asked") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

func TestAddModelFromAProjectWithFewerOrOtherFilaments(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 3, nil)
	dst := e.newProject(t, "Target")
	res, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file})
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Added[0]; o.Filament != 1 || len(o.Parts) != 2 || o.Parts[1].Filament != 0 {
		t.Errorf("%+v", o)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "uses filament 3 but this project has 2") {
		t.Errorf("warnings %q", res.Warnings)
	}
	other := e.newProject(t, "Other", FilamentSpec{Preset: testPLA, Colour: "#FFFFFF"}, FilamentSpec{Preset: testPLA, Colour: "#FFFFFF"}, FilamentSpec{Preset: testPLA, Colour: "#0000FF"})
	res, err = e.st.AddModel(other.ID, AddModelRequest{Path: file, Copies: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Added[1].Parts[1].Filament != 3 {
		t.Errorf("%+v", res.Added[1])
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "filament 3 is") || !strings.Contains(res.Warnings[0], "#FF0000 in the file") || !strings.Contains(res.Warnings[0], "#0000FF in this project") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// Height ranges follow the scale, stay when the object turns about Z and go
// when it is tilted; the parts keep their places in every case.
func TestAddModelFromAProjectTurnedAndScaled(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, nil)
	for _, tc := range []struct {
		name   string
		req    AddModelRequest
		size   [3]float64
		lo, hi float64
		note   string
	}{
		{"scaled", AddModelRequest{ScaleAll: 2}, [3]float64{80, 40, 8.6}, 6, 8.6, "scaled with it"},
		{"turned", AddModelRequest{Rotation: [3]float64{0, 0, 90}}, [3]float64{20, 40, 4.3}, 3, 4.3, ""},
		{"tilted", AddModelRequest{Rotation: [3]float64{90, 0, 0}}, [3]float64{40, 4.3, 20}, 0, 0, "tilted"},
		{"upside down", AddModelRequest{Rotation: [3]float64{180, 0, 0}}, [3]float64{40, 20, 4.3}, 0, 0, "tilted"},
	} {
		dst := e.newProject(t, tc.name)
		tc.req.Path = file
		res, err := e.st.AddModel(dst.ID, tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if o := res.Added[0]; !near3(o.Size, tc.size) || len(o.Parts) != 2 || o.Parts[1].Filament != 2 {
			t.Errorf("%s: %+v", tc.name, o)
		}
		if got := strings.Join(res.Warnings, "\n"); tc.note == "" && got != "" || !strings.Contains(got, tc.note) {
			t.Errorf("%s: warnings %q", tc.name, got)
		}
		ranges := objectsOf(t, e, dst.ID)[0].LayerRanges
		if tc.hi == 0 {
			if len(ranges) != 0 {
				t.Errorf("%s: ranges %+v", tc.name, ranges)
			}
		} else if len(ranges) != 1 || ranges[0].MinZ != tc.lo || ranges[0].MaxZ != tc.hi || ranges[0].Options.Value("layer_height") != "0.1" {
			t.Errorf("%s: ranges %+v", tc.name, ranges)
		}
	}
}

// What cannot come along is named, and does not stop the rest.
func TestAddModelFromAProjectNamesWhatIsLeftOut(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
		o.Config.Set("wall_filament", "0")
		o.Parts[1].Config.Set("not_a_setting", "1")
		if err := h.p.SetLayerRanges(o.ID, []threemf.LayerRange{{MinZ: 3, MaxZ: 4.3, Options: threemf.KVs{{Key: "wall_loops", Value: "3"}}}}); err != nil {
			return err
		}
		return h.p.SetLayerHeightProfile(o.ID, "0.000000;0.200000;4.300000;0.200000")
	})
	dst := e.newProject(t, "Target")
	res, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(res.Warnings, "\n")
	if len(res.Warnings) != 2 || !strings.Contains(all, "left out: not_a_setting") || !strings.Contains(all, "does not carry over the variable layer height") {
		t.Errorf("warnings %q", res.Warnings)
	}
	o := objectsOf(t, e, dst.ID)[0]
	if v, ok := o.Config.Get("wall_filament"); !ok || v != "0" {
		t.Errorf("a feature that follows the object lost that: %v", o.Config)
	}
	// The slicer crashes on a range without a layer height.
	if r := o.LayerRanges[0]; r.Options.Value("wall_loops") != "3" || r.Options.Value("layer_height") == "" {
		t.Errorf("range %+v", r)
	}
}

// The model part comes first in the project even when the file has another kind
// before it, and a support enforcer makes the object take its whole box.
func TestFilePartsPutAModelPartFirst(t *testing.T) {
	e := newEnv(t)
	src := e.newProject(t, "Source")
	e.addBox(t, src.ID, "solid", 20, 20, 20)
	if _, err := e.st.AddModifier(src.ID, ModifierRequest{Object: "solid", Subtype: "support_enforcer", Name: "hold", Shape: ShapeBox, Size: [3]float64{5, 5, 5}}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.read(src.ID, func(h *handle) error {
		o := h.p.Objects[0]
		o.Parts[0], o.Parts[1] = o.Parts[1], o.Parts[0]
		parts, skipped, err := fileParts(h.p, o, h.itemT(o.ID, 0))
		if err != nil {
			return err
		}
		if len(skipped) != 0 || len(parts) != 2 || parts[0].name != "solid" || parts[1].name != "hold" {
			t.Errorf("parts %+v", parts)
		}
		if !h.boxed(carried{parts: parts}, nil) || h.boxed(carried{parts: parts[:1]}, nil) || !h.boxed(carried{config: threemf.KVs{{Key: "enable_support", Value: "1"}}}, nil) {
			t.Error("boxed is wrong")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

const (
	objectSettings = "Metadata/model_settings.config"
	mainModel      = "3D/3dmodel.model"
)

// edited copies a 3MF with the text of its members changed; more are added.
func edited(t *testing.T, file string, change func(member, text string) string, more map[string]string) string {
	t.Helper()
	zr, err := zip.OpenReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := filepath.Join(t.TempDir(), "edited.3mf")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	put := func(name, text string) {
		w, err := zw.Create(name)
		if err == nil {
			_, err = io.WriteString(w, text)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	changed := change == nil
	for _, m := range zr.File {
		rc, err := m.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if change != nil {
			text = change(m.Name, text)
			changed = changed || text != string(b)
		}
		put(m.Name, text)
	}
	if !changed {
		t.Fatal("nothing was changed in the file")
	}
	for name, text := range more {
		put(name, text)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out
}

// inMember changes the first old in one member.
func inMember(member, old, new string) func(string, string) string {
	return func(name, text string) string {
		if name != member {
			return text
		}
		return strings.Replace(text, old, new, 1)
	}
}

// addFile adds a file to a new project and returns the reply and the objects.
func addFile(t *testing.T, e *testEnv, req AddModelRequest) (*AddModelResult, []*threemf.Object) {
	t.Helper()
	dst := e.newProject(t, "Target")
	res, err := e.st.AddModel(dst.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	return res, objectsOf(t, e, dst.ID)
}

// wantWarnings checks that there is one warning for each text, and no other.
func wantWarnings(t *testing.T, got []string, want ...string) {
	t.Helper()
	ok := len(got) == len(want)
	for _, w := range want {
		ok = ok && strings.Contains(strings.Join(got, "\n"), w)
	}
	if !ok {
		t.Errorf("warnings %q, want %q", got, want)
	}
}

// A part that cannot be used is left out by name, the others stay what they are.
func TestAddModelLeavesOutOnlyThePartThatCannotBeUsed(t *testing.T) {
	e := newEnv(t)
	base := twoColourFile(t, e, 2, nil)
	// The kind of the letters, the second part of the settings.
	kind := func(k string) string {
		return edited(t, base, func(name, text string) string {
			if i := strings.LastIndex(text, `subtype="normal_part"`); name == objectSettings && i >= 0 {
				return text[:i] + `subtype="` + k + `"` + text[i+len(`subtype="normal_part"`):]
			}
			return text
		}, nil)
	}
	ghost := edited(t, base, inMember(objectSettings, "</object>", `<part id="99" subtype="modifier_part"><metadata key="name" value="ghost"/></part></object>`), nil)
	res, _ := addFile(t, e, AddModelRequest{Path: ghost})
	wantWarnings(t, res.Warnings, `tag: part "ghost" was left out: it cannot be read`)
	if o := res.Added[0]; len(o.Parts) != 2 || o.Parts[1].Filament != 2 || o.Ranges != 1 {
		t.Errorf("%+v", o)
	}
	res, _ = addFile(t, e, AddModelRequest{Path: kind("odd_part")})
	wantWarnings(t, res.Warnings, `tag: part "letters" was left out: its kind "odd_part" is not known`)
	if o := res.Added[0]; len(o.Parts) != 1 || !near3(o.Size, [3]float64{40, 20, 3}) {
		t.Errorf("%+v", o)
	}
	for old, now := range map[string]string{"ParameterModifier": threemf.SubtypeModifier, "NegativeVolume": threemf.SubtypeNegative, "SupportEnforcer": threemf.SubtypeSupportEnforcer, "SupportBlocker": threemf.SubtypeSupportBlocker, "ModelPart": threemf.SubtypeNormal} {
		res, _ = addFile(t, e, AddModelRequest{Path: kind(old)})
		if o := res.Added[0]; len(res.Warnings) != 0 || len(o.Parts) != 2 || o.Parts[1].Subtype != now {
			t.Errorf("%s: %+v, warnings %q", old, o, res.Warnings)
		}
	}
}

// A mesh the plain reader refuses does not stop the rest of the file, and the
// part that is left alone keeps its filament, on the object.
func TestAddModelFromAProjectWithADamagedMesh(t *testing.T) {
	e := newEnv(t)
	hit := false
	file := edited(t, twoColourFile(t, e, 2, nil), func(name, text string) string {
		if hit || !strings.HasPrefix(name, "3D/Objects/") {
			return text
		}
		hit = true
		return strings.Replace(text, `v1="`, `v1="9999`, 1)
	}, nil)
	res, objects := addFile(t, e, AddModelRequest{Path: file})
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "was left out: it cannot be read") {
		t.Errorf("warnings %q", res.Warnings)
	}
	if o := res.Added[0]; len(o.Parts) != 1 || !near3(o.Size, [3]float64{10, 5, 1.3}) || o.Filament != 2 || objects[0].Parts[0].Config.Value("extruder") != "" {
		t.Errorf("%+v, %v", o, objects[0].Parts[0].Config)
	}
}

// An object without a usable model part is named; when that is all of the file it
// comes in as a plain mesh, with a warning.
func TestAddModelNamesObjectsWithoutAModelPart(t *testing.T) {
	e := newEnv(t)
	src := e.newProject(t, "Source")
	e.addBox(t, src.ID, "good", 20, 20, 20)
	e.addBox(t, src.ID, "bad", 10, 10, 10)
	file := filepath.Join(t.TempDir(), "two.3mf")
	if _, err := e.st.Export(src.ID, file, false); err != nil {
		t.Fatal(err)
	}
	one := edited(t, file, func(name, text string) string {
		if i := strings.LastIndex(text, "normal_part"); name == objectSettings && i >= 0 {
			return text[:i] + "odd_part" + text[i+len("normal_part"):]
		}
		return text
	}, nil)
	res, _ := addFile(t, e, AddModelRequest{Path: one})
	wantWarnings(t, res.Warnings, `object "bad" was left out: it has no model part that can be read`)
	if len(res.Added) != 1 || res.Added[0].Name != "good" {
		t.Errorf("%+v", res.Added)
	}
	res, _ = addFile(t, e, AddModelRequest{Path: one, Objects: []string{"good"}})
	wantWarnings(t, res.Warnings)
	_, err := e.st.AddModel(src.ID, AddModelRequest{Path: one, Objects: []string{"bad"}})
	if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Hint, `object "bad" was left out`) {
		t.Errorf("%+v", ae)
	}
	all := edited(t, file, func(name, text string) string {
		if name == objectSettings {
			return strings.ReplaceAll(text, "normal_part", "odd_part")
		}
		return text
	}, nil)
	res, _ = addFile(t, e, AddModelRequest{Path: all})
	wantWarnings(t, res.Warnings, "its parts, filaments and settings are lost")
	if len(res.Added) != 2 {
		t.Errorf("%+v", res.Added)
	}
}

func TestAddModelSaysWhenHeightRangesCannotBeRead(t *testing.T) {
	e := newEnv(t)
	file := edited(t, twoColourFile(t, e, 2, nil), inMember("Metadata/layer_config_ranges.xml", `id="1"`, `id="7"`), nil)
	res, _ := addFile(t, e, AddModelRequest{Path: file})
	wantWarnings(t, res.Warnings, "height ranges of the file could not be read")
	if strings.Contains(res.Warnings[0], "kept as it is") || res.Added[0].Ranges != 0 {
		t.Errorf("%q, %+v", res.Warnings, res.Added[0])
	}
}

// Metadata without a key is no setting, and a default outside of the listed
// choices is valid.
func TestAddModelKeepsOnlyRealSettings(t *testing.T) {
	e := newEnv(t)
	file := edited(t, twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
		o.Config.Set("support_ironing_pattern", "zig-zag")
		return nil
	}), inMember(objectSettings, "<part id", `<metadata face_count="12"/><part id`), nil)
	res, objects := addFile(t, e, AddModelRequest{Path: file})
	wantWarnings(t, res.Warnings)
	if _, ok := objects[0].Config.Get(""); ok || objects[0].Config.Value("support_ironing_pattern") != "zig-zag" {
		t.Errorf("%v", objects[0].Config)
	}
}

// From 7.3 on speeds are lists, with nil for an extruder that has none of its own.
func TestAddModelKeepsUnsetElements(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
		o.Parts[1].Config.Set("outer_wall_speed", "50,nil")
		return nil
	})
	cat, err := catalog.Load("8.0.0")
	if err != nil {
		t.Fatal(err)
	}
	dst := e.newProject(t, "Target")
	e.st.cfg.Catalog = cat
	res, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file})
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, res.Warnings)
	if v := objectsOf(t, e, dst.ID)[0].Parts[1].Config.Value("outer_wall_speed"); v != "50,nil" {
		t.Errorf("outer_wall_speed %q", v)
	}
}

// Several instances of one object become objects of their own; what is said about
// them is said once.
func TestAddModelFromAProjectWithSeveralInstances(t *testing.T) {
	e := newEnv(t)
	file := edited(t, twoColourFile(t, e, 3, func(h *handle, o *threemf.Object) error {
		o.Config.Set("not_a_setting", "1")
		return nil
	}), func(name, text string) string {
		if name != mainModel {
			return text
		}
		i := strings.Index(text, "<item ")
		j := i + strings.Index(text[i:], "/>") + 2
		return text[:j] + strings.Repeat(text[i:j], 3) + text[j:]
	}, nil)
	res, _ := addFile(t, e, AddModelRequest{Path: file})
	wantWarnings(t, res.Warnings, "uses filament 3 but this project has 2", "left out: not_a_setting")
	if len(res.Added) != 4 {
		t.Fatalf("%d objects", len(res.Added))
	}
	for _, o := range res.Added {
		if len(o.Parts) != 2 || o.Ranges != 1 {
			t.Errorf("%+v", o)
		}
	}
}

// The filament of a part that prints nothing is not one the file uses.
func TestAddModelIgnoresFilamentsOfPartsThatDoNotPrint(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{threemf.SubtypeNegative, threemf.SubtypeSupportBlocker, threemf.SubtypeSupportEnforcer} {
		file := twoColourFile(t, e, 3, func(h *handle, o *threemf.Object) error {
			o.Parts[1].Subtype = kind
			return nil
		})
		for _, filament := range []int{0, 1} {
			res, _ := addFile(t, e, AddModelRequest{Path: file, Filament: filament})
			wantWarnings(t, res.Warnings)
		}
	}
}

// A role filament of the object above the number of filaments here is left out;
// one of the whole project stays behind and is named once.
func TestAddModelFromAProjectWithRoleFilaments(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
		o.Config.Set("wall_filament", "3")
		return nil
	})
	res, objects := addFile(t, e, AddModelRequest{Path: file})
	wantWarnings(t, res.Warnings, "uses filament 3 but this project has 2")
	if _, ok := objects[0].Config.Get("wall_filament"); ok {
		t.Errorf("%v", objects[0].Config)
	}
	global := func(own string) string {
		return twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
			if own != "" {
				o.Config.Set("wall_filament", own)
			}
			h.p.Settings.SetString("wall_filament", "2")
			h.p.SetSettings(h.p.Settings)
			return nil
		})
	}
	file = global("")
	res, _ = addFile(t, e, AddModelRequest{Path: file, Copies: 2})
	wantWarnings(t, res.Warnings, "the file sets wall_filament (2 in the file, 0 here) for its whole project")
	for _, req := range []AddModelRequest{{Path: file, Overrides: map[string]any{"wall_filament": 1}}, {Path: global("1")}} {
		res, _ = addFile(t, e, req)
		wantWarnings(t, res.Warnings)
	}
	res, _ = addFile(t, e, AddModelRequest{Path: file, Filament: 1})
	if strings.Contains(strings.Join(res.Warnings, "\n"), "wall_filament") {
		t.Errorf("warnings %q", res.Warnings)
	}
}

// Everything add_model loses is named, and only that.
func TestAddModelNamesPaintingEarsCutsAndText(t *testing.T) {
	e := newEnv(t)
	base := twoColourFile(t, e, 2, nil)
	cut := func(id string) map[string]string {
		return map[string]string{"Metadata/cut_information.xml": `<objects><object id="1"><cut_id id="` + id + `" check_sum="1" connectors_cnt="0"/></object></objects>`}
	}
	painted := false
	for _, tc := range []struct {
		name, want string
		change     func(string, string) string
		more       map[string]string
	}{
		{"painting", "does not carry over painting;", func(name, text string) string {
			if painted || !strings.HasPrefix(name, "3D/Objects/") {
				return text
			}
			painted = true
			return strings.Replace(text, "<triangle ", `<triangle paint_color="4" `, 1)
		}, nil},
		{"brim ears", "does not carry over the brim ears;", nil, map[string]string{"Metadata/brim_ear_points.txt": "brim_points_format_version=1\nobject_id=1|1 1 0 5\n"}},
		{"cut", "does not carry over the cut information;", nil, cut("12")},
		{"not cut", "", nil, cut("0")},
		{"text", "does not carry over the text or emboss data", inMember(objectSettings, "</part>", `<text_info text="hi"/></part>`), nil},
		{"mesh stat", "", inMember(objectSettings, "</part>", `<mesh_stat edges_fixed="1"/></part>`), nil},
		{"variable layer height", "its height ranges now take effect", nil, map[string]string{"Metadata/layer_heights_profile.txt": "object_id=1|0;0.2;4.3;0.2\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _ := addFile(t, e, AddModelRequest{Path: edited(t, base, tc.change, tc.more)})
			if tc.want == "" {
				wantWarnings(t, res.Warnings)
			} else {
				wantWarnings(t, res.Warnings, tc.want)
			}
		})
	}
}

// boundsOf is the box of each part on the bed, by name, moved by more.
func boundsOf(t *testing.T, p *threemf.Project, o *threemf.Object, more mesh.Matrix) map[string][2][3]float64 {
	t.Helper()
	out := map[string][2][3]float64{}
	for _, part := range o.Parts {
		m, err := p.LoadMesh(part)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := m.Transformed(part.ComponentTransform).Transformed(p.ItemsOf(o.ID)[0].Transform).Transformed(more).BBox()
		var box [2][3]float64
		for k := range box[0] {
			box[0][k], box[1][k] = float64(b.Min[k]), float64(b.Max[k])
		}
		out[part.Name] = box
	}
	return out
}

// Each part stays in its exact place among the others: with parts that are turned
// themselves, a mirrored instance, and a rotation and scale of the request.
func TestAddModelFromAProjectKeepsPartsInPlace(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name string
		item mesh.Matrix
		req  AddModelRequest
	}{
		{"turned and scaled", mesh.Compose(mesh.RotateZ(2.1), mesh.Translate(90, 120, 30)), AddModelRequest{Rotation: [3]float64{20, 10, 35}, Scale: [3]float64{1.5, 1, 2}}},
		{"mirrored", mesh.Compose(mesh.Scale(-1.5, 1, 2), mesh.RotateX(0.4), mesh.RotateZ(0.7), mesh.Translate(130, 120, 30)), AddModelRequest{}},
		{"mirrored, turned and scaled", mesh.Compose(mesh.Scale(1, -1, 1), mesh.Translate(130, 120, 30)), AddModelRequest{Rotation: [3]float64{0, 90, 15}, ScaleAll: 0.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := twoColourFile(t, e, 2, func(h *handle, o *threemf.Object) error {
				for _, p := range []struct {
					name, kind string
					at         mesh.Matrix
				}{
					{"tilted", threemf.SubtypeNormal, mesh.Compose(mesh.RotateX(0.3), mesh.Scale(1, -1, 1), mesh.Translate(12, 3, 5))},
					{"modifier", threemf.SubtypeModifier, mesh.Compose(mesh.RotateX(1), mesh.Translate(-60, 3, 5))},
				} {
					if _, err := h.p.AddPart(o.ID, threemf.PartSpec{Subtype: p.kind, Name: p.name, Mesh: mesh.Box(3, 4, 5), Transform: &p.at}); err != nil {
						return err
					}
				}
				o.Parts[0], o.Parts[3] = o.Parts[3], o.Parts[0] // a modifier first
				return h.setItemT(o.ID, 0, tc.item)
			})
			sp, err := threemf.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			defer sp.Close()
			req := tc.req
			l := linearFor([3]float64{orOne(req.Scale[0]) * orOne(req.ScaleAll), orOne(req.Scale[1]) * orOne(req.ScaleAll), orOne(req.Scale[2]) * orOne(req.ScaleAll)}, req.Rotation)
			want := boundsOf(t, sp, sp.Objects[0], l)
			dst := e.newProject(t, "Target")
			req.Path, req.Copies = file, 2
			if _, err := e.st.AddModel(dst.ID, req); err != nil {
				t.Fatal(err)
			}
			if err := e.st.read(dst.ID, func(h *handle) error {
				for _, o := range h.p.Objects {
					got := boundsOf(t, h.p, o, mesh.Identity())
					if len(got) != 4 {
						t.Fatalf("parts %v", got)
					}
					for name := range want {
						// Relative to one part: only the place of the object may differ.
						for side := range want[name] {
							for k := range want[name][side] {
								g, w := got[name][side][k]-got["tilted"][0][k], want[name][side][k]-want["tilted"][0][k]
								if math.Abs(g-w) > 2e-3 {
									t.Errorf("%s, %s: side %d axis %d is at %.4f, want %.4f", o.Name, name, side, k, g, w)
								}
							}
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Supports of its own, from the file, make an object keep its whole box free on a
// plate that is nearly full, and it stays an ordinary object on a by-object plate.
func TestAddModelWithSupportsOfTheFile(t *testing.T) {
	e := newEnv(t)
	src := e.newProject(t, "Source")
	from := e.addMesh(t, src.ID, "ell", ellMesh(80, 60, 15, 3), AddModelRequest{}).Added[0]
	export := func() string {
		file := filepath.Join(t.TempDir(), "ell.3mf")
		if _, err := e.st.Export(src.ID, file, false); err != nil {
			t.Fatal(err)
		}
		return file
	}
	plain := export()
	e.set(t, src.ID, "object", from.Name, map[string]any{"enable_support": true})
	supported := export()
	// Twelve fit by their outlines, not by their boxes.
	addFile(t, e, AddModelRequest{Path: plain, Copies: 12, Plate: 1})
	dst := e.newProject(t, "Full")
	_, err := e.st.AddModel(dst.ID, AddModelRequest{Path: supported, Copies: 12, Plate: 1})
	wantCode(t, err, CodeConflict)
	apart := func(id string, gap float64) {
		t.Helper()
		fs, _ := flatsOn(t, e, id, 1)
		for i := range fs {
			for j := range fs[:i] {
				if d := rectDistance(fs[i].box, fs[j].box); d < gap-1e-3 {
					t.Errorf("the boxes of %d and %d are %.3f mm apart, want %g", i, j, d, gap)
				}
			}
		}
	}
	if _, err := e.st.AddModel(dst.ID, AddModelRequest{Path: supported, Copies: 6, Plate: 1}); err != nil {
		t.Fatal(err)
	}
	apart(dst.ID, PlacementGap)

	seq := e.newProject(t, "Sequence")
	e.set(t, seq.ID, "", "", map[string]any{"print_sequence": "by object"})
	res, err := e.st.AddModel(seq.ID, AddModelRequest{Path: supported, Copies: 2, Plate: 1})
	if err != nil {
		t.Fatal(err)
	}
	wantWarnings(t, res.Warnings)
	var gap float64
	if err := e.st.read(seq.ID, func(h *handle) error { gap = math.Max(PlacementGap, h.seqGap(1)); return nil }); err != nil {
		t.Fatal(err)
	}
	apart(seq.ID, gap)
	for _, o := range objectsOf(t, e, seq.ID) {
		if o.Config.Value("enable_support") != "1" {
			t.Errorf("%s: %v", o.Name, o.Config)
		}
	}
}

// oversized adds a member that says it inflates to 3 GB.
func oversized(t *testing.T, file, member string) string {
	t.Helper()
	zr, err := zip.OpenReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := filepath.Join(t.TempDir(), "huge.3mf")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, m := range zr.File {
		if m.Name == member {
			continue
		}
		if err := zw.Copy(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := zw.CreateRaw(&zip.FileHeader{Name: member, Method: zip.Deflate, UncompressedSize64: 3 << 30}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A member over the size limit refuses the file, also when the plain reader
// stops at another error before it gets there.
func TestAddModelRefusesAnOversizedMember(t *testing.T) {
	e := newEnv(t)
	base := twoColourFile(t, e, 2, nil)
	last := ""
	sp, err := threemf.Open(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range sp.Objects[0].Parts {
		last = strings.TrimPrefix(p.Mesh.Path, "/")
	}
	sp.Close()
	broken := edited(t, base, inMember(mainModel, "<component ", `<component p:path="/3D/none.model" objectid="1"/><component `), nil)
	if _, err := mesh.Read3MF(oversized(t, broken, last)); err == nil || errors.Is(err, mesh.ErrTooLarge) {
		t.Fatalf("the plain reader should stop at the missing member: %v", err)
	}
	dst := e.newProject(t, "Target")
	for _, file := range []string{oversized(t, base, last), oversized(t, broken, last), oversized(t, base, objectSettings)} {
		_, err := e.st.AddModel(dst.ID, AddModelRequest{Path: file})
		if ae := wantCode(t, err, CodeInvalidInput); !strings.Contains(ae.Message, "too large") {
			t.Errorf("%v", ae)
		}
		if _, err := e.st.OpenProject(OpenRequest{Path: file, Name: "Huge"}); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("open_project: %v", err)
		}
	}
	// A member nobody needs does not matter, until a part asks for it.
	sp, err = threemf.Open(oversized(t, base, "3D/Objects/other.model"))
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()
	sp.Objects[0].Parts[1].Mesh.Path = "/3D/Objects/other.model"
	if _, _, err := fileParts(sp, sp.Objects[0], mesh.Identity()); !errors.Is(err, mesh.ErrTooLarge) {
		t.Errorf("fileParts: %v", err)
	}
}

// Only a file with the settings of a slicer has parts and settings to lose.
func TestAddModelWarnsOfLostSettingsOnlyWhenThereAreSome(t *testing.T) {
	e := newEnv(t)
	model := `<model unit="millimeter"><resources><object id="1" type="model"><mesh><vertices><vertex x="0" y="0" z="0"/><vertex x="20" y="0" z="0"/><vertex x="0" y="20" z="0"/><vertex x="0" y="0" z="20"/></vertices><triangles><triangle v1="0" v2="2" v3="1"/><triangle v1="0" v2="1" v3="3"/><triangle v1="1" v2="2" v3="3"/><triangle v1="0" v2="3" v3="2"/></triangles></mesh></object></resources><build><item objectid="1"/></build></model>`
	pack := func(members map[string]string) string {
		file := filepath.Join(t.TempDir(), "plain.3mf")
		f, err := os.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		zw := zip.NewWriter(f)
		for name, text := range members {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, text); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return file
	}
	// The project reader does not take names with a leading slash.
	plain := pack(map[string]string{"/3D/3dmodel.model": model})
	if _, err := threemf.Open(plain); err == nil {
		t.Fatal("the project reader takes the file: the test shows nothing")
	}
	res, _ := addFile(t, e, AddModelRequest{Path: plain})
	wantWarnings(t, res.Warnings)
	res, _ = addFile(t, e, AddModelRequest{Path: pack(map[string]string{"/3D/3dmodel.model": model, "/metadata/Model_Settings.config": "<config/>"})})
	wantWarnings(t, res.Warnings, "cannot be read as a slicer project")
}

// A project-wide role filament is named only when it would change the print.
func TestRolesBehindOnlyNamesWhatChanges(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name, key, value string
		own, letters     int
		support          string
		want             bool
	}{
		{"1 is the own filament elsewhere", "wall_filament", "1", 2, 2, "", false},
		{"all prints with it anyway", "wall_filament", "2", 2, 2, "", false},
		{"the letters do not", "wall_filament", "2", 2, 1, "", true},
		{"no supports", "support_interface_filament", "2", 1, 1, "", false},
		{"supports", "support_interface_filament", "2", 1, 1, "1", true},
		{"supports of the same filament", "support_filament", "2", 2, 2, "1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := twoColourFile(t, e, tc.letters, func(h *handle, o *threemf.Object) error {
				o.Config.Set("extruder", strconv.Itoa(tc.own))
				o.Parts[0].Config.Delete("extruder")
				o.Parts[1].Config.Set("extruder", strconv.Itoa(tc.letters))
				if tc.support != "" {
					o.Config.Set("enable_support", tc.support)
				}
				h.p.Settings.SetString(tc.key, tc.value)
				h.p.SetSettings(h.p.Settings)
				return nil
			})
			res, _ := addFile(t, e, AddModelRequest{Path: file})
			if tc.want {
				wantWarnings(t, res.Warnings, "the file sets "+tc.key)
			} else {
				wantWarnings(t, res.Warnings)
			}
		})
	}
}

// A part left alone with a filament this project lacks gets that of its object.
func TestAddModelLonePartFallsBackToTheFilamentOfItsObject(t *testing.T) {
	e := newEnv(t)
	file := twoColourFile(t, e, 3, func(h *handle, o *threemf.Object) error {
		o.Config.Set("extruder", "2")
		o.Parts[0].Subtype = "odd_part"
		return nil
	})
	res, _ := addFile(t, e, AddModelRequest{Path: file})
	wantWarnings(t, res.Warnings, "was left out", "what used it prints with filament 2")
	if o := res.Added[0]; len(o.Parts) != 1 || o.Filament != 2 {
		t.Errorf("%+v", o)
	}
}

package stepconv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
)

// somePython is a file that exists; the tests never start it.
var somePython = func() string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return exe
}()

const header = "ISO-10303-21;\nHEADER;\n"

func stepFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "Model é.STEP")
	if err := os.WriteFile(p, []byte(text), 0o444); err != nil {
		t.Fatal(err)
	}
	return p
}

// fake stands in for the Python: it writes the manifest and the meshes.
func fake(manifest string, meshes ...*mesh.Mesh) Converter {
	return Converter{Python: somePython, run: func(_ context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error) {
		dir := spec.Args[3]
		for i, m := range meshes {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.stl", i)), mesh.WriteBinarySTL(m), 0o600); err != nil {
				return slicer.ExecResult{}, err
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "loaded"), nil, 0o600); err != nil {
			return slicer.ExecResult{}, err
		}
		if manifest != "" {
			return slicer.ExecResult{}, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600)
		}
		fmt.Fprintln(spec.Stderr, "first line\nthe last line")
		return slicer.ExecResult{Signaled: true, Signal: 11}, nil
	}}
}

func wantError(t *testing.T, err error, parts ...string) {
	t.Helper()
	var se *Error
	if !errors.As(err, &se) {
		t.Fatalf("want an *Error, got %v", err)
	}
	for _, p := range parts {
		if !strings.Contains(se.Message+" | "+se.Hint, p) {
			t.Errorf("%q is not in %q | %q", p, se.Message, se.Hint)
		}
	}
	if se.Hint == "" {
		t.Error("no hint")
	}
}

// noLeftovers checks that the working folder of a conversion is gone.
func noLeftovers(t *testing.T) {
	t.Helper()
	cache, err := domain.CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "step-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestConvertParts(t *testing.T) {
	src := stepFile(t, header)
	inside := mesh.Box(1, 2, 3)
	for i := range inside.Triangles {
		inside.Triangles[i][0], inside.Triangles[i][1] = inside.Triangles[i][1], inside.Triangles[i][0]
	}
	c := fake(`{"solids":[{"name":"pin","colour":"#FF0000","volume":6},{"name":"Pin\n","colour":"","volume":1000},{"name":"","colour":"","volume":6}],"loose_faces":2,"tolerance":0.01}`,
		inside, mesh.Box(10, 10, 10), mesh.Box(1, 2, 3))
	res, err := c.Convert(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range res.Parts {
		names = append(names, p.Name)
		if p.Mesh.SignedVolume() <= 0 {
			t.Errorf("%s is inside out", p.Name)
		}
	}
	if got := strings.Join(names, "|"); got != "pin|Pin 2|solid 3" {
		t.Errorf("names = %s", got)
	}
	if res.Parts[0].Colour != "#FF0000" || res.Triangles != 36 || res.Tolerance != 0.01 {
		t.Errorf("result = %+v", res)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "2 surface(s)") {
		t.Errorf("warnings = %q", res.Warnings)
	}
	if data, _ := os.ReadFile(src); string(data) != header {
		t.Error("the source changed")
	}
	noLeftovers(t)
}

func TestConvertGivesTheConverterACopy(t *testing.T) {
	src := stepFile(t, header)
	c := Converter{Python: somePython, run: func(_ context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error) {
		if spec.Args[0] != "-I" || spec.Args[2] == src || strings.Contains(spec.Args[2], "é") {
			t.Errorf("args = %q", spec.Args)
		}
		if data, err := os.ReadFile(spec.Args[2]); err != nil || string(data) != header {
			t.Errorf("copy = %q, %v", data, err)
		}
		if err := os.WriteFile(filepath.Join(spec.Args[3], "loaded"), nil, 0o600); err != nil {
			t.Error(err)
		}
		return slicer.ExecResult{}, nil
	}}
	_, err := c.Convert(context.Background(), src)
	wantError(t, err, "without a result")
}

func TestConvertWarnsOfABadMesh(t *testing.T) {
	open := mesh.Box(10, 10, 10)
	open.Triangles = open.Triangles[1:]
	res, err := fake(`{"solids":[{"name":"a","volume":1000},{"name":"b","volume":1100}],"tolerance":0.01}`, open, mesh.Box(10, 10, 10)).Convert(context.Background(), stepFile(t, header))
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(res.Warnings, "\n")
	if !strings.Contains(all, "gaps in a:") || !strings.Contains(all, "b (1000 instead of 1100 mm3)") {
		t.Errorf("warnings = %s", all)
	}
}

func TestConvertErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		manifest string
		want     []string
	}{
		"unreadable": {`{"error":"unreadable","message":"the file is damaged"}`, []string{"cannot be converted", "damaged", "STL or 3MF"}},
		"no solids":  {`{"error":"no_solids","message":"it holds no solid bodies"}`, []string{"nothing to print", "solid body"}},
		"too many":   {`{"error":"too_many_triangles","message":"its mesh has more"}`, []string{"too large"}},
		"no kernel":  {`{"error":"no_opencascade","message":"No module"}`, []string{"cadquery", domain.EnvStepPython, "No module"}},
		"incomplete": {`{"error":"incomplete","message":"1 of its 3 solid bodies are missing"}`, []string{"damaged or incomplete: 1 of its 3", "nothing was added", "again as STEP"}},
		"distorted":  {`{"error":"distorted","message":"it places 1 part(s) scaled"}`, []string{"it places 1 part(s) scaled; nothing was added", "real size, without scaled or mirrored instances"}},
		"empty":      {`{"solids":[]}`, []string{"no solid bodies"}},
		"no mesh":    {`{"solids":[{"name":"a","volume":1}]}`, []string{`"a"`, "could not be turned into a mesh"}},
		"crash":      {"", []string{"signal 11", "the last line"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := fake(tc.manifest).Convert(context.Background(), stepFile(t, header))
			wantError(t, err, tc.want...)
			noLeftovers(t)
		})
	}
}

func TestConvertRefusesOtherFiles(t *testing.T) {
	c := Converter{Python: somePython, run: func(context.Context, slicer.ExecSpec) (slicer.ExecResult, error) {
		t.Error("the converter was started")
		return slicer.ExecResult{}, nil
	}}
	for _, text := range []string{"", "solid cube"} {
		_, err := c.Convert(context.Background(), stepFile(t, text))
		wantError(t, err, "is not a STEP file")
	}
	_, err := c.Convert(context.Background(), t.TempDir())
	wantError(t, err, "is not a file")
	big := filepath.Join(t.TempDir(), "big.step")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxBytes + 1); err != nil { // sparse: takes no space
		t.Fatal(err)
	}
	f.Close()
	_, err = c.Convert(context.Background(), big)
	wantError(t, err, "over 200 MB")
}

func TestConvertStops(t *testing.T) {
	wait := func(ctx context.Context, _ slicer.ExecSpec) (slicer.ExecResult, error) {
		<-ctx.Done()
		return slicer.ExecResult{Killed: true}, nil
	}
	_, err := Converter{Python: somePython, run: wait, limit: 10 * time.Millisecond}.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "took longer than")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Converter{Python: somePython, run: wait}).Convert(ctx, stepFile(t, header)); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	noLeftovers(t)
}

func TestConvertWithoutPython(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("PATH", t.TempDir())
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")
	_, err := Converter{}.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "no Python with Open CASCADE was found", "cadquery", domain.EnvStepPython, "STL or 3MF")
}

func touch(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestConvertNumberedSolids(t *testing.T) {
	// A part reference that is a number is a part id, so no solid is named so.
	res, err := fake(`{"solids":[{"name":"1","volume":6},{"name":"2","volume":6},{"name":"3","volume":6},{"name":"","volume":6},{"name":"solid 1","volume":6}]}`,
		mesh.Box(1, 2, 3), mesh.Box(1, 2, 3), mesh.Box(1, 2, 3), mesh.Box(1, 2, 3), mesh.Box(1, 2, 3)).Convert(context.Background(), stepFile(t, header))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range res.Parts {
		names = append(names, p.Name)
	}
	if got := strings.Join(names, "|"); got != "solid 1|solid 2|solid 3|solid 4|solid 1 2" {
		t.Errorf("names = %s", got)
	}
}

func TestConvertWarnsOfWhatWasLeftOut(t *testing.T) {
	res, err := fake(`{"solids":[{"name":"a","volume":6}],"unused_bodies":2,"dead_styles":3}`, mesh.Box(1, 2, 3)).Convert(context.Background(), stepFile(t, header))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 2 || !strings.Contains(res.Warnings[0], "2 solid body(s)") || !strings.Contains(res.Warnings[1], "3 reference(s) in the colours") {
		t.Errorf("warnings = %q", res.Warnings)
	}
}

// A Python that ends before Open CASCADE is loaded says nothing about the file.
func TestConvertTriesTheNextPythonAfterACrash(t *testing.T) {
	ends := map[string]slicer.ExecResult{
		"signal":      {Signaled: true, Signal: 11},
		"code":        {ExitCode: 3},
		"windows":     {ExitCode: -1073741819},
		"no error":    {},
		"failed code": {ExitCode: 1},
	}
	for name, end := range ends {
		for _, loaded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, loaded %v", name, loaded), func(t *testing.T) {
				pythons := homeWithPythons(t, "a", "b")
				var used []string
				c := Converter{run: func(ctx context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error) {
					used = append(used, spec.Exe)
					if spec.Exe == pythons[1] {
						if _, err := os.Stat(filepath.Join(spec.Args[3], "loaded")); err == nil {
							t.Error("the marker of the first attempt is still there")
						}
						return fake(`{"solids":[{"name":"a","volume":6}]}`, mesh.Box(1, 2, 3)).run(ctx, spec)
					}
					if loaded {
						if err := os.WriteFile(filepath.Join(spec.Args[3], "loaded"), nil, 0o600); err != nil {
							t.Error(err)
						}
					}
					return end, nil
				}}
				_, err := c.Convert(context.Background(), stepFile(t, header))
				if loaded && end.ExitCode != 1 { // the file did it
					wantError(t, err, "ended without a result")
					if len(used) != 1 {
						t.Errorf("used %q", used)
					}
				} else if err != nil || len(used) != 2 {
					t.Errorf("used %q, %v", used, err)
				}
			})
		}
	}
	// With no other Python the error is about the Python.
	c := Converter{Python: somePython, run: func(context.Context, slicer.ExecSpec) (slicer.ExecResult, error) { return ends["signal"], nil }}
	_, err := c.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "STEP files need Open CASCADE", "could not run the converter (signal 11)")
}

func TestConvertUnchecked(t *testing.T) {
	res, err := fake(`{"solids":[{"name":"a","volume":6}],"unchecked":true}`, mesh.Box(1, 2, 3)).Convert(context.Background(), stepFile(t, header))
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "missing data") {
		t.Errorf("result = %+v, %v", res, err)
	}
}

func TestConvertRefusesAWrongConfiguredPython(t *testing.T) {
	c := Converter{run: func(context.Context, slicer.ExecSpec) (slicer.ExecResult, error) {
		t.Error("something was started")
		return slicer.ExecResult{}, nil
	}}
	for python, want := range map[string]string{
		"python3":                             "is not an absolute path",
		filepath.Join(t.TempDir(), "python3"): "does not exist",
		t.TempDir():                           "is a folder",
	} {
		c.Python = python
		_, err := c.Convert(context.Background(), stepFile(t, header))
		wantError(t, err, "STEP files need Open CASCADE", domain.EnvStepPython+" is ", want)
	}
	noLeftovers(t)
}

// homeWithPythons makes a home folder with environments that have Open CASCADE
// and returns their interpreters.
func homeWithPythons(t *testing.T, names ...string) []string {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "PATH": t.TempDir(), "VIRTUAL_ENV": "", "CONDA_PREFIX": ""} {
		t.Setenv(k, v)
	}
	var out []string
	for _, name := range names {
		env := filepath.Join(home, ".venvs", name)
		exe, site := filepath.Join(env, "bin", "python3"), filepath.Join(env, "lib", "python3.14", "site-packages")
		if os.PathSeparator == '\\' {
			exe, site = filepath.Join(env, "Scripts", "python.exe"), filepath.Join(env, "Lib", "site-packages")
		}
		touch(t, exe)
		touch(t, filepath.Join(site, "OCP", "__init__.py"))
		out = append(out, exe)
	}
	return out
}

func TestConvertTriesTheNextPython(t *testing.T) {
	pythons := homeWithPythons(t, "a", "b", "c", "d", "e")
	good := fake(`{"solids":[{"name":"a","volume":6}]}`, mesh.Box(1, 2, 3)).run
	var used []string
	var deadlines []time.Time
	works := true
	run := func(ctx context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error) {
		used = append(used, spec.Exe)
		at, _ := ctx.Deadline()
		deadlines = append(deadlines, at)
		switch spec.Exe {
		case pythons[0]:
			return slicer.ExecResult{}, errors.New("bad executable")
		case pythons[1]:
			return fake(`{"error":"no_opencascade","message":"No module"}`).run(ctx, spec)
		case pythons[2]: // Python itself does not work; the result of the one before must not count
			fmt.Fprintln(spec.Stderr, "No module named 'encodings'")
			return slicer.ExecResult{ExitCode: 1}, nil
		}
		if works {
			return good(ctx, spec)
		}
		return fake(`{"error":"no_opencascade","message":"No module"}`).run(ctx, spec)
	}
	if _, err := (Converter{run: run}).Convert(context.Background(), stepFile(t, header)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(used, "|") != strings.Join(pythons[:4], "|") {
		t.Errorf("used %q", used)
	}
	for _, at := range deadlines {
		if at != deadlines[0] {
			t.Error("an attempt got a time limit of its own")
		}
	}
	works = false
	_, err := Converter{run: run}.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "STEP files need Open CASCADE", "bad executable", "No module", "encodings", pythons[4])
	// A configured Python is the only one.
	used = nil
	_, err = Converter{Python: pythons[1], run: run}.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "cannot load Open CASCADE")
	if len(used) != 1 {
		t.Errorf("used %q", used)
	}
}

func TestConvertStopsAtADamagedFile(t *testing.T) {
	homeWithPythons(t, "a", "b")
	n := 0
	_, err := Converter{run: func(ctx context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error) {
		n++
		return fake(`{"error":"incomplete","message":"x"}`).run(ctx, spec)
	}}.Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "damaged or incomplete")
	if n != 1 {
		t.Errorf("%d attempts", n)
	}
}

func TestConvertRemovesStaleFolders(t *testing.T) {
	cache, err := domain.CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleAge)
	for _, name := range []string{"step-old/model.step", "step-new/model.step", "other-old/x", "step-file"} {
		p := filepath.Join(cache, filepath.FromSlash(name))
		touch(t, p)
		top := filepath.Join(cache, strings.Split(name, "/")[0])
		t.Cleanup(func() { os.RemoveAll(top) })
		if !strings.Contains(name, "new") {
			if err := os.Chtimes(top, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, err = fake(`{"error":"incomplete","message":"x"}`).Convert(context.Background(), stepFile(t, header))
	wantError(t, err, "incomplete")
	for name, want := range map[string]bool{"step-old": false, "step-new": true, "other-old": true, "step-file": true} {
		if _, err := os.Stat(filepath.Join(cache, name)); (err == nil) != want {
			t.Errorf("%s: %v, want it kept: %v", name, err, want)
		}
	}
}

func TestPythonsIn(t *testing.T) {
	touch := func(p string) { touch(t, p) }
	unix, win, none, several := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for _, p := range []string{"bin/python3", "bin/python3.11", "lib/python3.11/site-packages/OCP.cpython-311-darwin.so", "lib/python3.12/site-packages/numpy/__init__.py", "lib/python3.13/site-packages/OCP/__init__.py"} {
		touch(filepath.Join(several, filepath.FromSlash(p)))
	}
	touch(filepath.Join(unix, "bin", "python3"))
	touch(filepath.Join(unix, "lib", "python3.14", "site-packages", "OCP", "__init__.py"))
	touch(filepath.Join(win, "Scripts", "python.exe"))
	touch(filepath.Join(win, "Lib", "site-packages", "OCP.cp312-win_amd64.pyd"))
	touch(filepath.Join(none, "bin", "python3"))
	touch(filepath.Join(none, "lib", "python3.14", "site-packages", "ocp_gordon", "__init__.py"))
	for _, tc := range []struct {
		prefix, goos string
		want         []string
	}{
		{unix, "darwin", []string{filepath.Join(unix, "bin", "python3")}},
		{win, "windows", []string{filepath.Join(win, "Scripts", "python.exe")}},
		{none, "linux", nil},
		// python3 may be any version, so python3.11 is the one for its folder.
		{several, "linux", []string{filepath.Join(several, "bin", "python3"), filepath.Join(several, "bin", "python3.11")}},
	} {
		if got := pythonsIn(tc.prefix, tc.goos); !slices.Equal(got, tc.want) {
			t.Errorf("pythonsIn(%s, %s) = %q, want %q", tc.prefix, tc.goos, got, tc.want)
		}
	}
}

func TestFindPythons(t *testing.T) {
	want := homeWithPythons(t, "cad", "old")
	// The active environment comes first and is not listed twice.
	active := filepath.Dir(filepath.Dir(want[1]))
	t.Setenv("VIRTUAL_ENV", active)
	t.Setenv("CONDA_PREFIX", active)
	if got := FindPythons(); !slices.Equal(got, []string{want[1], want[0]}) {
		t.Errorf("FindPythons = %q, want %q", got, want)
	}
}

func TestVolumeToleranceIsMeaningful(t *testing.T) {
	// A ball of 1 mm meshed at the angle limit stays well inside the warning.
	if err := 1 - math.Pow(math.Cos(angle/2), 3); err > volumeTolerance/2 {
		t.Errorf("a small ball loses %.3f of its volume", err)
	}
}

func TestHasGapsIgnoresSlivers(t *testing.T) {
	// A tetrahedron whose edge 0-1 is split by a vertex on one side only, closed
	// by the flat triangle 0-1-4.
	m := &mesh.Mesh{
		Vertices:  [][3]float32{{0, 0, 0}, {2, 0, 0}, {0, 2, 0}, {0, 0, 2}, {1, 0, 0}},
		Triangles: [][3]uint32{{0, 2, 1}, {0, 4, 3}, {4, 1, 3}, {0, 3, 2}, {1, 2, 3}, {0, 1, 4}},
	}
	if hasGaps(m) {
		t.Error("a closed mesh with a sliver has gaps")
	}
	m.Triangles = m.Triangles[:5]
	if !hasGaps(m) {
		t.Error("the missing triangle was not seen")
	}
}

// The paths in messages are for people: a Windows path keeps its single backslashes.
func TestMessagesShowPathsAsTheyAre(t *testing.T) {
	const python = `C:\no such\python.exe`
	if err := CheckPython(python); err == nil || !strings.Contains(err.Error(), `"`+python+`"`) {
		t.Errorf("CheckPython: %v", err)
	}
	_, err := Converter{}.Convert(context.Background(), `C:\no such\part.step`)
	wantError(t, err, `C:\no such\part.step`)
}

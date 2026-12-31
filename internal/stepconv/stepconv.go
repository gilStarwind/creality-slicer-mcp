// Package stepconv turns a STEP file into triangle meshes.
//
// STEP describes exact surfaces, so reading it needs a geometry kernel. The
// command line of Creality Print has none to offer: the STEP reader is commented
// out of Model::read_from_file in 7.2.1, 7.3.0 and 8.0.0, and 8.0 refuses such a
// file with exit code -6. The package therefore uses Open CASCADE from a Python
// the user already has (the cadquery and build123d packages bring it) and says
// what is missing when there is none.
package stepconv

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/mesh"
	"github.com/sairaph/creality-slicer-mcp/internal/slicer"
)

// How fine the mesh is: at most Tolerance mm between the mesh and the true
// surface, and at most angle radians between neighbouring triangles, so small
// curves stay round. A layer line is ten times coarser.
const (
	Tolerance = 0.01
	angle     = 0.1
)

// Limits that keep a broken or huge file from hanging the server.
const (
	maxBytes     = 200 << 20
	maxSolids    = 500
	maxTriangles = 3_000_000
	timeout      = 3 * time.Minute
)

// staleAge is the age of a conversion folder that no server uses any more.
const staleAge = time.Hour

// volumeTolerance is how far the volume of a mesh may be from the exact one
// before the result warns.
const volumeTolerance = 0.02

//go:embed convert.py
var script []byte

// Error is a STEP file that cannot be converted, with what to do about it.
type Error struct {
	Message string
	Hint    string
}

func (e *Error) Error() string { return e.Message }

// Part is one solid of the file, in file coordinates (mm).
type Part struct {
	Name   string // unique in the file
	Colour string // "#RRGGBB", or empty when the file gives none
	Mesh   *mesh.Mesh
}

// Result is a converted file.
type Result struct {
	Parts     []Part
	Tolerance float64 // mm, Tolerance or more for a model over 1000 mm
	Triangles int
	Warnings  []string
}

// Converter converts STEP files. The zero value looks for a Python itself.
type Converter struct {
	// Python is the only interpreter to use; empty looks for some (see FindPythons).
	Python string
	// run starts the converter; nil is slicer.RunProcess. limit replaces timeout.
	// Tests set them.
	run   func(ctx context.Context, spec slicer.ExecSpec) (slicer.ExecResult, error)
	limit time.Duration
}

type manifest struct {
	Error      string  `json:"error"`
	Message    string  `json:"message"`
	LooseFaces int     `json:"loose_faces"`
	Tolerance  float64 `json:"tolerance"`
	Unchecked  bool    `json:"unchecked"` // it could not be checked for missing data
	// UnusedBodies belong to no part of the file; DeadStyles are references in
	// colours, styles or product categories that lead to nothing.
	UnusedBodies int `json:"unused_bodies"`
	DeadStyles   int `json:"dead_styles"`
	Solids       []struct {
		Name   string  `json:"name"`
		Colour string  `json:"colour"`
		Volume float64 `json:"volume"`
	} `json:"solids"`
}

const exportHint = "export the model from the CAD program again as STEP, or as STL or 3MF and add that file"

// Convert reads the solids of a STEP file. The file is only read: the converter
// works on a copy in a folder of its own that is removed afterwards. A file that
// cannot be converted is an *Error; ctx ends a running conversion.
func (c Converter) Convert(ctx context.Context, path string) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cache, err := domain.CacheDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, fmt.Errorf("could not create the cache folder: %w", err)
	}
	removeStale(cache)
	dir, err := os.MkdirTemp(cache, "step-")
	if err != nil {
		return nil, fmt.Errorf("could not make a folder for the conversion: %w", err)
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "model.step")
	if err := copyStep(path, src); err != nil {
		return nil, err
	}
	var pythons []string
	if c.Python != "" {
		if err := CheckPython(c.Python); err != nil {
			return nil, noPython(err.Error())
		}
		pythons = []string{c.Python}
	} else if pythons = FindPythons(); len(pythons) == 0 {
		return nil, noPython("no Python with Open CASCADE was found")
	}
	prog := filepath.Join(dir, "convert.py")
	if err := os.WriteFile(prog, script, 0o600); err != nil {
		return nil, fmt.Errorf("could not write the converter: %w", err)
	}

	limit := c.limit
	if limit == 0 {
		limit = timeout
	}
	runCtx, cancel := context.WithTimeout(ctx, limit) // for all attempts together
	defer cancel()
	var failed []string
	for _, python := range pythons {
		m, why, err := c.attempt(ctx, runCtx, limit, python, prog, src, dir)
		if err != nil {
			return nil, err
		}
		if why == "" {
			return m.result(dir)
		}
		failed = append(failed, why)
	}
	return nil, noPython(strings.Join(failed, "; "))
}

// attempt runs the converter with one Python and returns its manifest. why is not
// empty when this Python cannot run the converter, and another one may.
func (c Converter) attempt(ctx, runCtx context.Context, limit time.Duration, python, prog, src, dir string) (m manifest, why string, err error) {
	run := c.run
	if run == nil {
		run = slicer.RunProcess
	}
	loaded := filepath.Join(dir, "loaded") // the converter writes it once Open CASCADE is loaded
	for _, old := range []string{filepath.Join(dir, "manifest.json"), loaded} {
		_ = os.Remove(old) // of an earlier attempt
	}
	var output tail
	res, err := run(runCtx, slicer.ExecSpec{Exe: python, Stdout: &output, Stderr: &output, Args: []string{
		"-I", prog, src, dir,
		strconv.FormatFloat(Tolerance, 'g', -1, 64), strconv.FormatFloat(angle, 'g', -1, 64),
		strconv.Itoa(maxSolids), strconv.Itoa(maxTriangles), strconv.Itoa(int(limit/time.Second) + 10),
	}})
	switch {
	case err != nil:
		return m, fmt.Sprintf("the Python \"%s\" could not be started: %v", python, err), nil
	case res.Killed && ctx.Err() != nil:
		return m, "", ctx.Err()
	case res.Killed:
		return m, "", &Error{fmt.Sprintf("converting the STEP file took longer than %s and was stopped", limit), "simplify the model in the CAD program, or export it as STL or 3MF and add that file"}
	}
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil {
		how := fmt.Sprintf("exit code %d", res.ExitCode)
		if res.Signaled {
			how = fmt.Sprintf("signal %d", res.Signal)
		}
		if last := output.lastLine(); last != "" {
			how += ": " + last
		}
		// Before the marker, or with the exit code of a failed Python, it is not the file.
		if _, err := os.Stat(loaded); err != nil || res.ExitCode == 1 && !res.Signaled {
			return m, fmt.Sprintf("the Python \"%s\" could not run the converter (%s)", python, how), nil
		}
		return m, "", &Error{"the STEP converter ended without a result (" + how + ")", exportHint}
	}
	switch m.Error {
	case "":
	case "no_opencascade":
		return m, fmt.Sprintf("the Python \"%s\" cannot load Open CASCADE (%s)", python, m.Message), nil
	case "incomplete":
		return m, "", &Error{"the STEP file is damaged or incomplete: " + m.Message + "; nothing was added", exportHint}
	case "distorted":
		return m, "", &Error{"the STEP file cannot be converted truly: " + m.Message + "; nothing was added", "export it again with every part modelled at its real size, without scaled or mirrored instances, or as STL or 3MF"}
	case "no_solids":
		return m, "", &Error{"the STEP file has nothing to print: " + m.Message, "join the surfaces into a solid body in the CAD program and export it again"}
	case "too_many_solids", "too_many_triangles":
		return m, "", &Error{"the STEP file is too large: " + m.Message, "export the parts you want to print as files of their own, or as STL or 3MF"}
	default:
		return m, "", &Error{"the STEP file cannot be converted: " + m.Message, exportHint}
	}
	return m, "", nil
}

// removeStale removes the folders of conversions that a killed server left. No
// conversion runs for as long as staleAge.
func removeStale(cache string) {
	entries, _ := os.ReadDir(cache)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "step-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > staleAge {
			_ = os.RemoveAll(filepath.Join(cache, e.Name()))
		}
	}
}

// result reads the meshes the converter wrote.
func (m manifest) result(dir string) (*Result, error) {
	out := &Result{Tolerance: m.Tolerance}
	seen := map[string]bool{}
	var open, off []string
	for i, s := range m.Solids {
		name := uniqueName(s.Name, i+1, seen)
		msh, err := mesh.ReadSTL(filepath.Join(dir, strconv.Itoa(i)+".stl"))
		if err != nil {
			return nil, &Error{fmt.Sprintf("the solid %q of the STEP file could not be turned into a mesh: %v", name, err), exportHint}
		}
		if msh.SignedVolume() < 0 { // a solid the file describes inside out
			for t := range msh.Triangles {
				msh.Triangles[t][1], msh.Triangles[t][2] = msh.Triangles[t][2], msh.Triangles[t][1]
			}
		}
		if hasGaps(msh) {
			open = append(open, name)
		}
		if v := msh.Volume(); math.Abs(v-s.Volume) > volumeTolerance*s.Volume {
			off = append(off, fmt.Sprintf("%s (%.4g instead of %.4g mm3)", name, v, s.Volume))
		}
		out.Triangles += len(msh.Triangles)
		out.Parts = append(out.Parts, Part{Name: name, Colour: s.Colour, Mesh: msh})
	}
	if len(out.Parts) == 0 {
		return nil, &Error{"the STEP file has no solid bodies", exportHint}
	}
	if len(open) > 0 {
		out.Warnings = append(out.Warnings, "the converted mesh has gaps in "+list(open)+": look at it with get_view, and repair the solid in the CAD program if it looks wrong")
	}
	if len(off) > 0 {
		out.Warnings = append(out.Warnings, "the converted mesh does not have the volume of the solid in "+list(off)+": check it with get_view")
	}
	if m.LooseFaces > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%d surface(s) of the STEP file belong to no solid and were left out", m.LooseFaces))
	}
	if m.UnusedBodies > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%d solid body(s) of the STEP file belong to no part of it and were left out", m.UnusedBodies))
	}
	if m.DeadStyles > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("%d reference(s) in the colours or categories of the STEP file lead to missing data: colours may be missing, compare the parts with the CAD program", m.DeadStyles))
	}
	if m.Unchecked {
		out.Warnings = append(out.Warnings, "this version of Open CASCADE could not check the STEP file for missing data: compare the parts with the CAD program")
	}
	return out, nil
}

// hasGaps reports whether an edge of a triangle has no neighbour that runs it the
// other way. Stats is not used: it leaves out triangles with almost no area,
// which a fine mesh of a curved solid has, and would see gaps in their place.
func hasGaps(m *mesh.Mesh) bool {
	type edge [2]uint32
	sum := make(map[edge]int, len(m.Triangles)*3/2)
	for _, t := range m.Triangles {
		for i := range t {
			switch a, b := t[i], t[(i+1)%3]; {
			case a < b:
				sum[edge{a, b}]++
			case a > b:
				sum[edge{b, a}]--
			}
		}
	}
	for _, n := range sum {
		if n != 0 {
			return true
		}
	}
	return false
}

// list joins names, the first ten only.
func list(names []string) string {
	if n := len(names) - 10; n > 0 {
		return strings.Join(names[:10], ", ") + fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(names, ", ")
}

// uniqueName cleans the name of solid n and numbers a repeated one ("pin",
// "pin 2"), so every part can be addressed by its name. A name that is a number
// gets "solid " in front: a part reference that is a number is a part id.
func uniqueName(name string, n int, seen map[string]bool) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return ' '
		}
		return r
	}, name)), " ")
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		name = "solid " + strconv.Itoa(n)
	} else if strings.Trim(strings.TrimLeft(name, "+-"), "0123456789") == "" {
		name = "solid " + name
	}
	got := name
	for i := 2; seen[strings.ToLower(got)]; i++ {
		got = name + " " + strconv.Itoa(i)
	}
	seen[strings.ToLower(got)] = true
	return got
}

func noPython(what string) *Error {
	return &Error{
		"STEP files need Open CASCADE, which comes with the Python packages cadquery and build123d: " + what,
		"export the model as STL or 3MF and add that file, or, if the user wants STEP files to work, install cadquery in a Python environment and set " + domain.EnvStepPython + " to that python in this server's environment",
	}
}

// copyStep copies a STEP file for the converter and refuses what is clearly none.
func copyStep(path, dst string) error {
	info, err := os.Stat(path)
	if err != nil {
		return &Error{fmt.Sprintf("the STEP file cannot be read: %v", err), "check the path"}
	}
	if !info.Mode().IsRegular() {
		return &Error{fmt.Sprintf("\"%s\" is not a file", path), "pass the path of a .step or .stp file"}
	}
	tooLarge := &Error{fmt.Sprintf("the STEP file is over %d MB", maxBytes>>20), "export the parts you want to print as files of their own, or as STL or 3MF"}
	if info.Size() > maxBytes {
		return tooLarge
	}
	in, err := os.Open(path)
	if err != nil {
		return &Error{fmt.Sprintf("the STEP file cannot be read: %v", err), "check the path and the rights of the file"}
	}
	defer in.Close()
	head := make([]byte, 1024)
	n, err := io.ReadFull(in, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return &Error{fmt.Sprintf("the STEP file cannot be read: %v", err), "check the file"}
	}
	head = head[:n]
	if !bytes.Contains(head, []byte("ISO-10303-21")) {
		return &Error{fmt.Sprintf("\"%s\" is not a STEP file: it does not start with ISO-10303-21", path), exportHint}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("could not copy the STEP file: %w", err)
	}
	size, err := io.Copy(out, io.LimitReader(io.MultiReader(bytes.NewReader(head), in), maxBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("could not copy the STEP file: %w", err)
	}
	if size > maxBytes {
		return tooLarge
	}
	return nil
}

// tail keeps the end of what the converter prints. Exec gives stdout and stderr
// the same writer, so calls do not overlap.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if n := len(t.b) - 4096; n > 0 {
		t.b = append([]byte(nil), t.b[n:]...)
	}
	return len(p), nil
}

func (t *tail) lastLine() string {
	lines := strings.Split(strings.TrimSpace(string(t.b)), "\n")
	last := []rune(strings.TrimSpace(lines[len(lines)-1]))
	if len(last) > 300 {
		last = last[:300]
	}
	return string(last)
}

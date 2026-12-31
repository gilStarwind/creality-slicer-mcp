package projects

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/profiles"
	"github.com/sairaph/creality-slicer-mcp/internal/render"
)

func TestConfigDefaultPrinter(t *testing.T) {
	e := newEnv(t)
	cfg := e.st.cfg
	cfg.DefaultPrinter = testPrinter6
	st, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The bundle's process fits the 0.4 nozzle only, so the refusal shows which
	// printer was taken.
	_, err = st.CreateProject(CreateRequest{Name: "six", Filaments: []FilamentSpec{{Preset: testOther, Colour: "#112233"}}})
	if err == nil || !strings.Contains(err.Error(), testPrinter6) {
		t.Fatalf("the configured printer was not used: %v", err)
	}
	info, err := st.CreateProject(CreateRequest{Name: "four", Printer: testPrinter, Filaments: []FilamentSpec{{Preset: testPLA, Colour: "#112233"}}})
	if err != nil || info.Printer != testPrinter {
		t.Fatalf("a named printer must win: %+v, %v", info, err)
	}
}

func TestMissingDefaultPrinterNamesTheSetting(t *testing.T) {
	e := newEnv(t)
	cfg := e.st.cfg
	cfg.DefaultPrinter = "Creality K9 0.4 nozzle"
	st, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fils := []FilamentSpec{{Preset: testPLA, Colour: "#112233"}}
	_, err = st.CreateProject(CreateRequest{Name: "x", Filaments: fils})
	var pe *Error
	if !errors.As(err, &pe) || !strings.Contains(pe.Message, "K9") || !strings.Contains(pe.Hint, domain.EnvPrinter) || !strings.Contains(pe.Hint, testPrinter) {
		t.Fatalf("error = %+v", err)
	}
	_, err = st.CreateProject(CreateRequest{Name: "x", Printer: "Nope", Filaments: fils})
	if !errors.As(err, &pe) || strings.Contains(pe.Hint, domain.EnvPrinter) {
		t.Fatalf("a wrong name in the request blames the setting: %+v", err)
	}
}

// infoWithPrinter creates a project after replacing old by new in the preset
// file of its printer.
func infoWithPrinter(t *testing.T, old, new string) *Info {
	t.Helper()
	root := writeBundle(t, "")
	file := filepath.Join(root, "Creality", "machine", testPrinter+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("the preset has no %s", old)
	}
	writeFile(t, file, strings.Replace(string(data), old, new, 1))
	ps, err := profiles.Open(profiles.Roots{InstallProfiles: root})
	if err != nil {
		t.Fatal(err)
	}
	cfg := newEnv(t).st.cfg
	cfg.Profiles = ps
	st, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	info, err := st.CreateProject(CreateRequest{Name: "p", Filaments: twoFilaments()})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestOtherPrinterWarning(t *testing.T) {
	for model, warns := range map[string]bool{"Creality K2": false, "Creality K2 Plus": false, "creality k2 plus": false, "Creality K1": true} {
		info := infoWithPrinter(t, `"printer_model":"Creality K2"`, `"printer_model":"`+model+`"`)
		if hasWarning(info, "other_printer") != warns {
			t.Errorf("%s: other_printer warning = %v, want %v", model, !warns, warns)
		}
	}
}

func TestTypedNozzlesWarning(t *testing.T) {
	const at = `"nozzle_volume":"183"`
	for extra, warns := range map[string]bool{
		"":                             false,
		`,"printer_nozzle_types":[]`:   false,
		`,"printer_nozzle_types":[""]`: false,
		`,"printer_nozzle_types":["Direct Drive Standard","Direct Drive TPU High Flow"]`: true,
	} {
		info := infoWithPrinter(t, at, at+extra)
		if hasWarning(info, "typed_nozzles") != warns {
			t.Errorf("%q: typed_nozzles warning = %v, want %v", extra, !warns, warns)
		}
	}
}

func TestSliceRecordsTheBed(t *testing.T) {
	root := writeBundle(t, "")
	file := filepath.Join(root, "Creality", "machine", testPrinter+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, strings.Replace(string(data), "0x0,260x0,260x260,0x260", "0x0,350x0,350x350,0x350", 1))
	ps, err := profiles.Open(profiles.Roots{InstallProfiles: root})
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.st.cfg.Profiles = ps
	info := e.newProject(t, "bed")
	e.addBox(t, info.ID, "cube", 20, 20, 20)
	if _, err := e.st.Slice(info.ID, SliceOptions{}); err != nil {
		t.Fatal(err)
	}
	rep, err := e.st.Report(info.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := (render.Rect{X1: 350, Y1: 350}); rep.Plate.Bed != want {
		t.Errorf("bed = %+v, want %+v", rep.Plate.Bed, want)
	}
}

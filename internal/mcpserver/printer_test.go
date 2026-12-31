package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/projects"
	rend "github.com/sairaph/creality-slicer-mcp/internal/render"
)

const (
	plusPrinter  = "Creality K2 Plus 0.4 nozzle"
	plusProcess  = "0.20mm Standard @Creality K2 Plus 0.4 nozzle"
	plusFilament = "Hyper PLA @Creality K2 Plus 0.4 nozzle"
)

// addPreset adds a preset file to a bundle written by writeBundle.
func addPreset(t *testing.T, root, kind string, p preset) {
	t.Helper()
	name := p["name"].(string)
	writeJSON(t, filepath.Join(root, "Creality", kind, name+".json"), p)
	path := filepath.Join(root, "Creality.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]any
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	list, _ := index[kind+"_list"].([]any)
	index[kind+"_list"] = append(list, map[string]any{"name": name, "sub_path": kind + "/" + name + ".json"})
	writeJSON(t, path, index)
}

// newPrinterFixture is newFixture with K2 Plus presets in the bundle and the
// default printer set to printer (empty: unset).
func newPrinterFixture(t *testing.T, printer string) *fixture {
	t.Helper()
	f := newFixture(t, func(fi *fakeInstall, _ *Deps) {
		root := fi.install.ProfileRoot
		for _, n := range []string{"0.4", "0.6"} {
			addPreset(t, root, "machine", preset{"type": "machine", "name": "Creality K2 Plus " + n + " nozzle", "from": "system", "instantiation": "true",
				"inherits": "fdm_machine_common", "printer_model": "Creality K2 Plus", "printer_variant": n, "nozzle_diameter": []string{n},
				"printable_area": "0x0,350x0,350x350,0x350", "default_print_profile": plusProcess, "default_filament_profile": []string{plusFilament}})
		}
		addPreset(t, root, "process", preset{"type": "process", "name": plusProcess, "from": "system", "instantiation": "true",
			"inherits": "fdm_process_common", "wall_loops": "7", "compatible_printers": []string{plusPrinter}, "zz_plus_only": "1"})
		addPreset(t, root, "filament", preset{"type": "filament", "name": plusFilament, "from": "system", "instantiation": "true",
			"inherits": "fdm_filament_common", "filament_type": []string{"PLA"}, "compatible_printers": []string{plusPrinter}})
	})
	f.cfg.Settings.Printer = printer
	f.cs = sessionConfig(t, f.cfg)
	return f
}

func TestDefaultPrinterSetToTheK2Plus(t *testing.T) {
	f := newPrinterFixture(t, plusPrinter)

	if in := f.cs.InitializeResult().Instructions; !strings.HasPrefix(in, serverInstructions) || !strings.Contains(in, plusPrinter) {
		t.Errorf("instructions do not name the printer: %q", in)
	}

	status := f.ok(t, "get_slicer_status", nil)
	front := frontOf(t, status)
	if front["default_printer"] != plusPrinter || front["catalog_drift"] != 1 {
		t.Errorf("status front = %v", front)
	}
	contains(t, "status", bodyOf(status), "zz_plus_only")
	notContains(t, "status", bodyOf(status), "is not among the installed presets")

	proc := f.ok(t, "list_presets", map[string]any{"type": "process"})
	if frontOf(t, proc)["printer"] != plusPrinter {
		t.Errorf("process list is for %v", frontOf(t, proc)["printer"])
	}
	contains(t, "process", bodyOf(proc), plusProcess)
	notContains(t, "process", bodyOf(proc), k2Process)
	for _, args := range []map[string]any{{"type": "printer"}, {"type": "printer", "printer": "all"}} {
		printers := f.ok(t, "list_presets", args)
		contains(t, "printers", printers, "Creality K2 Plus (every nozzle)", plusPrinter, "Creality K2 Plus 0.6 nozzle", "350x350")
		notContains(t, "printers", bodyOf(printers), k2Printer+" |")
	}

	search := bodyOf(f.ok(t, "search_settings", map[string]any{"query": "wall_loops"}))
	contains(t, "search", search, "| unit | default | level", "`"+plusPrinter+"`, `"+plusProcess+"` and `"+plusFilament+"`", "| 7 |")
	notContains(t, "search", search, "K2 default")
}

func TestDefaultPrinterUnsetStaysOnTheK2(t *testing.T) {
	f := newPrinterFixture(t, "")
	if in := f.cs.InitializeResult().Instructions; in != serverInstructions {
		t.Errorf("instructions changed: %q", in)
	}
	front := frontOf(t, f.ok(t, "get_slicer_status", nil))
	if front["default_printer"] != domain.DefaultPrinter || front["catalog_drift"] != 0 {
		t.Errorf("status front = %v", front)
	}
	printers := f.ok(t, "list_presets", map[string]any{"type": "printer"})
	contains(t, "printers", printers, "Creality K2 (every nozzle)")
	notContains(t, "printers", bodyOf(printers), "K2 Plus")
	search := bodyOf(f.ok(t, "search_settings", map[string]any{"query": "wall_loops"}))
	contains(t, "search", search, "K2 default: the value in the flattened `"+k2Printer+"`, `"+k2Process+"` and `"+k2Filament+"` presets")
}

func TestDefaultPrinterThatIsNotInstalled(t *testing.T) {
	const gone = "Creality K9 0.4 nozzle"
	f := newPrinterFixture(t, gone)
	status := f.ok(t, "get_slicer_status", nil)
	contains(t, "status", bodyOf(status), gone, "is not among the installed presets", domain.EnvPrinter)
	if _, has := frontOf(t, status)["catalog_drift"]; has {
		t.Error("drift is reported for a printer without presets")
	}
	contains(t, "process", f.errText(t, "list_presets", map[string]any{"type": "process"}), "code: not_found", gone, domain.EnvPrinter)
	// The printer list must still lead to a valid name.
	contains(t, "printers", f.ok(t, "list_presets", map[string]any{"type": "printer"}), "any Creality printer", k2Printer, plusPrinter)
	contains(t, "search", bodyOf(f.ok(t, "search_settings", map[string]any{"query": "wall_loops"})), gone, "could not be read", "(catalog)")
}

func TestToolpathPictureUsesThePlatesBed(t *testing.T) {
	bed := rend.Rect{X1: 350, Y1: 350}
	if got := layerOptions(projects.PlateResult{Bed: bed}, "").Bed; got != bed {
		t.Errorf("bed = %+v, want %+v", got, bed)
	}
	// A slice from before the bed was recorded.
	if got := layerOptions(projects.PlateResult{}, "").Bed; got != rend.DefaultBed {
		t.Errorf("bed without a record = %+v", got)
	}
}

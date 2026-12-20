package slicer

import (
	"path/filepath"
	"runtime"
)

// Names are the per-OS file and process names of Creality Print.
type Names struct {
	GUIProcess string // image name of the GUI process
	Exe        string // base name of the executable inside the install
	EngineLib  string // slicer library searched for the build version
}

// WindowsNames are the names on Windows.
var WindowsNames = Names{GUIProcess: "CrealityPrint.exe", Exe: "CrealityPrint.exe", EngineLib: "CrealityPrint_Slicer.dll"}

// DefaultNames returns the names for the running OS.
func DefaultNames() Names { return namesFor(runtime.GOOS) }

func namesFor(goos string) Names {
	if goos == "windows" {
		return WindowsNames
	}
	return Names{GUIProcess: "CrealityPrint", Exe: "CrealityPrint", EngineLib: "libCrealityPrint_Slicer.dylib"}
}

// names returns the platform's Names, the OS defaults for unset fields.
func (p Platform) names() Names {
	n := DefaultNames()
	if p.Names.GUIProcess != "" {
		n.GUIProcess = p.Names.GUIProcess
	}
	if p.Names.Exe != "" {
		n.Exe = p.Names.Exe
	}
	if p.Names.EngineLib != "" {
		n.EngineLib = p.Names.EngineLib
	}
	return n
}

// ResourcesDir is the install's resources directory: <Dir>\resources unless
// the detected layout says otherwise (a macOS .app bundle uses
// Contents/Resources inside Dir).
func (in Install) ResourcesDir() string {
	rel := in.ResourcesRel
	if rel == "" {
		rel = "resources"
	}
	return filepath.Join(in.Dir, rel)
}

// Candidate is an install a Platform found by its own means.
type Candidate struct {
	Dir          string
	Exe          string
	Version      string // optional, wins over file/registry detection
	ResourcesRel string // optional, "" means "resources"
}

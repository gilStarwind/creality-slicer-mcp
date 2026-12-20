//go:build darwin

package slicer

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const bundleExeRel = "Contents/MacOS/CrealityPrint"

func osPlatform() Platform {
	return newDarwinPlatform(osFS{}, os.Getenv, execRunner)
}

// darwinHooks are the parts of the platform tests replace to stay off the
// real disk: how symlinks are resolved and which folders hold the apps.
type darwinHooks struct {
	evalSymlinks func(string) (string, error)
	appRoots     func(home string) []string
}

func defaultDarwinHooks() darwinHooks {
	return darwinHooks{
		evalSymlinks: filepath.EvalSymlinks,
		appRoots: func(home string) []string {
			roots := []string{"/Applications"}
			if home != "" {
				roots = append(roots, filepath.Join(home, "Applications"))
			}
			return roots
		},
	}
}

// cmdRunner runs a read-only helper command and returns its stdout. Tests
// replace it so no real command runs.
type cmdRunner func(name string, args ...string) ([]byte, error)

func execRunner(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

// newDarwinPlatform builds the macOS Platform from injectable parts.
func newDarwinPlatform(fs FileSystem, getenv func(string) string, run cmdRunner) Platform {
	return newDarwinPlatformWith(fs, getenv, run, defaultDarwinHooks())
}

func newDarwinPlatformWith(fs FileSystem, getenv func(string) string, run cmdRunner, hooks darwinHooks) Platform {
	home := func() string {
		if h := getenv("HOME"); h != "" {
			return h
		}
		h, _ := os.UserHomeDir()
		return h
	}
	return Platform{
		Supported:   true,
		FS:          fs,
		Getenv:      getenv,
		Names:       Names{GUIProcess: "CrealityPrint", Exe: "CrealityPrint", EngineLib: "libCrealityPrint_Slicer.dylib"},
		FileVersion: bundleVersionReader{fs: fs, run: run},
		Processes:   psProcesses{run: run},
		Candidates: func() []Candidate {
			roots := hooks.appRoots(home())
			var out []Candidate
			seen := map[string]bool{}
			for _, root := range roots {
				for _, app := range fs.Glob(filepath.Join(root, ProductName+"*.app")) {
					app = filepath.Clean(app)
					exe := filepath.Join(app, bundleExeRel)
					if !validAppName(filepath.Base(app)) || !fs.IsFile(exe) {
						continue
					}
					key := app
					if real, err := hooks.evalSymlinks(app); err == nil {
						key = real
					}
					if seen[key] {
						continue
					}
					seen[key] = true
					out = append(out, Candidate{Dir: app, Exe: exe, ResourcesRel: "Contents/Resources"})
				}
			}
			return out
		},
		DataDirFor: func(major, minor int) string {
			h := home()
			if h == "" {
				return ""
			}
			d := filepath.Join(h, "Library", "Application Support", "Creality", ProductName, appDataVersion(major, minor))
			if fs.IsDir(d) {
				return d
			}
			return ""
		},
	}
}

// validAppName accepts "Creality Print.app" and "Creality Print <version-ish>.app"
// (for example "Creality Print 7.3.app"), and rejects helper bundles.
func validAppName(base string) bool {
	if !strings.HasSuffix(base, ".app") || strings.Contains(base, "Helper") {
		return false
	}
	rest := strings.TrimSuffix(base, ".app")
	if rest == ProductName {
		return true
	}
	suffix, ok := strings.CutPrefix(rest, ProductName+" ")
	if !ok || suffix == "" || !strings.ContainsAny(suffix[:1], "0123456789vV") {
		return false
	}
	for _, r := range suffix {
		if !(r >= '0' && r <= '9') && !strings.ContainsRune("vVbetaBETA.-_ ", r) {
			return false
		}
	}
	return true
}

// bundleVersionReader returns the version of an app bundle from its
// Info.plist ("7.3.3.6461": version plus build) for an executable inside it.
type bundleVersionReader struct {
	fs  FileSystem
	run cmdRunner
}

func (r bundleVersionReader) FileVersion(exe string) (string, error) {
	i := strings.Index(filepath.ToSlash(exe), ".app/Contents/MacOS/")
	if i < 0 {
		return "", fmt.Errorf("%s is not inside an app bundle", exe)
	}
	plist := filepath.FromSlash(filepath.ToSlash(exe)[:i+len(".app")] + "/Contents/Info.plist")
	data, err := r.fs.ReadFile(plist)
	if err != nil {
		return "", err
	}
	m, err := parsePlistStrings(data)
	if err != nil && r.run != nil {
		// Binary plist: let plutil convert it to XML.
		if xmlData, rerr := r.run("/usr/bin/plutil", "-convert", "xml1", "-o", "-", plist); rerr == nil {
			m, err = parsePlistStrings(xmlData)
		}
	}
	if err != nil {
		return "", err
	}
	for _, k := range []string{"CFBundleShortVersionString", "CFBundleVersion"} {
		if v := strings.TrimSpace(m[k]); v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("%s has no version", plist)
}

// parsePlistStrings reads the top-level string values of an XML property list.
func parsePlistStrings(data []byte) (map[string]string, error) {
	if !bytes.Contains(data, []byte("<plist")) {
		return nil, fmt.Errorf("not an XML property list")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	out := map[string]string{}
	depth := 0 // dict/array nesting; top-level keys live at depth 1
	key := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "dict", "array":
				depth++
				if depth > 1 {
					key = ""
				}
			case "key", "string":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return nil, err
				}
				if depth != 1 {
					continue
				}
				if t.Name.Local == "key" {
					key = s
				} else if key != "" {
					out[key] = s
					key = ""
				}
			default:
				if depth == 1 {
					key = ""
				}
			}
		case xml.EndElement:
			if t.Name.Local == "dict" || t.Name.Local == "array" {
				depth--
				if depth == 1 {
					key = ""
				}
			}
		}
	}
	return out, nil
}

// psProcesses lists processes with `ps` (read-only).
type psProcesses struct{ run cmdRunner }

// PIDsByName returns the pids whose executable has the exact base name. The
// executable comes from the comm column (the full executable path on macOS,
// spaces included), so an editor that merely has the path as an argument does
// not count. A second call over the full argument lists only excludes --cli
// runs of the same binary; when it fails nothing is excluded.
func (p psProcesses) PIDsByName(name string) ([]int, error) {
	out, err := p.run("/bin/ps", "-axo", "pid=,comm=")
	if err != nil {
		return nil, err
	}
	pids := parsePSComm(out, name)
	if len(pids) == 0 {
		return pids, nil
	}
	argsOut, err := p.run("/bin/ps", "-axo", "pid=,args=")
	if err != nil {
		return pids, nil
	}
	cli := parsePSCLI(argsOut)
	kept := pids[:0]
	for _, pid := range pids {
		if !cli[pid] {
			kept = append(kept, pid)
		}
	}
	return kept, nil
}

// splitPSLine splits a "pid text" line.
func splitPSLine(line string) (int, string, bool) {
	line = strings.TrimSpace(line)
	sp := strings.IndexAny(line, " \t")
	if sp < 0 {
		return 0, "", false
	}
	pid, err := strconv.Atoi(line[:sp])
	if err != nil {
		return 0, "", false
	}
	return pid, strings.TrimSpace(line[sp:]), true
}

// parsePSComm returns the pids whose comm (executable path) has the exact
// base name after the last "/".
func parsePSComm(out []byte, name string) []int {
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		pid, comm, ok := splitPSLine(line)
		if !ok {
			continue
		}
		if comm[strings.LastIndex(comm, "/")+1:] == name {
			pids = append(pids, pid)
		}
	}
	return pids
}

// parsePSCLI returns the pids whose arguments hold a standalone --cli or
// --cli= token.
func parsePSCLI(out []byte) map[int]bool {
	cli := map[int]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		pid, args, ok := splitPSLine(line)
		if !ok {
			continue
		}
		for _, tok := range strings.Fields(args) {
			if tok == "--cli" || strings.HasPrefix(tok, "--cli=") {
				cli[pid] = true
				break
			}
		}
	}
	return cli
}

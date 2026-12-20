//go:build darwin

package slicer

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"testing"
)

// memFS is an in-memory, case-preserving file system for macOS paths.
type memFS struct {
	files map[string]string
	dirs  map[string]bool
}

func newMemFS() *memFS { return &memFS{files: map[string]string{}, dirs: map[string]bool{}} }

func (m *memFS) add(p, content string) {
	m.files[p] = content
	for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
		m.dirs[d] = true
	}
}
func (m *memFS) IsFile(p string) bool { _, ok := m.files[p]; return ok }
func (m *memFS) IsDir(p string) bool  { return m.dirs[p] }
func (m *memFS) ReadFile(p string) ([]byte, error) {
	if s, ok := m.files[p]; ok {
		return []byte(s), nil
	}
	return nil, os.ErrNotExist
}
func (m *memFS) Glob(pattern string) []string {
	var out []string
	for d := range m.dirs {
		if ok, _ := path.Match(pattern, d); ok {
			out = append(out, d)
		}
	}
	return out
}

const testHome = "/Users/tester"

func plistXML(ver string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.creality.crealityprint</string>
<key>CFBundleShortVersionString</key><string>` + ver + `</string>
<key>LSEnvironment</key><dict><key>CFBundleShortVersionString</key><string>nested</string></dict>
</dict></plist>`
}

// addApp adds a bundle at root/name.app and returns its path.
func addApp(fs *memFS, root, name, ver string) string {
	app := root + "/" + name + ".app"
	fs.add(app+"/Contents/MacOS/CrealityPrint", "exe")
	fs.add(app+"/Contents/Info.plist", plistXML(ver))
	fs.add(app+"/Contents/Resources/profiles/Creality.json", `{"version":"26.08.29.19"}`)
	return app
}

func noRun(string, ...string) ([]byte, error) { return nil, errors.New("no commands in tests") }

// memHooks keeps memFS tests off the real disk.
func memHooks() darwinHooks {
	h := defaultDarwinHooks()
	h.evalSymlinks = func(p string) (string, error) { return p, nil }
	return h
}

func darwinPlatform(fs *memFS, run cmdRunner) *Platform {
	p := newDarwinPlatformWith(fs, func(k string) string {
		if k == "HOME" {
			return testHome
		}
		return ""
	}, run, memHooks())
	return &p
}

func TestDarwinFound73(t *testing.T) {
	fs := newMemFS()
	app := addApp(fs, "/Applications", "Creality Print", "7.3.3.6461")
	data := testHome + "/Library/Application Support/Creality/Creality Print/7.3"
	fs.add(data+"/Creality.conf", "{}")
	in, err := Detect(context.Background(), Options{Platform: darwinPlatform(fs, noRun)})
	if err != nil {
		t.Fatal(err)
	}
	if !in.Found || !in.Supported || in.Dialect != "v73" || in.Version != "7.3.3" || in.Build != "6461" {
		t.Fatalf("%+v", in)
	}
	if in.Dir != app || in.Exe != app+"/Contents/MacOS/CrealityPrint" || in.DataDir != data {
		t.Errorf("dir %q exe %q data %q", in.Dir, in.Exe, in.DataDir)
	}
	if in.ResourcesDir() != app+"/Contents/Resources" || in.ProfileVersion != "26.08.29.19" {
		t.Errorf("resources %q profile %q", in.ResourcesDir(), in.ProfileVersion)
	}
}

func TestDarwinNotFound(t *testing.T) {
	in, err := Detect(context.Background(), Options{Platform: darwinPlatform(newMemFS(), noRun)})
	if err != nil || in.Found || in.ReasonCode != ReasonNotInstalled {
		t.Errorf("%+v %v", in, err)
	}
}

func TestDarwin72UsesData70(t *testing.T) {
	fs := newMemFS()
	addApp(fs, "/Applications", "Creality Print", "7.2.2.5483")
	data := testHome + "/Library/Application Support/Creality/Creality Print/7.0"
	fs.add(data+"/Creality.conf", "{}")
	fs.add(testHome+"/Library/Application Support/Creality/Creality Print/7.3/x", "")
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, noRun)})
	if in.Dialect != "v72" || in.Version != "7.2.2" || in.Build != "5483" || in.DataDir != data {
		t.Errorf("%+v", in)
	}
}

func TestDarwinMissingDataDir(t *testing.T) {
	fs := newMemFS()
	addApp(fs, "/Applications", "Creality Print", "7.3.3.6461")
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, noRun)})
	if !in.Found || in.DataDir != "" {
		t.Errorf("%+v", in)
	}
}

func TestDarwinTwoInstallsPicksHighestSupported(t *testing.T) {
	fs := newMemFS()
	old := addApp(fs, "/Applications", "Creality Print 7.2", "7.2.2.5483")
	addApp(fs, testHome+"/Applications", "Creality Print", "7.3.3.6461")
	addApp(fs, "/Applications", "Creality Print 8", "8.0.0.1")
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, noRun)})
	if in.Version != "7.3.3" || in.Dir != testHome+"/Applications/Creality Print.app" {
		t.Errorf("%+v", in)
	}
	if len(in.Others) != 2 || (in.Others[0] != old && in.Others[1] != old) {
		t.Errorf("others %v", in.Others)
	}
}

func TestDarwinUnsupportedVersion(t *testing.T) {
	fs := newMemFS()
	addApp(fs, "/Applications", "Creality Print", "8.0.0.1")
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, noRun)})
	if !in.Found || in.Supported || in.ReasonCode != ReasonUnsupportedVersion {
		t.Errorf("%+v", in)
	}
}

func TestDarwinGUIRunning(t *testing.T) {
	fs := newMemFS()
	addApp(fs, "/Applications", "Creality Print", "7.3.3.6461")
	ps := "    1 /sbin/launchd\n  812 /Applications/Creality Print.app/Contents/MacOS/CrealityPrint\n" +
		"  77 /usr/bin/CrealityPrintHelper\n  500 /Applications/Creality Print.app/Contents/MacOS/CrealityPrint\n"
	run := func(name string, args ...string) ([]byte, error) {
		if name != "/bin/ps" {
			t.Errorf("unexpected command %s", name)
		}
		return []byte(ps), nil
	}
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, run)})
	if !in.GUIRunning || len(in.GUIPIDs) != 2 || in.GUIPIDs[0] != 500 || in.GUIPIDs[1] != 812 {
		t.Errorf("%v %v", in.GUIRunning, in.GUIPIDs)
	}
	in, _ = Detect(context.Background(), Options{Platform: darwinPlatform(fs, func(string, ...string) ([]byte, error) { return []byte("1 /sbin/launchd\n"), nil })})
	if in.GUIRunning {
		t.Errorf("%+v", in)
	}
}

func TestDarwinCmdInsideBundle(t *testing.T) {
	fs := newMemFS()
	app := addApp(fs, "/Volumes/Tools", "Creality Print", "7.3.3.6461")
	exe := app + "/Contents/MacOS/CrealityPrint"
	in, _ := Detect(context.Background(), Options{Cmd: exe, Platform: darwinPlatform(fs, noRun)})
	if !in.Found || in.Dir != app || in.Exe != exe || in.ResourcesDir() != app+"/Contents/Resources" || in.Version != "7.3.3" || in.Build != "6461" {
		t.Errorf("%+v", in)
	}
	if in.ProfileVersion != "26.08.29.19" {
		t.Errorf("profile %q", in.ProfileVersion)
	}
}

func TestDarwinBinaryPlistFallsBackToPlutil(t *testing.T) {
	fs := newMemFS()
	app := "/Applications/Creality Print.app"
	fs.add(app+"/Contents/MacOS/CrealityPrint", "exe")
	fs.add(app+"/Contents/Info.plist", "bplist00\x00\x01binary")
	var called []string
	run := func(name string, args ...string) ([]byte, error) {
		called = append(called, name+" "+strings.Join(args, " "))
		return []byte(plistXML("7.3.3.6461")), nil
	}
	in, _ := Detect(context.Background(), Options{Platform: darwinPlatform(fs, run)})
	if in.Version != "7.3.3" || in.Build != "6461" {
		t.Errorf("%+v", in)
	}
	if len(called) == 0 || !strings.HasPrefix(called[0], "/usr/bin/plutil -convert xml1") {
		t.Errorf("calls %v", called)
	}
}

func TestParsePlistIgnoresNested(t *testing.T) {
	m, err := parsePlistStrings([]byte(plistXML("7.3.3.6461")))
	if err != nil || m["CFBundleShortVersionString"] != "7.3.3.6461" || m["CFBundleIdentifier"] != "com.creality.crealityprint" {
		t.Errorf("%v %v", m, err)
	}
}

func TestParsePSCommExactBasename(t *testing.T) {
	got := parsePSComm([]byte("  10 /a/CrealityPrint\n 11 /a/CrealityPrint2\n bad\n 12 CrealityPrint\n 13 /usr/bin/vim\n"), "CrealityPrint")
	if len(got) != 2 || got[0] != 10 || got[1] != 12 {
		t.Errorf("%v", got)
	}
}

func psRunner(comm, args string, argsErr error) cmdRunner {
	return func(name string, a ...string) ([]byte, error) {
		if len(a) == 2 && a[1] == "pid=,args=" {
			if argsErr != nil {
				return nil, argsErr
			}
			return []byte(args), nil
		}
		return []byte(comm), nil
	}
}

func TestPSProcessesSpacesCLIAndFalsePositives(t *testing.T) {
	exe := "/Applications/Creality Print.app/Contents/MacOS/CrealityPrint"
	odd := "/Volumes/My -Apps/Creality Print.app/Contents/MacOS/CrealityPrint"
	comm := "  1 /sbin/launchd\n" +
		"  20 " + exe + "\n" +
		"  21 " + exe + "\n" +
		"  22 " + exe + "\n" +
		"  23 /bin/sh\n" +
		"  24 /Applications/Creality Print.app/Contents/MacOS/CrealityPrintHelper\n" +
		"  25 " + exe + "\n" +
		"  26 /usr/bin/vim\n" +
		"  27 " + odd + "\n"
	args := "  1 /sbin/launchd\n" +
		"  20 " + exe + "\n" +
		"  21 " + exe + " /tmp/a.3mf\n" +
		"  22 " + exe + " --cli --slice 1 /tmp/a.3mf\n" +
		"  23 /bin/sh -c /x/CrealityPrint\n" +
		"  25 " + exe + " --cli=1\n" +
		"  26 vim " + exe + "\n" +
		"  27 " + odd + " /tmp/a.3mf\n"
	got, err := psProcesses{run: psRunner(comm, args, nil)}.PIDsByName("CrealityPrint")
	if err != nil || len(got) != 3 || got[0] != 20 || got[1] != 21 || got[2] != 27 {
		t.Errorf("%v %v", got, err)
	}
	// When the args call fails nothing is excluded: all 5 exact CrealityPrint
	// basenames (20, 21, 22, 25, 27) are returned; 23, 24 and 26 never match.
	got, err = psProcesses{run: psRunner(comm, "", errors.New("boom"))}.PIDsByName("CrealityPrint")
	if err != nil || len(got) != 5 {
		t.Errorf("%v %v", got, err)
	}
	// A failing comm call is an error.
	if _, err := (psProcesses{run: func(string, ...string) ([]byte, error) { return nil, errors.New("x") }}).PIDsByName("CrealityPrint"); err == nil {
		t.Error("want error")
	}
}

func TestValidAppName(t *testing.T) {
	for n, want := range map[string]bool{
		"Creality Print.app":             true,
		"Creality Print 7.3.app":         true,
		"Creality Print 7.2.2.app":       true,
		"Creality Print Helper.app":      false,
		"Creality Print 7 Helper.app":    false,
		"Creality Printer.app":           false,
		"Creality Print Uninstaller.app": false,
		"Creality Print.apps":            false,
	} {
		if validAppName(n) != want {
			t.Errorf("%q: want %v", n, want)
		}
	}
}

func TestDarwinCandidatesRejectHelperAndDedupeSymlink(t *testing.T) {
	fs := newMemFS()
	addApp(fs, "/Applications", "Creality Print Helper", "7.3.3.6461")
	app := addApp(fs, "/Applications", "Creality Print", "7.3.3.6461")
	// HOME unset falls back to os.UserHomeDir, which tests do not rely on.
	p := newDarwinPlatformWith(fs, func(string) string { return "" }, noRun, memHooks())
	cs := p.Candidates()
	if len(cs) != 1 || cs[0].Dir != app {
		t.Errorf("%+v", cs)
	}
}

func TestDarwinCandidatesDedupeSymlinks(t *testing.T) {
	tmp := t.TempDir()
	real := tmp + "/real/Creality Print.app"
	if err := os.MkdirAll(real+"/Contents/MacOS", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real+"/Contents/MacOS/CrealityPrint", []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	apps := tmp + "/Applications"
	if err := os.MkdirAll(apps, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"Creality Print.app", "Creality Print 7.3.app"} {
		if err := os.Symlink(real, apps+"/"+n); err != nil {
			t.Fatal(err)
		}
	}
	hooks := defaultDarwinHooks()
	hooks.appRoots = func(string) []string { return []string{apps} }
	p := newDarwinPlatformWith(osFS{}, func(string) string { return tmp }, noRun, hooks)
	if cs := p.Candidates(); len(cs) != 1 {
		t.Errorf("want 1 candidate for one bundle, got %+v", cs)
	}
}

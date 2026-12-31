package domain

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sairaph/creality-slicer-mcp/internal/userhome"
)

func TestAssetName(t *testing.T) {
	cases := []struct{ goos, arch, want string }{
		{"windows", "amd64", "creality-slicer-mcp-windows-amd64.exe"},
		{"linux", "arm64", "creality-slicer-mcp-linux-arm64"},
		{"darwin", "amd64", "creality-slicer-mcp-darwin-amd64"},
	}
	for _, c := range cases {
		if got := AssetName(c.goos, c.arch); got != c.want {
			t.Errorf("AssetName(%s, %s) = %q, want %q", c.goos, c.arch, got, c.want)
		}
	}
}

func TestDefaultEnvHoldsOnlyTheTransport(t *testing.T) {
	env := DefaultEnv()
	if len(env) != 1 || env["TRANSPORT"] != "stdio" {
		t.Fatalf("DefaultEnv() = %v", env)
	}
}

func TestFoldersLiveUnderTheUserHome(t *testing.T) {
	home, err := userhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	data, err := DataDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".creality-slicer-mcp"); data != want {
		t.Errorf("DataDir() = %q, want %q", data, want)
	}
	cache, _ := CacheDir()
	if want := filepath.Join(data, "cache"); cache != want {
		t.Errorf("CacheDir() = %q, want %q", cache, want)
	}
	projects, _ := ProjectsDir()
	if want := filepath.Join(data, "projects"); projects != want {
		t.Errorf("ProjectsDir() = %q, want %q", projects, want)
	}
	if _, err := os.Stat(data); err == nil {
		t.Errorf("DataDir() created %s: resolving a path must not touch the disk", data)
	}
}

func TestInstallDir(t *testing.T) {
	dir, err := InstallDir()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(dir, filepath.Join("creality-slicer-mcp", "bin")) {
			t.Errorf("InstallDir() = %q", dir)
		}
		return
	}
	data, _ := DataDir()
	if want := filepath.Join(data, "bin"); dir != want {
		t.Errorf("InstallDir() = %q, want %q", dir, want)
	}
}

func TestSettingsFromEnv(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "CrealityPrint.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()

	t.Run("unset means detect", func(t *testing.T) {
		t.Setenv(EnvCmd, "")
		s, err := SettingsFromEnv()
		if err != nil || s.Cmd != "" {
			t.Fatalf("SettingsFromEnv() = %+v, %v", s, err)
		}
	})
	t.Run("a good path", func(t *testing.T) {
		t.Setenv(EnvCmd, "  "+exe+"  ")
		s, err := SettingsFromEnv()
		if err != nil || s.Cmd != exe {
			t.Fatalf("SettingsFromEnv() = %+v, %v", s, err)
		}
	})
	bad := []struct{ name, value, want string }{
		{"relative", filepath.Join("bin", "CrealityPrint.exe"), "not an absolute path"},
		{"missing", filepath.Join(t.TempDir(), "gone.exe"), "does not exist"},
		{"folder", folder, "is a folder"},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvCmd, c.value)
			_, err := SettingsFromEnv()
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), EnvCmd) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %q, want it to name %s and say %q", err, EnvCmd, c.want)
			}
		})
	}
}

func TestWriteFileAtomicCreatesAndReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "file.txt")
	if err := WriteFileAtomic(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "two" {
		t.Fatalf("read = %q, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestSettingsOnlyTextFeedback(t *testing.T) {
	for value, want := range map[string]bool{"": false, "1": true, "TRUE": true, " yes ": true, "on": true, "0": false, "false": false, "no": false, "off": false} {
		t.Setenv(EnvCmd, "")
		t.Setenv(EnvOnlyTextFeedback, value)
		s, err := SettingsFromEnv()
		if err != nil || s.OnlyTextFeedback != want {
			t.Errorf("%q: %+v, %v (want %v)", value, s, err, want)
		}
	}
	t.Setenv(EnvOnlyTextFeedback, "maybe")
	if _, err := SettingsFromEnv(); err == nil || !strings.Contains(err.Error(), EnvOnlyTextFeedback) {
		t.Errorf("a bad value: %v", err)
	}
}

// A wrong Python for STEP files must not stop the server.
func TestSettingsStepPythonIsNotChecked(t *testing.T) {
	t.Setenv(EnvStepPython, " no/such python ")
	if s, err := SettingsFromEnv(); err != nil || s.StepPython != "no/such python" {
		t.Errorf("SettingsFromEnv() = %+v, %v", s, err)
	}
}

func TestSettingsPrinter(t *testing.T) {
	t.Setenv(EnvCmd, "")
	for value, want := range map[string]string{"": DefaultPrinter, "  ": DefaultPrinter, " Creality K2 Plus 0.4 nozzle ": "Creality K2 Plus 0.4 nozzle"} {
		t.Setenv(EnvPrinter, value)
		s, err := SettingsFromEnv()
		if err != nil || s.DefaultPrinter() != want {
			t.Errorf("%q: %q, %v (want %q)", value, s.DefaultPrinter(), err, want)
		}
		if set := strings.TrimSpace(value) != ""; (s.Printer != "") != set {
			t.Errorf("%q: Printer = %q", value, s.Printer)
		}
	}
}

func TestResolveCmd(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "Creality Print.app", macAppExe)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "Creality Print.app")
	emptyApp := filepath.Join(root, "Empty.app")
	if err := os.MkdirAll(emptyApp, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("app bundle resolves to the inner binary", func(t *testing.T) {
		got, err := resolveCmd(app, "darwin")
		if err != nil || got != bin {
			t.Fatalf("resolveCmd(app) = %q, %v; want %q", got, err, bin)
		}
	})
	t.Run("app bundle with a trailing slash", func(t *testing.T) {
		got, err := resolveCmd(app+string(filepath.Separator), "darwin")
		if err != nil || got != bin {
			t.Fatalf("resolveCmd(app/) = %q, %v; want %q", got, err, bin)
		}
	})
	t.Run("app bundle is a folder off macOS", func(t *testing.T) {
		for _, goos := range []string{"windows", "linux"} {
			if _, err := resolveCmd(app, goos); err == nil || !strings.Contains(err.Error(), "is a folder") {
				t.Fatalf("%s: err = %v", goos, err)
			}
		}
	})
	t.Run("app bundle without the binary", func(t *testing.T) {
		if _, err := resolveCmd(emptyApp, "darwin"); err == nil || !strings.Contains(err.Error(), "without") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("plain folder", func(t *testing.T) {
		if _, err := resolveCmd(root, "darwin"); err == nil || !strings.Contains(err.Error(), "is a folder") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("any existing file is accepted", func(t *testing.T) {
		for _, name := range []string{"CrealityPrint", "shim.cmd", "shim.bat"} {
			f := filepath.Join(root, name)
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, goos := range []string{"windows", "darwin", "linux"} {
				if got, err := resolveCmd(f, goos); err != nil || got != f {
					t.Fatalf("%s %s: %q, %v", goos, name, got, err)
				}
			}
		}
	})
	t.Run("symlinks resolve", func(t *testing.T) {
		linkApp := filepath.Join(root, "Link.app")
		if err := os.Symlink(app, linkApp); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		want := filepath.Join(linkApp, macAppExe)
		if got, err := resolveCmd(linkApp, "darwin"); err != nil || got != want {
			t.Fatalf("symlinked app: %q, %v; want %q", got, err, want)
		}
		target := filepath.Join(root, "CrealityPrint")
		linkFile := filepath.Join(root, "cp-link")
		if err := os.Symlink(target, linkFile); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if got, err := resolveCmd(linkFile, runtime.GOOS); err != nil || got != linkFile {
			t.Fatalf("symlinked file: %q, %v", got, err)
		}
	})
	t.Run("settings carry the resolved path", func(t *testing.T) {
		if runtime.GOOS != "darwin" {
			t.Skip("app bundles resolve on macOS only")
		}
		t.Setenv(EnvCmd, app)
		s, err := SettingsFromEnv()
		if err != nil || s.Cmd != bin {
			t.Fatalf("SettingsFromEnv() = %+v, %v; want Cmd %q", s, err, bin)
		}
	})
}

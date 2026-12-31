package stepconv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/userhome"
)

// CheckPython checks the Python the user configured: an absolute path of a file.
func CheckPython(path string) error {
	bad := func(why string) error { return fmt.Errorf("%s is \"%s\", which %s", domain.EnvStepPython, path, why) }
	if !filepath.IsAbs(path) {
		return bad("is not an absolute path")
	}
	switch info, err := os.Stat(path); {
	case os.IsNotExist(err):
		return bad("does not exist")
	case err != nil:
		return bad(fmt.Sprintf("cannot be read: %v", err))
	case info.IsDir():
		return bad("is a folder, not a file")
	}
	return nil
}

// FindPythons returns the Pythons that seem to have Open CASCADE, the best guess
// first. It looks at the active environment, the usual folders for environments
// in the home folder and the Python on PATH, and only at the files: nothing is
// started.
func FindPythons() []string {
	var out []string
	seen := map[string]bool{}
	for _, prefix := range prefixes(runtime.GOOS) {
		// The prefix, not the interpreter: that one is often a link to a Python
		// that several environments share.
		if real, err := filepath.EvalSymlinks(prefix); err != nil || seen[real] {
			continue
		} else {
			seen[real] = true
		}
		out = append(out, pythonsIn(prefix, runtime.GOOS)...)
	}
	return out
}

// prefixes lists the folders a Python environment may be in.
func prefixes(goos string) []string {
	var out []string
	for _, env := range []string{"VIRTUAL_ENV", "CONDA_PREFIX"} {
		if v := os.Getenv(env); filepath.IsAbs(v) {
			out = append(out, v)
		}
	}
	if home, err := userhome.Dir(); err == nil {
		for _, pattern := range []string{
			".venv", "venv", ".venvs/*", "venvs/*", ".virtualenvs/*", ".pyenv/versions/*",
			"miniforge3", "miniforge3/envs/*", "mambaforge", "mambaforge/envs/*",
			"miniconda3", "miniconda3/envs/*", "anaconda3", "anaconda3/envs/*", ".conda/envs/*",
		} {
			found, _ := filepath.Glob(filepath.Join(home, filepath.FromSlash(pattern)))
			out = append(out, found...)
		}
	}
	for _, name := range []string{"python3", "python"} {
		if exe, err := exec.LookPath(name); err == nil && filepath.IsAbs(exe) {
			dir := filepath.Dir(exe)
			if goos != "windows" || filepath.Base(dir) == "Scripts" {
				dir = filepath.Dir(dir)
			}
			out = append(out, dir)
		}
	}
	return out
}

// pythonsIn returns the interpreters of an environment that have the OCP package:
// one for each lib/python3.X that holds it, python3.X where there is one.
func pythonsIn(prefix, goos string) []string {
	site := "lib/python3*/site-packages"
	if goos == "windows" {
		site = "Lib/site-packages"
	}
	var out []string
	// OCP is a folder in new versions and one library file (OCP.*.so) in old ones.
	for _, name := range []string{"OCP", "OCP.*"} {
		found, _ := filepath.Glob(filepath.Join(prefix, filepath.FromSlash(site), name))
		for _, pkg := range found {
			exes := []string{"Scripts/python.exe", "python.exe"}
			if goos != "windows" {
				version := filepath.Base(filepath.Dir(filepath.Dir(pkg)))
				exes = []string{"bin/" + version, "bin/python3", "bin/python"}
			}
			for _, exe := range exes {
				p := filepath.Join(prefix, filepath.FromSlash(exe))
				if info, err := os.Stat(p); err == nil && !info.IsDir() {
					if !slices.Contains(out, p) {
						out = append(out, p)
					}
					break
				}
			}
		}
	}
	return out
}

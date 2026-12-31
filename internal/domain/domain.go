// Package domain holds the identity, per-user folders and runtime settings of
// creality-slicer-mcp. It does not talk to Creality Print; that is
// internal/slicer.
package domain

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/sairaph/creality-slicer-mcp/internal/userhome"
)

// Identity used by install, doctor and update. Owner and Repo point at the
// GitHub repository that publishes releases. ServerName is the key the AI
// clients' configs use for this server.
const (
	ServerName = "creality-slicer-mcp"
	BinaryName = "creality-slicer-mcp"
	Owner      = "sairaph"
	Repo       = "creality-slicer-mcp"
)

// Environment variables read by the MCP server at startup. TRANSPORT and ADDR
// (see DefaultEnv) belong to the framework and are read in main.go.
const (
	// EnvCmd is the optional absolute path of the Creality Print executable
	// (on macOS also the Creality Print.app bundle). Unset means
	// the installed Creality Print is detected.
	EnvCmd = "CREALITY_SLICER_MCP_CMD"
	// EnvTransport selects how MCP is served: stdio (default) or http.
	EnvTransport = "TRANSPORT"
	// EnvAddr is the listen address when the transport is http.
	EnvAddr = "ADDR"
	// EnvOnlyTextFeedback, when true (1, true, yes or on), leaves the automatic
	// screenshots out of the replies of the tools that change a project;
	// get_view still draws.
	EnvOnlyTextFeedback = "CREALITY_SLICER_MCP_ONLY_TEXT_FEEDBACK"
	// EnvPrinter names the printer preset used where none is given, such as
	// "Creality K2 Plus 0.4 nozzle". Unset means DefaultPrinter.
	EnvPrinter = "CREALITY_SLICER_MCP_PRINTER"
	// EnvStepPython names the Python that reads STEP files: one that has Open
	// CASCADE (the cadquery or build123d package). Unset means it is looked for.
	EnvStepPython = "CREALITY_SLICER_MCP_STEP_PYTHON"
)

// DefaultPrinter is the printer preset used when EnvPrinter is unset, and
// DefaultPrinterModel its printer_model.
const (
	DefaultPrinter      = "Creality K2 0.4 nozzle"
	DefaultPrinterModel = "Creality K2"
)

// DefaultHTTPAddr is the listen address of the http transport when ADDR is unset.
const DefaultHTTPAddr = "127.0.0.1:8080"

// AssetName maps a GOOS/GOARCH pair to the release asset published by
// .goreleaser.yml, which names binaries <project>-<os>-<arch>[.exe].
func AssetName(goos, goarch string) string {
	name := fmt.Sprintf("%s-%s-%s", BinaryName, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// DefaultEnv returns the environment variables written into AI client
// configs when the server is registered. The server reads TRANSPORT (stdio
// or http) and ADDR (listen address for http) at startup. Users add the
// settings of docs/configuration.md to the entry's env block themselves;
// install keeps such an edited entry.
func DefaultEnv() map[string]string {
	return map[string]string{
		"TRANSPORT": "stdio",
	}
}

// dataDirName is the per-user directory under the home directory.
const dataDirName = "." + BinaryName

// DataDir is creality-slicer-mcp's per-user directory, ~/.creality-slicer-mcp.
// It resolves the path only: a caller that merely reads must not bring the
// directory into existence.
func DataDir() (string, error) {
	home, err := userhome.Dir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, dataDirName), nil
}

// CacheDir is where per-run scratch files go, DataDir()/cache. Runs remove
// what they put there when they end.
func CacheDir() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cache"), nil
}

// ProjectsDir is the store of projects, DataDir()/projects, one folder per
// project.
func ProjectsDir() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "projects"), nil
}

// InstallDir is where install.ps1 and install.sh put the binary:
// %LOCALAPPDATA%\creality-slicer-mcp\bin on Windows, ~/.creality-slicer-mcp/bin
// elsewhere. LOCALAPPDATA is read directly, outside the userhome guard, as the
// install script does; testhome points it into the temporary home, so tests
// never reach the real one.
func InstallDir() (string, error) {
	home, err := userhome.Dir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if runtime.GOOS == "windows" {
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(local, Repo, "bin"), nil
	}
	return filepath.Join(home, dataDirName, "bin"), nil
}

// Settings is the MCP server's runtime configuration.
type Settings struct {
	// Cmd is the Creality Print executable named by CREALITY_SLICER_MCP_CMD; empty
	// means detect the installed Creality Print.
	Cmd string
	// Transport is "stdio" or "http" (TRANSPORT; default stdio).
	Transport string
	// Addr is the listen address of the http transport (ADDR; default
	// DefaultHTTPAddr). It is only read, and validated, for http.
	Addr string
	// OnlyTextFeedback is CREALITY_SLICER_MCP_ONLY_TEXT_FEEDBACK: no automatic
	// screenshots in the replies of the changing tools (default false).
	OnlyTextFeedback bool
	// Printer is the printer preset of CREALITY_SLICER_MCP_PRINTER, empty when
	// it is unset. Whether the preset exists is only known once Creality Print
	// is read: the doctor, the status and the tools that need it report a name
	// that is not installed.
	Printer string
	// StepPython is CREALITY_SLICER_MCP_STEP_PYTHON, or empty. It is not checked
	// here: only STEP files need it, so a wrong path must not stop the server.
	StepPython string
}

// DefaultPrinter is the printer preset used where none is named: Printer, or
// the constant DefaultPrinter when it is unset.
func (s Settings) DefaultPrinter() string {
	if s.Printer != "" {
		return s.Printer
	}
	return DefaultPrinter
}

// SettingsFromEnv reads Settings from the environment. A bad value returns an
// error naming the variable, and the server then exits with status 2.
func SettingsFromEnv() (Settings, error) {
	s := Settings{Transport: "stdio", Addr: DefaultHTTPAddr}
	if v := strings.TrimSpace(os.Getenv(EnvTransport)); v != "" {
		switch t := strings.ToLower(v); t {
		case "stdio", "http":
			s.Transport = t
		default:
			return s, fmt.Errorf("%s: %q is not stdio or http", EnvTransport, v)
		}
	}
	if s.Transport == "http" {
		if v := strings.TrimSpace(os.Getenv(EnvAddr)); v != "" {
			if err := validateListenAddr(v); err != nil {
				return s, fmt.Errorf("%s: %w", EnvAddr, err)
			}
			s.Addr = v
		}
	}
	if v := strings.TrimSpace(os.Getenv(EnvOnlyTextFeedback)); v != "" {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			s.OnlyTextFeedback = true
		case "0", "false", "no", "off":
		default:
			return s, fmt.Errorf("%s: %q is not 1 or 0 (true, false, yes, no, on, off also work)", EnvOnlyTextFeedback, v)
		}
	}
	s.Printer = strings.TrimSpace(os.Getenv(EnvPrinter))
	s.StepPython = strings.TrimSpace(os.Getenv(EnvStepPython))
	if v := strings.TrimSpace(os.Getenv(EnvCmd)); v != "" {
		resolved, err := ResolveCmd(v)
		if err != nil {
			return s, fmt.Errorf("%s: %w", EnvCmd, err)
		}
		s.Cmd = resolved
	}
	return s, nil
}

// validateListenAddr checks a host:port listen address; the host may be empty
// (every interface).
func validateListenAddr(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not host:port (%v)", addr, err)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%q has no valid port (want 0 to 65535)", addr)
	}
	return nil
}

// macAppExe is where the executable sits inside a Creality Print.app bundle.
var macAppExe = filepath.Join("Contents", "MacOS", "CrealityPrint")

// ResolveCmd checks a Creality Print executable override and returns the file
// to run. The path must be absolute and exist; any existing file is accepted
// (a .cmd or .bat shim and a symlink work too). On macOS it may also be the
// .app bundle, which resolves to Contents/MacOS/CrealityPrint inside it.
func ResolveCmd(path string) (string, error) {
	return resolveCmd(path, runtime.GOOS)
}

// resolveCmd is ResolveCmd for a given GOOS, so tests can cover the macOS
// branch anywhere. Only "darwin" resolves a .app folder.
func resolveCmd(path, goos string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%q does not exist", path)
		}
		return "", fmt.Errorf("%q cannot be read: %v", path, err)
	}
	if info.IsDir() {
		if goos != "darwin" || !strings.EqualFold(filepath.Ext(path), ".app") {
			return "", fmt.Errorf("%q is a folder, not a file", path)
		}
		inner := filepath.Join(path, macAppExe)
		fi, err := os.Stat(inner)
		if err != nil || fi.IsDir() {
			return "", fmt.Errorf("%q is an app bundle without %s", path, filepath.ToSlash(macAppExe))
		}
		return inner, nil
	}
	return path, nil
}

// ValidateCmd checks a Creality Print executable override; see ResolveCmd.
func ValidateCmd(path string) error {
	_, err := ResolveCmd(path)
	return err
}

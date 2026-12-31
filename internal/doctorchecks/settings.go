package doctorchecks

import (
	"context"

	"github.com/sairaph/mcp-wizard/doctor"

	"github.com/sairaph/creality-slicer-mcp/internal/domain"
	"github.com/sairaph/creality-slicer-mcp/internal/stepconv"
)

// SettingsCheck reports the settings read from the environment, fails on a value
// the MCP server would refuse to start with, and warns of a wrong Python for STEP.
type SettingsCheck struct{}

func (SettingsCheck) Name() string { return "Settings" }

func (c SettingsCheck) Run(_ context.Context) doctor.Result {
	settings, err := domain.SettingsFromEnv()
	if err != nil {
		return doctor.Result{Name: c.Name(), Status: doctor.Fail, Detail: err.Error() + " (the MCP server will not start)"}
	}
	detail := domain.EnvCmd + " is not set; Creality Print is detected"
	if settings.Cmd != "" {
		detail = "Creality Print: " + settings.Cmd + " (from " + domain.EnvCmd + ")"
	}
	if settings.Printer != "" {
		detail += "; default printer: " + settings.Printer + " (from " + domain.EnvPrinter + ")"
	}
	if settings.StepPython != "" {
		if err := stepconv.CheckPython(settings.StepPython); err != nil {
			return doctor.Result{Name: c.Name(), Status: doctor.Warn, Detail: detail + "; " + err.Error() + " (add_model cannot read STEP files)"}
		}
		detail += "; STEP files: " + settings.StepPython + " (from " + domain.EnvStepPython + ")"
	}
	return doctor.Result{Name: c.Name(), Status: doctor.OK, Detail: detail}
}

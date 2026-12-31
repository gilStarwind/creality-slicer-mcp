# Configuration

[Back to README](../README.md) · [Installation](installation.md) · [Tools](tools.md)

## Environment variables

The MCP server reads its settings from environment variables, which you set in
the `env` block of the `creality-slicer-mcp` entry in your AI client's
configuration:

| Variable | Default | Purpose |
| --- | --- | --- |
| `CREALITY_SLICER_MCP_CMD` | auto-detected | Absolute path of the Creality Print executable (`CrealityPrint.exe` on Windows; on macOS the `Creality Print.app` or the `CrealityPrint` binary in its `Contents/MacOS` folder), when Creality Print is installed somewhere the server does not find it. It must be an absolute path to an existing file. |
| `CREALITY_SLICER_MCP_PRINTER` | `Creality K2 0.4 nozzle` | The printer preset used where a request names none, by its exact name, such as `Creality K2 Plus 0.4 nozzle`. |
| `CREALITY_SLICER_MCP_STEP_PYTHON` | looked for | Absolute path of the Python that reads STEP files for `add_model`: one with Open CASCADE, which the `cadquery` and `build123d` packages bring. Without it the server looks in the active environment, the usual environment folders of your home folder (`.venv`, `.venvs/*`, `.virtualenvs/*`, pyenv, conda) and the Python on `PATH`, and tries each one that seems to have it. A wrong path does not stop the server: `doctor` warns and `add_model` refuses STEP files. |
| `TRANSPORT` | `stdio` | `http` serves MCP over Streamable HTTP instead. |
| `ADDR` | `127.0.0.1:8080` | Listen address when `TRANSPORT=http`. |
| `CREALITY_SLICER_MCP_ONLY_TEXT_FEEDBACK` | unset (screenshots on) | `1` (or `true`, `yes`, `on`) leaves the automatic screenshots out of the replies of the tools that change a project; `0` (or `false`, `no`, `off`) keeps them. It wins over the tools' `include_screenshot` argument. `get_view` still draws: asking for a picture is not feedback. |

Slicing needs Creality Print 8.0, 7.3 or 7.2 on Windows or on an Apple silicon Mac. macOS support is new and
experimental. Intel Macs are not supported (Creality's macOS build is Apple
silicon only). On Linux the server
installs and answers, but reports that it cannot slice, and
`CREALITY_SLICER_MCP_CMD` does not change that. The server keeps its own data
(projects, cache) in `~/.creality-slicer-mcp` on every platform, so on macOS
that is `/Users/<you>/.creality-slicer-mcp`.

Set `CREALITY_SLICER_MCP_PRINTER` when your printer is not a K2 with a 0.4 nozzle, for example a K2 Plus:

```json
"env": {
  "TRANSPORT": "stdio",
  "CREALITY_SLICER_MCP_PRINTER": "Creality K2 Plus 0.4 nozzle"
}
```

New projects, `list_presets`, the default column of `search_settings` (the printer's own default process and filament) and the preset checks of `get_slicer_status` and `doctor` then use that printer. Existing projects keep theirs. The name is not checked at startup, because the presets come from Creality Print: `doctor` warns and `get_slicer_status` says so when it is not installed. `creality-slicer-mcp presets printer --printer any` lists the names. Creality's `Creality K2 0.2 nozzle` preset names a default process that does not exist (seen in Creality Print 8.0): with it, give `process` to `create_project`. The variable applies to the program that reads it: for the terminal commands, set it in the shell too.

Use `CREALITY_SLICER_MCP_ONLY_TEXT_FEEDBACK=1` for a client that cannot show images or when replies must stay small. Any other value than the ones listed stops the server at startup like the other variables.

An invalid value of `CREALITY_SLICER_MCP_CMD` stops the server at startup (exit
status 2) with a message naming the variable, and `creality-slicer-mcp doctor`
reports it as a failure. `TRANSPORT` must be `stdio` or `http` (case-insensitive); any other
value stops the server the same way, and with `http` so does an `ADDR` that is
not `host:port`. For example, a client entry that names the slicer explicitly:

```json
{
  "mcpServers": {
    "creality-slicer-mcp": {
      "command": "creality-slicer-mcp",
      "args": ["mcp"],
      "env": {
        "TRANSPORT": "stdio",
        "CREALITY_SLICER_MCP_CMD": "C:\\Program Files\\Creality\\Creality Print 7.2\\CrealityPrint.exe"
      }
    }
  }
}
```

On macOS the value is the app bundle or its executable, for example
`/Applications/Creality Print.app` (or
`/Applications/Creality Print.app/Contents/MacOS/CrealityPrint`).

Restart your AI client after changing its configuration. Running
`creality-slicer-mcp install` again leaves an entry you edited as it is (the
wizard shows it deselected), unless you select that client, name it with
`--clients`, or pass `--all`; `creality-slicer-mcp uninstall` removes it like
any other.

## Per-user folders

Everything the server keeps for you lives under `.creality-slicer-mcp` in your
home folder:

| Folder | Holds |
| --- | --- |
| `.creality-slicer-mcp/cache` | Scratch files of a run, removed when the run ends. `uninstall --all` removes the folder. |
| `.creality-slicer-mcp/projects` | Your projects, one folder each. `uninstall --all` keeps them. |

On macOS and Linux the installer also puts the program in
`.creality-slicer-mcp/bin`; on Windows it goes to
`%LOCALAPPDATA%\creality-slicer-mcp\bin`. `creality-slicer-mcp doctor` checks
that the data folder can be written.

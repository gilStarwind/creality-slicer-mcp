package slicer

// v80 is the dialect of Creality Print 8.0.x. Its command line is the 7.3 one:
// the same flags with the same meaning and the same exit codes (compared in the
// source, v7.3.0 against v8.0.0: src/slic3r/CLI, and the CLI_ codes of
// src/libslic3r/Utils.hpp). What differs is the version folder under --datadir.
// The flags 8.0 adds for diagnostics are not sent.
type v80 struct{ v73 }

func (*v80) Name() string { return "v80" }

// DataSubdir is the version folder the CLI appends to --datadir.
func (*v80) DataSubdir() string { return "8.0" }

// Classify implements Dialect; 8.0 has the exit codes of 7.3.
func (*v80) Classify(exitCode int32, stderr string) Outcome {
	return classify(ExecResult{ExitCode: exitCode}, stderr, LookupExitCode73, "8.0")
}

// ClassifyExit implements Dialect.
func (*v80) ClassifyExit(res ExecResult, stderr string) Outcome {
	return classify(res, stderr, LookupExitCode73, "8.0")
}

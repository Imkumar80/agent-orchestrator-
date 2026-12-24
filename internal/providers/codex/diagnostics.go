package codex

// DiagnosticCommand uses the same executable/shim resolution as execution.
// It does not start a process or alter provider configuration.
func DiagnosticCommand(path string) (string, []string, error) { return resolveExecutable(path) }

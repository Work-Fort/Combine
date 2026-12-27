package domain

// Severities of a health check. An error makes Combine unhealthy; a warning
// still counts as up.
const (
	HealthOK      = "ok"
	HealthWarning = "warning"
	HealthError   = "error"
)

// HealthResult is the outcome of one health check.
type HealthResult struct {
	Name     string
	Severity string
	Message  string
}

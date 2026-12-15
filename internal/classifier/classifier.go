// Package classifier decides whether a finished attempt passed, failed by design, or failed for infra reasons.
// M2 handles pass / design / everything-else-is-infra; M4 adds the full cause table.
package classifier

import "strings"

type Facts struct {
	ExitCode int
	LogTail  string
	TimedOut bool
	// PodReason is the Kubernetes reason (OOMKilled, Evicted, ...) when the runner could not report.
	PodReason string
}

const (
	Pass         = "pass"
	Design       = "design"
	InfraUnknown = "infra:unknown"
)

func Classify(f Facts) string {
	switch {
	case f.ExitCode == 0 && !f.TimedOut && f.PodReason == "":
		return Pass
	case f.ExitCode == 1 && strings.Contains(f.LogTail, "TEST FAILED") && !f.TimedOut && f.PodReason == "":
		return Design
	default:
		return InfraUnknown
	}
}

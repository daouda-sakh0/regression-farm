// Package classifier decides whether a finished attempt passed, failed by design, or failed for an
// infrastructure reason. One table-driven function; every row has a unit test.
package classifier

import "strings"

type Facts struct {
	ExitCode  int
	LogTail   string
	TimedOut  bool
	PodReason string // Kubernetes/runner-observed reason: OOMKilled, Evicted, NoPod, ...
}

const (
	Pass           = "pass"
	Design         = "design"
	InfraLicense   = "infra:license"
	InfraOOM       = "infra:oom"
	InfraNode      = "infra:node"
	InfraTimeout   = "infra:timeout"
	InfraToolCrash = "infra:tool_crash"
	InfraUnknown   = "infra:unknown"
)

func IsInfra(cause string) bool { return strings.HasPrefix(cause, "infra:") }

type rule struct {
	match func(Facts) bool
	cause string
}

var nodeReasons = map[string]bool{"Evicted": true, "NoPod": true, "NodeLost": true, "NodeAffinity": true, "Shutdown": true, "Terminated": true}

// Rules are evaluated in order; the first match wins. Environment facts (pod reason, timeout)
// come before exit codes because they explain the exit code, not the other way round.
var rules = []rule{
	{func(f Facts) bool { return f.PodReason == "OOMKilled" }, InfraOOM},
	{func(f Facts) bool { return nodeReasons[f.PodReason] }, InfraNode},
	{func(f Facts) bool { return f.TimedOut }, InfraTimeout},
	{func(f Facts) bool { return f.PodReason != "" }, InfraUnknown},
	{func(f Facts) bool { return f.ExitCode == 0 }, Pass},
	{func(f Facts) bool { return f.ExitCode == 1 && strings.Contains(f.LogTail, "TEST FAILED") }, Design},
	{func(f Facts) bool { return f.ExitCode == 3 || strings.Contains(f.LogTail, "LICENSE ERROR") }, InfraLicense},
	{func(f Facts) bool { return f.ExitCode == 139 || strings.Contains(f.LogTail, "segfault") }, InfraToolCrash},
}

func Classify(f Facts) string {
	for _, r := range rules {
		if r.match(f) {
			return r.cause
		}
	}
	return InfraUnknown
}

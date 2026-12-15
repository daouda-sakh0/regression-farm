package classifier

import "testing"

func TestClassifyTable(t *testing.T) {
	cases := []struct {
		name string
		f    Facts
		want string
	}{
		{"exit 0 passes", Facts{ExitCode: 0, LogTail: "TEST PASSED"}, Pass},
		{"exit 1 with TEST FAILED is design", Facts{ExitCode: 1, LogTail: "TEST FAILED: assertion"}, Design},
		{"exit 1 without TEST FAILED is unknown", Facts{ExitCode: 1, LogTail: "boom"}, InfraUnknown},
		{"exit 3 is license", Facts{ExitCode: 3}, InfraLicense},
		{"LICENSE ERROR in log is license", Facts{ExitCode: 2, LogTail: "LICENSE ERROR: no license available"}, InfraLicense},
		{"OOMKilled pod reason", Facts{ExitCode: 137, PodReason: "OOMKilled"}, InfraOOM},
		{"runner-detected OOM beats SIGKILL exit", Facts{ExitCode: 137, PodReason: "OOMKilled", LogTail: "LICENSE CHECKOUT"}, InfraOOM},
		{"Evicted pod", Facts{ExitCode: -1, PodReason: "Evicted"}, InfraNode},
		{"no pod at all", Facts{ExitCode: -1, PodReason: "NoPod"}, InfraNode},
		{"node lost", Facts{ExitCode: -1, PodReason: "NodeLost"}, InfraNode},
		{"runner timeout", Facts{ExitCode: 124, TimedOut: true}, InfraTimeout},
		{"timeout beats design text", Facts{ExitCode: 124, TimedOut: true, LogTail: "TEST FAILED"}, InfraTimeout},
		{"exit 139 is tool crash", Facts{ExitCode: 139}, InfraToolCrash},
		{"segfault text is tool crash", Facts{ExitCode: 2, LogTail: "segfault in simulator kernel"}, InfraToolCrash},
		{"anything else is unknown", Facts{ExitCode: 42}, InfraUnknown},
		{"exit 0 with a bad pod reason is not a pass", Facts{ExitCode: 0, PodReason: "Evicted"}, InfraNode},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.f); got != c.want {
				t.Fatalf("got %s want %s", got, c.want)
			}
		})
	}
}

func TestIsInfra(t *testing.T) {
	if !IsInfra(InfraOOM) || IsInfra(Design) || IsInfra(Pass) {
		t.Fatal("IsInfra wrong")
	}
}

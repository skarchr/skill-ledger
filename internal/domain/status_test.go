package domain

import "testing"

func TestStatePrecedence(t *testing.T) {
	tests := []struct {
		name  string
		facts Facts
		want  State
	}{
		{"conflict wins", Facts{Conflict: true, Ownership: OwnershipImported}, StateConflicted},
		{"divergence wins over unavailable", Facts{Ownership: OwnershipImported, LocalHash: "changed", BaselineHash: "base", UpstreamChecked: true}, StateDiverged},
		{"native", Facts{Ownership: OwnershipNative}, StateNative},
		{"unchecked", Facts{Ownership: OwnershipImported, LocalHash: "base", BaselineHash: "base"}, StateUnchecked},
		{"unbound", Facts{Ownership: OwnershipImported, LocalHash: "base", BaselineHash: "base", UpstreamChecked: true, UpstreamUnconfigured: true}, StateUnbound},
		{"unavailable", Facts{Ownership: OwnershipImported, LocalHash: "base", BaselineHash: "base", UpstreamChecked: true}, StateUnavailable},
		{"outdated", Facts{Ownership: OwnershipImported, LocalHash: "base", BaselineHash: "base", UpstreamChecked: true, UpstreamAvailable: true, UpstreamHash: "next"}, StateOutdated},
		{"current", Facts{Ownership: OwnershipImported, LocalHash: "base", BaselineHash: "base", UpstreamChecked: true, UpstreamAvailable: true, UpstreamHash: "base"}, StateCurrent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.facts.State(); got != tt.want {
				t.Fatalf("State() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestManifestRejectsPathTraversalName(t *testing.T) {
	manifest := NewManifest()
	manifest.Skills = []Skill{{Name: "../outside", Ownership: OwnershipNative}}
	if err := manifest.Validate(); err == nil {
		t.Fatal("expected invalid name error")
	}
}

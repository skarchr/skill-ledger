package ledger

import (
	"fmt"
	"testing"

	"github.com/skarchr/skill-ledger/internal/domain"
)

func TestPackageFileFromDiagnosticRoundTripsPaths(t *testing.T) {
	for _, file := range []string{"SKILL.md", "data/my file.csv", `odd "quoted" name.txt`} {
		diagnostic := domain.Diagnostic{Code: DiagnosticPackageFileIncluded, Message: fmt.Sprintf(packageFileMessageFormat, file)}
		got, ok := PackageFileFromDiagnostic(diagnostic)
		if !ok || got != file {
			t.Fatalf("PackageFileFromDiagnostic(%q) = %q, %v; want %q, true", diagnostic.Message, got, ok, file)
		}
	}
	if _, ok := PackageFileFromDiagnostic(domain.Diagnostic{Code: "upstream_notice_included", Message: `include package file "x"`}); ok {
		t.Fatal("other diagnostic codes must not be read as package files")
	}
}

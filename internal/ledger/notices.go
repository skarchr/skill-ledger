package ledger

import (
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/packagefs"
)

func localSourceRoot(sources []config.LocalSource, id string) (string, bool) {
	for _, source := range sources {
		if source.ID == id {
			return source.Path, true
		}
	}
	return "", false
}

func materializeLocalWithNotices(sourceRoot, packageRoot string) (string, func(), error) {
	if err := packagefs.ValidateImport(packageRoot); err != nil {
		return "", nil, err
	}
	tmp, err := os.MkdirTemp("", "skill-ledger-local-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	destination := filepath.Join(tmp, "package")
	if err := packagefs.Copy(packageRoot, destination); err != nil {
		cleanup()
		return "", nil, err
	}
	notices, err := packagefs.ReadLocalAncestorNotices(sourceRoot, packageRoot)
	if err == nil {
		_, err = packagefs.AttachNotices(destination, notices)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return destination, cleanup, nil
}

const (
	DiagnosticPackageFileIncluded = "package_file_included"
	packageFileMessageFormat      = "include package file %q"
)

// PackageFileFromDiagnostic returns the package-relative path named by a
// DiagnosticPackageFileIncluded diagnostic, so callers can list files without
// repeating the message text.
func PackageFileFromDiagnostic(diagnostic domain.Diagnostic) (string, bool) {
	if diagnostic.Code != DiagnosticPackageFileIncluded {
		return "", false
	}
	var file string
	if _, err := fmt.Sscanf(diagnostic.Message, packageFileMessageFormat, &file); err != nil {
		return "", false
	}
	return file, true
}

func appendNoticeDiagnostics(plan *domain.Plan, skill, packagePath string) error {
	if err := packagefs.ValidateImport(packagePath); err != nil {
		return err
	}
	files, err := packagefs.FilePaths(packagePath)
	if err != nil {
		return err
	}
	for _, file := range files {
		plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{Code: DiagnosticPackageFileIncluded, Severity: domain.SeverityInfo, Skill: skill, Message: fmt.Sprintf(packageFileMessageFormat, file)})
	}
	paths, err := packagefs.AttachedNoticePaths(packagePath)
	if err != nil {
		return err
	}
	hasLicense := false
	for _, noticePath := range paths {
		if packagefs.IsLicenseName(path.Base(noticePath)) {
			hasLicense = true
		}
		plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
			Code: "upstream_notice_included", Severity: domain.SeverityInfo, Skill: skill,
			Message: fmt.Sprintf("include upstream notice %s", noticePath),
		})
	}
	entries, err := os.ReadDir(packagePath)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && packagefs.IsLicenseName(entry.Name()) {
			hasLicense = true
			break
		}
	}
	if !hasLicense {
		plan.Diagnostics = append(plan.Diagnostics, domain.Diagnostic{
			Code: "license_file_missing", Severity: domain.SeverityWarning, Skill: skill,
			Message: packagefs.MissingLicenseMessage,
		})
	}
	return nil
}

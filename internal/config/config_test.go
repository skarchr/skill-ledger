package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/skarchr/skill-ledger/internal/domain"
)

func TestManifestRoundTripIsSorted(t *testing.T) {
	ledger := t.TempDir()
	manifest := domain.NewManifest()
	manifest.Skills = []domain.Skill{
		{Name: "zeta", Ownership: domain.OwnershipNative},
		{Name: "alpha", Ownership: domain.OwnershipNative},
	}
	if err := SaveManifest(ledger, manifest); err != nil {
		t.Fatal(err)
	}
	got, err := LoadManifest(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if names := []string{got.Skills[0].Name, got.Skills[1].Name}; !reflect.DeepEqual(names, []string{"alpha", "zeta"}) {
		t.Fatalf("names = %v", names)
	}
	if filepath.Base(filepath.Join(ledger, ManifestName)) != ManifestName {
		t.Fatal("unexpected manifest path")
	}
}

func TestHostRejectsDuplicateTargets(t *testing.T) {
	host := Host{LedgerPath: "/ledger", Targets: []Target{{Name: "codex", Path: "/a"}, {Name: "codex", Path: "/b"}}}
	if err := host.Validate(); err == nil {
		t.Fatal("expected duplicate target error")
	}
}

func TestHealthCheckReportsMissingAndNonDirectoryConfiguredPaths(t *testing.T) {
	root := t.TempDir()
	localFile := filepath.Join(root, "source-file")
	if err := os.WriteFile(localFile, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingTarget := filepath.Join(root, "missing-target")
	diagnostics := HealthCheck(Host{
		LocalSources: []LocalSource{{ID: "source", Path: localFile}},
		Targets:      []Target{{Name: "codex", Path: missingTarget}},
	})
	if len(diagnostics) != 2 {
		t.Fatalf("health diagnostics = %+v", diagnostics)
	}
	if diagnostics[0].Code != "local_source_path_not_directory" || diagnostics[0].Severity != domain.SeverityWarning {
		t.Fatalf("local source diagnostic = %+v", diagnostics[0])
	}
	if diagnostics[1].Code != "target_path_missing" || diagnostics[1].Severity != domain.SeverityWarning {
		t.Fatalf("target diagnostic = %+v", diagnostics[1])
	}
}

func TestHostRejectsDuplicateTargetPaths(t *testing.T) {
	host := Host{LedgerPath: "/ledger", Targets: []Target{{Name: "codex", Path: "/same"}, {Name: "claude", Path: "/same/."}}}
	if err := host.Validate(); err == nil {
		t.Fatal("expected duplicate target path error")
	}
}

func TestHostValidatesPortableLocalSources(t *testing.T) {
	tests := []struct {
		name    string
		sources []LocalSource
	}{
		{"duplicate ids", []LocalSource{{ID: "skills", Path: "/one"}, {ID: "skills", Path: "/two"}}},
		{"invalid id", []LocalSource{{ID: "../skills", Path: "/one"}}},
		{"relative path", []LocalSource{{ID: "skills", Path: "relative"}}},
		{"overlapping paths", []LocalSource{{ID: "all", Path: "/sources"}, {ID: "nested", Path: "/sources/nested"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			host := Host{LedgerPath: "/ledger", LocalSources: test.sources}
			if err := host.Validate(); err == nil {
				t.Fatal("expected local source validation error")
			}
		})
	}
}

func TestAddLocalSourcesPreservesHostConfiguration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.toml")
	host := Host{
		LedgerPath:   filepath.Join(root, "ledger"),
		LocalSources: []LocalSource{{ID: "existing", Path: filepath.Join(root, "existing")}},
		Targets:      []Target{{Name: "codex", Path: filepath.Join(root, "target"), Enabled: true}},
	}
	if err := SaveHost(path, host); err != nil {
		t.Fatal(err)
	}
	added := LocalSource{ID: "new-skills", Path: filepath.Join(root, "new")}
	got, err := AddLocalSources(path, Host{}, []LocalSource{added})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.LocalSources) != 2 || len(got.Targets) != 1 || got.LedgerPath != host.LedgerPath {
		t.Fatalf("updated host = %+v", got)
	}
	if _, err := AddLocalSources(path, Host{}, []LocalSource{added}); err != nil {
		t.Fatalf("idempotent add failed: %v", err)
	}
	reloaded, err := LoadHost(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.LocalSources) != 2 {
		t.Fatalf("duplicate binding was added: %+v", reloaded.LocalSources)
	}
}

func TestLoadManifestRejectsLegacyManifest(t *testing.T) {
	ledger := t.TempDir()
	if err := os.WriteFile(filepath.Join(ledger, legacyManifestName), []byte("schema_version = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(ledger); err == nil {
		t.Fatal("expected legacy manifest error")
	}
}

func TestDefaultPathsRejectsLegacyDirectories(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	legacy := filepath.Join(root, "state", legacyDirName)
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultPaths(); err == nil {
		t.Fatal("expected legacy directory error")
	}
	if err := os.MkdirAll(filepath.Join(root, "state", "skill-ledger"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultPaths(); err != nil {
		t.Fatalf("legacy directory beside current one: %v", err)
	}
}

func TestLegacyManifestUpgradePreservesNames(t *testing.T) {
	ledger := t.TempDir()
	path := filepath.Join(ledger, ManifestName)
	original := "schema_version = 1\n[[skills]]\nname = 'review'\nownership = 'native'\n"
	if err := os.WriteFile(path, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(ledger)
	if err != nil || manifest.Skills[0].TargetName() != "review" {
		t.Fatalf("legacy: %+v %v", manifest, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Fatal("reading changed manifest")
	}
	if err := SaveManifest(ledger, manifest); err != nil {
		t.Fatal(err)
	}
	upgraded, err := LoadManifest(ledger)
	if err != nil || upgraded.SchemaVersion != domain.SchemaVersion || upgraded.Skills[0].Name != "review" {
		t.Fatalf("upgrade: %+v %v", upgraded, err)
	}
}

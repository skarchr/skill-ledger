package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/skarchr/skill-ledger/internal/config"
)

var testUUIDV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestVersionFlagPrintsStampedVersionWithoutConfig(t *testing.T) {
	setXDG(t, t.TempDir())
	previous := version
	version = "v1.2.3"
	t.Cleanup(func() { version = previous })
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--version"}, &out, &errOut, nil); code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, errOut.String())
	}
	if got := out.String(); got != "skle version v1.2.3\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestStatusJSONContract(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	writeCLIFile(t, filepath.Join(ledgerPath, "alpha", "SKILL.md"), "# Alpha\n")
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"--ledger", ledgerPath, "status", "--json"}, &out, &errOut, nil)
	if code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, errOut.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["schema_version"] != float64(1) || got["command"] != "status" {
		t.Fatalf("unexpected envelope: %v", got)
	}
}

func TestPlanAndApplyExitCodes(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	targetPath := filepath.Join(root, "target")
	writeCLIFile(t, filepath.Join(ledgerPath, "alpha", "SKILL.md"), "# Alpha\n")
	configPath := filepath.Join(root, "config.toml")
	if err := config.SaveHost(configPath, config.Host{LedgerPath: ledgerPath, Targets: []config.Target{{Name: "codex", Path: targetPath, Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--config", configPath, "plan", "--json"}, &out, &errOut, nil); code != 3 {
		t.Fatalf("plan code = %d, stderr = %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run(context.Background(), []string{"--config", configPath, "apply"}, &out, &errOut, nil); code != 2 {
		t.Fatalf("unconfirmed apply code = %d, stderr = %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run(context.Background(), []string{"--config", configPath, "apply", "--yes"}, &out, &errOut, nil); code != 0 {
		t.Fatalf("apply code = %d, stderr = %s", code, errOut.String())
	}
}

func TestLocalImportUsesHostSourceBinding(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	sourcePath := filepath.Join(root, "sources")
	writeCLIFile(t, filepath.Join(sourcePath, "alpha", "SKILL.md"), "# Alpha\n")
	configPath := filepath.Join(root, "config.toml")
	if err := config.SaveHost(configPath, config.Host{
		LedgerPath:   ledgerPath,
		LocalSources: []config.LocalSource{{ID: "personal-skills", Path: sourcePath}},
	}); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--config", configPath, "import", sourcePath, "--yes"}, &out, &errOut, nil); code != 0 {
		t.Fatalf("import code = %d, stderr = %s", code, errOut.String())
	}
	manifest, err := config.LoadManifest(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0].Source == nil || manifest.Skills[0].Source.SourceID != "personal-skills" || manifest.Skills[0].Source.PackagePath != "alpha" {
		t.Fatalf("portable provenance = %+v", manifest.Skills)
	}
}

func TestLocalImportAddsProposedHostSourceOnlyAfterConfirmation(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	sourcePath := filepath.Join(root, "My Skills")
	writeCLIFile(t, filepath.Join(sourcePath, "alpha", "SKILL.md"), "# Alpha\n")
	configPath := filepath.Join(root, "config.toml")
	if err := config.SaveHost(configPath, config.Host{LedgerPath: ledgerPath}); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--config", configPath, "import", sourcePath}, &out, &errOut, nil); code != 2 {
		t.Fatalf("preview code = %d, stderr = %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "add local source ") || !strings.Contains(out.String(), sourcePath) {
		t.Fatalf("preview lacks proposed source: %s", out.String())
	}
	host, err := config.LoadHost(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(host.LocalSources) != 0 {
		t.Fatalf("unconfirmed preview changed config: %+v", host.LocalSources)
	}

	out.Reset()
	errOut.Reset()
	if code := Run(context.Background(), []string{"--config", configPath, "import", sourcePath, "--yes"}, &out, &errOut, nil); code != 0 {
		t.Fatalf("confirmed import code = %d, stderr = %s", code, errOut.String())
	}
	host, err = config.LoadHost(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(host.LocalSources) != 1 || !testUUIDV4Pattern.MatchString(host.LocalSources[0].ID) || host.LocalSources[0].Path != sourcePath {
		t.Fatalf("saved source = %+v", host.LocalSources)
	}
	manifest, err := config.LoadManifest(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0].Source == nil || manifest.Skills[0].Source.SourceID != host.LocalSources[0].ID || manifest.Skills[0].Source.PackagePath != "alpha" {
		t.Fatalf("portable manifest = %+v", manifest.Skills)
	}
	manifestData, err := os.ReadFile(filepath.Join(ledgerPath, config.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifestData), sourcePath) {
		t.Fatalf("portable manifest leaked the local path: %s", manifestData)
	}
}

func TestRemoveRequiresConfirmationAndDeletesSkill(t *testing.T) {
	root := t.TempDir()
	setXDG(t, root)
	ledgerPath := filepath.Join(root, "ledger")
	writeCLIFile(t, filepath.Join(ledgerPath, "alpha", "SKILL.md"), "# Alpha\n")
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"--ledger", ledgerPath, "remove", "alpha"}, &out, &errOut, nil); code != 2 {
		t.Fatalf("unconfirmed remove code = %d, stderr = %s", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(ledgerPath, "alpha")); err != nil {
		t.Fatalf("unconfirmed remove changed ledger: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := Run(context.Background(), []string{"--ledger", ledgerPath, "remove", "alpha", "--yes"}, &out, &errOut, nil); code != 0 {
		t.Fatalf("remove code = %d, stderr = %s", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(ledgerPath, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("skill survived remove: %v", err)
	}
}

func setXDG(t *testing.T, root string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
}

func writeCLIFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/skarchr/skill-ledger/internal/config"
	"github.com/skarchr/skill-ledger/internal/domain"
	"github.com/skarchr/skill-ledger/internal/ledger"
	"github.com/skarchr/skill-ledger/internal/publish"
)

func TestRenamePopupAndCollisionImportNames(t *testing.T) {
	root := t.TempDir()
	lp := filepath.Join(root, "ledger")
	source := filepath.Join(root, "source")
	for _, dir := range []string{lp, source} {
		if err := os.MkdirAll(filepath.Join(dir, "alpha"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "alpha", "SKILL.md"), []byte("# Alpha\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ls := ledger.Service{LedgerPath: lp, StateDir: filepath.Join(root, "state"), LocalSources: []config.LocalSource{{ID: "source", Path: source}}}
	m := New(context.Background(), Runtime{Ledger: ls, Publisher: publish.Service{LedgerPath: lp, StateDir: ls.StateDir}})
	m.mode = modeDashboard
	m.statuses = []ledger.SkillStatus{{Name: "alpha", Ownership: domain.OwnershipNative}}
	_, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: 'r', Text: "r"}))
	if cmd != nil || m.mode != modeInput || m.inputKind != inputRename || m.fields[0].value != "alpha" {
		t.Fatal("rename popup not opened")
	}
	m.fields[0].value = "a"
	if cmd := m.finishInput(); cmd != nil || m.err == nil || m.mode != modeInput {
		t.Fatal("invalid name dismissed input")
	}
	if !strings.Contains(m.renderInputModal(100).content, "2–64") {
		t.Fatal("name constraint missing")
	}
	m.fields[0].value = "team-alpha"
	msg := m.finishInput()().(appliedMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	manifest, _ := config.LoadManifest(lp)
	skill, ok := manifest.Find("team-alpha")
	if !ok || skill.TargetName() != "alpha" {
		t.Fatalf("rename: %+v", skill)
	}
	// Restore a colliding native name to exercise the import composer.
	if err := ls.Rename(context.Background(), "team-alpha", "alpha", nil); err != nil {
		t.Fatal(err)
	}
	plan, err := ls.PlanLocalImport(context.Background(), []string{source}, ledger.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(plannedMsg{pending: m.importPending(plan, nil, nil, true)})
	if m.mode != modeInput || m.inputKind != inputImportNames || m.fields[0].value != "alpha-2" {
		t.Fatalf("collision composer: %+v", m.fields)
	}
	m.fields[0].value = "alpha"
	if cmd := m.finishInput(); cmd != nil || m.err == nil || m.mode != modeInput {
		t.Fatal("collision accepted")
	}
	m.fields[0].value = "imported-alpha"
	if cmd := m.finishInput(); cmd != nil || m.mode != modeConfirm {
		t.Fatal("name edit did not open confirmation")
	}
	if err := m.pending.apply(); err != nil {
		t.Fatal(err)
	}
	manifest, _ = config.LoadManifest(lp)
	skill, ok = manifest.Find("imported-alpha")
	if !ok || skill.TargetName() != "alpha" {
		t.Fatalf("import: %+v", skill)
	}
}

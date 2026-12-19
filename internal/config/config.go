package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/skarchr/skill-ledger/internal/domain"
)

const ManifestName = "skill-ledger.toml"

// Names used before the rename to skill-ledger. Finding them on disk is an
// error so an old ledger or host directory is never mistaken for an empty one.
const (
	legacyManifestName = ".skillledger.toml"
	legacyDirName      = "skillledger"
)

type Target struct {
	Name    string `toml:"name" json:"name"`
	Path    string `toml:"path" json:"path"`
	Enabled bool   `toml:"enabled" json:"enabled"`
}

type LocalSource struct {
	ID   string `toml:"id" json:"id"`
	Path string `toml:"path" json:"path"`
}

type Host struct {
	LedgerPath   string        `toml:"ledger_path" json:"ledger_path"`
	LocalSources []LocalSource `toml:"local_sources" json:"local_sources"`
	Targets      []Target      `toml:"targets" json:"targets"`
}

type Paths struct {
	ConfigFile string
	StateDir   string
	CacheDir   string
}

func DefaultPaths() (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, fmt.Errorf("resolve user home directory: %w", err)
	}
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		configDir = filepath.Join(home, ".config")
	}
	cacheDir := os.Getenv("XDG_CACHE_HOME")
	if cacheDir == "" {
		cacheDir = filepath.Join(home, ".cache")
	}
	stateBase := os.Getenv("XDG_STATE_HOME")
	if stateBase == "" {
		stateBase = filepath.Join(home, ".local", "state")
	}
	for _, base := range []string{configDir, stateBase, cacheDir} {
		if err := rejectLegacyDir(base); err != nil {
			return Paths{}, err
		}
	}
	return Paths{
		ConfigFile: filepath.Join(configDir, "skill-ledger", "config.toml"),
		StateDir:   filepath.Join(stateBase, "skill-ledger"),
		CacheDir:   filepath.Join(cacheDir, "skill-ledger"),
	}, nil
}

func rejectLegacyDir(base string) error {
	legacy := filepath.Join(base, legacyDirName)
	current := filepath.Join(base, "skill-ledger")
	if _, err := os.Stat(legacy); err != nil {
		return nil
	}
	if _, err := os.Stat(current); err == nil {
		return nil
	}
	return fmt.Errorf("found %s from an older version; move it to %s", legacy, current)
}

func LoadHost(path string) (Host, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Host{}, nil
		}
		return Host{}, fmt.Errorf("read host config: %w", err)
	}
	var host Host
	if err := toml.Unmarshal(data, &host); err != nil {
		return Host{}, fmt.Errorf("decode host config: %w", err)
	}
	if err := host.Validate(); err != nil {
		return Host{}, err
	}
	return host, nil
}

func (h *Host) Normalize() {
	sort.Slice(h.LocalSources, func(i, j int) bool { return h.LocalSources[i].ID < h.LocalSources[j].ID })
	sort.Slice(h.Targets, func(i, j int) bool { return h.Targets[i].Name < h.Targets[j].Name })
}

func (h Host) Validate() error {
	if h.LedgerPath == "" {
		return fmt.Errorf("host config requires ledger_path")
	}
	if !filepath.IsAbs(h.LedgerPath) {
		return fmt.Errorf("ledger_path must be absolute")
	}
	seenSourceIDs := make(map[string]struct{}, len(h.LocalSources))
	for i, source := range h.LocalSources {
		if err := domain.ValidateSkillName(source.ID); err != nil {
			return fmt.Errorf("invalid local source id %q: %w", source.ID, err)
		}
		if _, ok := seenSourceIDs[source.ID]; ok {
			return fmt.Errorf("duplicate local source id %q", source.ID)
		}
		seenSourceIDs[source.ID] = struct{}{}
		if source.Path == "" || !filepath.IsAbs(source.Path) {
			return fmt.Errorf("local source %q path must be absolute", source.ID)
		}
		for _, prior := range h.LocalSources[:i] {
			if pathsOverlap(prior.Path, source.Path) {
				return fmt.Errorf("local sources %q and %q have overlapping paths", prior.ID, source.ID)
			}
		}
	}
	seen := make(map[string]struct{}, len(h.Targets))
	seenPaths := make(map[string]string, len(h.Targets))
	for _, target := range h.Targets {
		if target.Name == "" || target.Path == "" {
			return fmt.Errorf("target requires name and path")
		}
		if _, ok := seen[target.Name]; ok {
			return fmt.Errorf("duplicate target name %q", target.Name)
		}
		if !filepath.IsAbs(target.Path) {
			return fmt.Errorf("target %q path must be absolute", target.Name)
		}
		cleanPath := filepath.Clean(target.Path)
		if prior, ok := seenPaths[cleanPath]; ok {
			return fmt.Errorf("targets %q and %q use the same path", prior, target.Name)
		}
		seen[target.Name] = struct{}{}
		seenPaths[cleanPath] = target.Name
	}
	return nil
}

// HealthCheck reports configured local paths that cannot currently be used.
// Missing target directories produce warnings, but sync can create them when
// it first creates a managed link.
func HealthCheck(host Host) []domain.Diagnostic {
	diagnostics := make([]domain.Diagnostic, 0)
	sources := append([]LocalSource(nil), host.LocalSources...)
	targets := append([]Target(nil), host.Targets...)
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	sort.Slice(targets, func(i, j int) bool { return targets[i].Name < targets[j].Name })

	for _, source := range sources {
		diagnostics = append(diagnostics, pathHealthDiagnostic("local source", source.ID, source.Path, "local_source")...)
	}
	for _, target := range targets {
		diagnostics = append(diagnostics, pathHealthDiagnostic("target", target.Name, target.Path, "target")...)
	}
	return diagnostics
}

func pathHealthDiagnostic(kind, name, path, codePrefix string) []domain.Diagnostic {
	info, err := os.Stat(path)
	if err != nil {
		code, message := codePrefix+"_path_unavailable", fmt.Sprintf(`%s %q path cannot be accessed: %s`, kind, name, path)
		if errors.Is(err, os.ErrNotExist) {
			code = codePrefix + "_path_missing"
			message = fmt.Sprintf(`%s %q path does not exist: %s`, kind, name, path)
		}
		return []domain.Diagnostic{{Code: code, Severity: domain.SeverityWarning, Message: message}}
	}
	if !info.IsDir() {
		return []domain.Diagnostic{{
			Code:     codePrefix + "_path_not_directory",
			Severity: domain.SeverityWarning,
			Message:  fmt.Sprintf(`%s %q path is not a directory: %s`, kind, name, path),
		}}
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	a = filepath.Clean(a)
	b = filepath.Clean(b)
	return containsPath(a, b) || containsPath(b, a)
}

func containsPath(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func SaveHost(path string, host Host) error {
	if err := host.Validate(); err != nil {
		return err
	}
	host.Normalize()
	return writeTOMLAtomic(path, host)
}

// AddLocalSources persists proposed machine-local source bindings without
// changing any existing host settings. fallback supplies the ledger path when
// the host config does not exist yet (for example, when --ledger is used).
func AddLocalSources(path string, fallback Host, additions []LocalSource) (Host, error) {
	host, err := LoadHost(path)
	if err != nil {
		return Host{}, err
	}
	if host.LedgerPath == "" {
		host = fallback
	}
	for _, addition := range additions {
		alreadyPresent := false
		for _, existing := range host.LocalSources {
			if existing.ID == addition.ID && filepath.Clean(existing.Path) == filepath.Clean(addition.Path) {
				alreadyPresent = true
				break
			}
		}
		if !alreadyPresent {
			host.LocalSources = append(host.LocalSources, addition)
		}
	}
	if err := SaveHost(path, host); err != nil {
		return Host{}, err
	}
	return host, nil
}

func LoadManifest(ledgerPath string) (domain.Manifest, error) {
	path := filepath.Join(ledgerPath, ManifestName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			legacy := filepath.Join(ledgerPath, legacyManifestName)
			if _, statErr := os.Stat(legacy); statErr == nil {
				return domain.Manifest{}, fmt.Errorf("found %s from an older version; rename it to %s", legacy, ManifestName)
			}
			return domain.NewManifest(), nil
		}
		return domain.Manifest{}, fmt.Errorf("read manifest: %w", err)
	}
	var manifest domain.Manifest
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return domain.Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	manifest.Sort()
	if err := manifest.Validate(); err != nil {
		return domain.Manifest{}, err
	}
	return manifest, nil
}

func SaveManifest(ledgerPath string, manifest domain.Manifest) error {
	manifest.Sort()
	if err := manifest.Validate(); err != nil {
		return err
	}
	manifest.SchemaVersion = domain.SchemaVersion
	return writeTOMLAtomic(filepath.Join(ledgerPath, ManifestName), manifest)
}

func EncodeManifest(manifest domain.Manifest) ([]byte, error) {
	manifest.Sort()
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	manifest.SchemaVersion = domain.SchemaVersion
	return toml.Marshal(manifest)
}

func writeTOMLAtomic(path string, value any) error {
	data, err := toml.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode TOML: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".skill-ledger-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install config: %w", err)
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

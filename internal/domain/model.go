package domain

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

const SchemaVersion = 2

var (
	skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func ValidateSkillName(name string) error {
	if name == "." || name == ".." || !skillNamePattern.MatchString(name) {
		return fmt.Errorf("invalid portable skill name %q", name)
	}
	return nil
}

// ValidateLedgerName applies the length limit for newly entered names.
// Manifest validation uses ValidateSkillName so older names still load.
func ValidateLedgerName(name string) error {
	if len(name) < 2 || len(name) > 64 {
		return fmt.Errorf("ledger names must contain 2–64 characters")
	}
	return ValidateSkillName(name)
}

type Ownership string

const (
	OwnershipNative   Ownership = "native"
	OwnershipImported Ownership = "imported"
)

type SourceKind string

const (
	SourceLocal SourceKind = "local"
	SourceGit   SourceKind = "git"
)

type RefKind string

const (
	RefBranch RefKind = "branch"
	RefTag    RefKind = "tag"
	RefCommit RefKind = "commit"
)

type Source struct {
	Kind SourceKind `toml:"kind" json:"kind"`

	// Kind selects which fields are required. Absolute local source roots stay
	// in the host config so the manifest remains portable between machines.
	SourceID    string `toml:"source_id,omitempty" json:"source_id,omitempty"`
	PackagePath string `toml:"package_path,omitempty" json:"package_path,omitempty"`

	URL      string  `toml:"url,omitempty" json:"url,omitempty"`
	Ref      string  `toml:"ref,omitempty" json:"ref,omitempty"`
	RefKind  RefKind `toml:"ref_kind,omitempty" json:"ref_kind,omitempty"`
	Revision string  `toml:"revision,omitempty" json:"revision,omitempty"`
	Subpath  string  `toml:"subpath,omitempty" json:"subpath,omitempty"`
}

type Skill struct {
	OriginalName string    `toml:"original_name,omitempty" json:"original_name,omitempty"`
	Name         string    `toml:"name" json:"name"`
	Ownership    Ownership `toml:"ownership" json:"ownership"`
	BaselineHash string    `toml:"baseline_hash,omitempty" json:"baseline_hash,omitempty"`
	Source       *Source   `toml:"source,omitempty" json:"source,omitempty"`
}

type Manifest struct {
	SchemaVersion int     `toml:"schema_version" json:"schema_version"`
	Skills        []Skill `toml:"skills" json:"skills"`
}

func NewManifest() Manifest {
	return Manifest{SchemaVersion: SchemaVersion, Skills: []Skill{}}
}

func (m *Manifest) Sort() {
	sort.Slice(m.Skills, func(i, j int) bool { return m.Skills[i].Name < m.Skills[j].Name })
}

func (m Manifest) Find(name string) (Skill, bool) {
	i := sort.Search(len(m.Skills), func(i int) bool { return m.Skills[i].Name >= name })
	if i < len(m.Skills) && m.Skills[i].Name == name {
		return m.Skills[i], true
	}
	for _, skill := range m.Skills {
		if skill.Name == name {
			return skill, true
		}
	}
	return Skill{}, false
}

func (m *Manifest) Upsert(skill Skill) {
	for i := range m.Skills {
		if m.Skills[i].Name == skill.Name {
			m.Skills[i] = skill
			m.Sort()
			return
		}
	}
	m.Skills = append(m.Skills, skill)
	m.Sort()
}

func (m *Manifest) Remove(name string) bool {
	for i := range m.Skills {
		if m.Skills[i].Name != name {
			continue
		}
		m.Skills = append(m.Skills[:i], m.Skills[i+1:]...)
		return true
	}
	return false
}

// TargetName keeps adoption paths stable when a skill is renamed in the ledger.
// Legacy records without OriginalName use their ledger name.
func (s Skill) TargetName() string {
	if s.OriginalName != "" {
		return s.OriginalName
	}
	return s.Name
}

func (m Manifest) Validate() error {
	if m.SchemaVersion != SchemaVersion && m.SchemaVersion != 1 {
		return fmt.Errorf("unsupported manifest schema %d", m.SchemaVersion)
	}
	seen := make(map[string]struct{}, len(m.Skills))
	for _, skill := range m.Skills {
		if err := ValidateSkillName(skill.Name); err != nil {
			return err
		}
		if err := ValidateSkillName(skill.TargetName()); err != nil {
			return err
		}
		if _, ok := seen[skill.Name]; ok {
			return fmt.Errorf("manifest contains duplicate skill %q", skill.Name)
		}
		seen[skill.Name] = struct{}{}
		if skill.Ownership != OwnershipNative && skill.Ownership != OwnershipImported {
			return fmt.Errorf("skill %q has invalid ownership %q", skill.Name, skill.Ownership)
		}
		if skill.Ownership == OwnershipImported {
			if skill.Source == nil || skill.BaselineHash == "" {
				return fmt.Errorf("imported skill %q requires source and baseline hash", skill.Name)
			}
			if !sha256Pattern.MatchString(skill.BaselineHash) {
				return fmt.Errorf("skill %q has an invalid SHA-256 baseline hash", skill.Name)
			}
			if err := skill.Source.Validate(); err != nil {
				return fmt.Errorf("skill %q: %w", skill.Name, err)
			}
		}
	}
	return nil
}

func (s Source) Validate() error {
	switch s.Kind {
	case SourceLocal:
		if s.SourceID == "" || s.PackagePath == "" {
			return fmt.Errorf("local source requires source_id and package_path")
		}
		if err := ValidateSkillName(s.SourceID); err != nil {
			return fmt.Errorf("invalid local source_id: %w", err)
		}
		if err := validateRelativeSourcePath(s.PackagePath); err != nil {
			return fmt.Errorf("invalid local package_path: %w", err)
		}
	case SourceGit:
		if s.URL == "" || s.Revision == "" || s.Subpath == "" {
			return fmt.Errorf("git source requires url, revision, and subpath")
		}
		if s.RefKind != RefBranch && s.RefKind != RefTag && s.RefKind != RefCommit {
			return fmt.Errorf("git source has invalid ref kind %q", s.RefKind)
		}
		if err := validateRelativeSourcePath(s.Subpath); err != nil {
			return fmt.Errorf("invalid git subpath: %w", err)
		}
	default:
		return fmt.Errorf("invalid source kind %q", s.Kind)
	}
	return nil
}

func validateRelativeSourcePath(value string) error {
	if value == "" || strings.HasPrefix(value, "/") || strings.Contains(value, `\`) {
		return fmt.Errorf("path must be a non-empty portable relative path")
	}
	clean := path.Clean(value)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("path cannot escape its source root")
	}
	return nil
}

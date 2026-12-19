package packagefs

import (
	"bytes"
	"fmt"
	"path"
	"strings"
)

// ValidateImport adds privacy checks at the import boundary. Ordinary ledger
// inspection remains possible even after a user adds a sensitive local file.
// The checks recognize filenames and private-key headers, not arbitrary secrets.
func ValidateImport(root string) error {
	if err := validateRoot(root); err != nil {
		return err
	}
	entries, err := collect(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if sensitiveName(entry.Path) || (entry.Type == 'f' && containsPrivateKey(entry.Data)) {
			return fmt.Errorf("package contains potentially sensitive file %q; move it outside the package before importing", entry.Path)
		}
	}
	return nil
}

func sensitiveName(value string) bool {
	for _, part := range strings.Split(strings.ToLower(value), "/") {
		switch part {
		case ".ssh", ".aws", "credentials", "secrets":
			return true
		}
	}
	name := strings.ToLower(path.Base(value))
	if name == ".env" || strings.HasPrefix(name, ".env.") {
		return name != ".env.example" && name != ".env.sample" && name != ".env.template"
	}
	switch name {
	case "credentials.json", "credentials.yaml", "credentials.yml", "secrets.json", "secrets.yaml", "secrets.yml",
		"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", ".netrc", ".npmrc", ".pypirc", ".envrc":
		return true
	}
	return strings.HasSuffix(name, ".key") || strings.HasSuffix(name, ".p12") || strings.HasSuffix(name, ".pfx")
}

func containsPrivateKey(data []byte) bool {
	for _, header := range []string{"-----BEGIN PRIVATE KEY-----", "-----BEGIN ENCRYPTED PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----", "-----BEGIN EC PRIVATE KEY-----", "-----BEGIN DSA PRIVATE KEY-----", "-----BEGIN OPENSSH PRIVATE KEY-----", "-----BEGIN PGP PRIVATE KEY BLOCK-----"} {
		if bytes.Contains(data, []byte(header)) {
			return true
		}
	}
	return false
}

// FilePaths shares the copy filter and symlink checks so import and
// update previews reflect what will actually be installed.
func FilePaths(root string) ([]string, error) {
	entries, err := collect(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if entry.Type != 'd' {
			paths = append(paths, entry.Path)
		}
	}
	return paths, nil
}

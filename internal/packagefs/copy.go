package packagefs

import (
	"fmt"
	"os"
	"path/filepath"
)

func Copy(source, destination string) error {
	if err := validateRoot(source); err != nil {
		return err
	}
	entries, err := collect(source)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	// Use the validated bytes so source edits cannot change what gets installed.
	// Install links last so writes never traverse a newly installed symlink.
	for _, entry := range entries {
		dst := filepath.Join(destination, filepath.FromSlash(entry.Path))
		switch entry.Type {
		case 'd':
			err = os.MkdirAll(dst, entry.Mode)
		case 'f':
			err = os.WriteFile(dst, entry.Data, entry.Mode)
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		for _, entry := range entries {
			if entry.Type == 'l' {
				err = os.Symlink(string(entry.Data), filepath.Join(destination, filepath.FromSlash(entry.Path)))
				if err != nil {
					break
				}
			}
		}
	}
	if err == nil {
		err = Validate(destination)
	}
	if err != nil {
		_ = os.RemoveAll(destination)
	}
	return err
}

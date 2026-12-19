package publish

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/skarchr/skill-ledger/internal/ledger"
)

// Rename preserves target folder names and updates links owned by this ledger.
func (s Service) Rename(ctx context.Context, service ledger.Service, oldName, newName string) error {
	return service.Rename(ctx, oldName, newName, func(oldPath, newPath string) (result error) {
		current, err := s.loadReceipt()
		if err != nil {
			return err
		}
		next := receipt{Version: current.Version, Links: append([]ownedLink(nil), current.Links...), Selections: cloneSelections(current.Selections)}
		changed := []ownedLink{}
		defer func() {
			if result != nil {
				for _, link := range changed {
					result = errors.Join(result, replaceRenameLink(link.Path, link.Target))
				}
			}
		}()
		for i, link := range next.Links {
			if link.Skill != oldName {
				continue
			}
			target, err := os.Readlink(link.Path)
			if errors.Is(err, os.ErrNotExist) {
				next.Links[i].Skill = newName
				next.Links[i].Target = newPath
				continue
			}
			if err != nil {
				return err
			}
			resolved := target
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(link.Path), resolved)
			}
			if filepath.Clean(resolved) != filepath.Clean(oldPath) {
				return fmt.Errorf("managed link %s changed; cannot rename", link.Path)
			}
			link.Target = target
			if err := replaceRenameLink(link.Path, newPath); err != nil {
				return err
			}
			changed = append(changed, link)
			next.Links[i].Skill = newName
			next.Links[i].Target = newPath
		}
		if targets, ok := next.Selections[oldName]; ok {
			next.Selections[newName] = targets
			delete(next.Selections, oldName)
		}
		return s.saveReceipt(next)
	})
}

func replaceRenameLink(path, target string) error {
	// Stage beside the existing link so rename can replace it atomically,
	// without leaving adopters with a missing path between unlink and symlink.
	file, err := os.CreateTemp(filepath.Dir(path), ".skill-ledger-rename-")
	if err != nil {
		return err
	}
	temporary := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(temporary)
		return err
	}
	defer os.Remove(temporary)
	if err := os.Remove(temporary); err != nil {
		return err
	}
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

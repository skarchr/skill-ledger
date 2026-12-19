package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

var mirrorNamePattern = regexp.MustCompile(`^[0-9a-f]{64}\.git$`)

// Purge removes all cached mirrors, including those shared by several skills
// or ledgers. Imported ledger copies remain usable offline. Keep lock files:
// unlinking one would allow another process to lock a different inode.
func (m Manager) Purge(ctx context.Context) error {
	root := filepath.Join(m.CacheDir, "git")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !mirrorNamePattern.MatchString(entry.Name()) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		mirror := filepath.Join(root, entry.Name())
		unlock, err := lockMirror(ctx, mirror+".lock")
		if err != nil {
			return err
		}
		err = os.RemoveAll(mirror)
		unlock()
		if err != nil {
			return fmt.Errorf("purge Git mirror: %w", err)
		}
	}
	return nil
}

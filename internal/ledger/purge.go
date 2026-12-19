package ledger

import (
	"context"
	"os"
)

func (s Service) PurgeOverwriteBackups(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.withLock(func() error {
		if err := s.recoverLocked(); err != nil {
			return err
		}
		root, err := s.overwriteBackupLedgerRoot()
		if err != nil {
			return err
		}
		return os.RemoveAll(root)
	})
}

//go:build darwin || linux

package ledger

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func (s Service) withLock(fn func() error) error {
	key, err := s.ledgerKey()
	if err != nil {
		return err
	}
	lockDir := filepath.Join(s.StateDir, "locks")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(lockDir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("ledger is locked by another process: %w", err)
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return fn()
}

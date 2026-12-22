package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/vieitesss/recado/internal/addr"
)

// DeliveryHold holds the delivery locks of this state directory, so that no
// delivery is in progress or starts until it is released.
type DeliveryHold struct {
	store *Store
	held  map[string]*os.File // by agent id
}

// HoldDeliveries returns a DeliveryHold that holds nothing yet.
func (s *Store) HoldDeliveries() *DeliveryHold {
	return &DeliveryHold{store: s, held: map[string]*os.File{}}
}

// TryAll takes, without waiting, every mailbox's delivery lock that is not yet
// held, and reports whether it now holds them all.
func (h *DeliveryHold) TryAll() (bool, error) {
	entries, err := os.ReadDir(filepath.Join(h.store.root, "mail"))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		id := entry.Name()
		if _, ok := h.held[id]; ok || !entry.IsDir() || !addr.ValidID(id) {
			continue
		}
		path := filepath.Join(h.store.root, "mail", id, "delivery.lock")
		f, err := LockFile(path, os.O_RDWR|os.O_CREATE, syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		h.held[id] = f
	}
	return true, nil
}

// Release lets go of every lock held.
func (h *DeliveryHold) Release() {
	for id, f := range h.held {
		Unlock(f)
		delete(h.held, id)
	}
}

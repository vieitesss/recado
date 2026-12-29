package store

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Direction says which way a message went between this machine and a Peer.
type Direction string

const (
	Sent     Direction = "sent"
	Received Direction = "received"
)

const reachedDirName = "reached"

// reachedDir holds, for one Peer, an empty file per Direction whose
// modification time is when a message last went that way. Writing one takes no
// lock and syncs nothing, so it can't hold up a delivery.
func (s *Store) reachedDir(peerID string) (string, error) {
	if !validHeldName(peerID) {
		return "", fmt.Errorf("invalid peer id %q", peerID)
	}
	return filepath.Join(s.root, reachedDirName, peerID), nil
}

// NoteReached records that a message went d between here and the Peer at at.
func (s *Store) NoteReached(peerID string, d Direction, at time.Time) error {
	dir, err := s.reachedDir(peerID)
	if err != nil {
		return err
	}
	if err := ensureDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := ensureDir(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, string(d))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, FileMode)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, at, at)
}

// LastReached is when a message last went d between here and the Peer. ok is
// false when none did, or when that can't be read.
func (s *Store) LastReached(peerID string, d Direction) (at time.Time, ok bool) {
	dir, err := s.reachedDir(peerID)
	if err != nil {
		return time.Time{}, false
	}
	info, err := os.Stat(filepath.Join(dir, string(d)))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// ForgetReached removes the Peer's times.
func (s *Store) ForgetReached(peerID string) error {
	dir, err := s.reachedDir(peerID)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

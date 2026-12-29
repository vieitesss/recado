package store

import (
	"fmt"
	"path/filepath"
)

// CountHeld returns how many messages are held for a Peer. It lists the queue
// without opening any entry, so a damaged one counts until a reader sets it
// aside. It takes no lock and creates no folder.
func (s *Store) CountHeld(peerID string) (int, error) {
	if !validHeldName(peerID) {
		return 0, fmt.Errorf("invalid peer id %q", peerID)
	}
	names, err := s.heldEntryNames(filepath.Join(s.root, heldDirName, peerID))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range names {
		if _, _, ok := parseHeldEntryName(name); ok {
			n++
		}
	}
	return n, nil
}

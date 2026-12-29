package deliver

import "github.com/vieitesss/recado/internal/store"

// NoteReached records that a message just went d between here and the Peer.
// The time is only shown to the owner, so failing to write it says nothing.
func (s *Service) NoteReached(peerID string, d store.Direction) {
	_ = s.Store.NoteReached(peerID, d, s.nowTime())
}

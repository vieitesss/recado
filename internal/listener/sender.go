package listener

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/machine"
)

const (
	defaultRetryFirst = time.Second
	defaultRetryMax   = 30 * time.Second
	// wakeGap is how long between two polls means that this machine slept.
	wakeGap = 5 * time.Second
)

// sender sends held messages, to each Peer in order and to several side by
// side. Only Run's goroutine calls its methods.
type sender struct {
	service    *deliver.Service
	log        *logFile
	before     func() (func(), error)
	signal     func() string // changes with each session start and held send
	first, max time.Duration

	peers  map[string]*peerState // by permanent id
	done   chan sendDone
	ticked time.Time
}

type peerState struct {
	cancel      context.CancelFunc // set while a try is under way
	newest      string             // the newest message queued at the last try
	delay       time.Duration
	due         time.Time
	blocked     bool // by a wrong or unknown key
	signal      string
	peer        machine.Peer
	unreachable bool
}

type sendDone struct {
	id     string
	result deliver.HeldSend
	err    error
}

func (l Listener) newSender(log *logFile, before func() (func(), error)) *sender {
	service := *l.delivery
	service.Warn, service.Store.Warn = log, log
	first, longest := l.retryFirst, l.retryMax
	if first <= 0 {
		first = defaultRetryFirst
	}
	if longest <= 0 {
		longest = defaultRetryMax
	}
	return &sender{
		service: &service,
		log:     log,
		before:  before,
		signal:  func() string { data, _ := os.ReadFile(l.retryPath()); return string(data) },
		first:   first,
		max:     longest,
		peers:   map[string]*peerState{},
		done:    make(chan sendDone),
	}
}

// tick starts a try for each Peer in queued that is due. queued gives the newest
// message held for each.
func (s *sender) tick(peers []machine.Peer, queued map[string]string, now time.Time) {
	// Delays run on the wall clock, which goes on while a machine sleeps.
	now = now.Round(0)
	gap := now.Sub(s.ticked)
	woke := !s.ticked.IsZero() && (gap > wakeGap || gap < -time.Second)
	s.ticked = now
	for _, p := range peers {
		st := s.peers[p.ID]
		if st != nil && woke {
			st.delay, st.due = 0, time.Time{}
		}
		newest := queued[p.ID]
		if newest == "" {
			// Another process took what was left, unless it is being dropped.
			if st != nil && st.cancel == nil && !s.service.Store.HeldRemoval(p.ID) {
				s.reached(p, st)
				delete(s.peers, p.ID)
			}
			continue
		}
		if st == nil {
			st = &peerState{}
			s.peers[p.ID] = st
		}
		if st.cancel != nil {
			continue
		}
		arrived := newest != st.newest
		if st.blocked {
			if !arrived && st.peer == p && st.signal == s.signal() {
				continue
			}
			st.blocked, st.delay = false, 0
		} else if !arrived && now.Before(st.due) && st.due.Sub(now) <= s.max {
			// A longer wait than that means the clock was set back.
			continue
		}
		s.try(p, st, newest)
	}
}

func (s *sender) try(p machine.Peer, st *peerState, newest string) {
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel, st.newest, st.peer, st.signal = cancel, newest, p, s.signal()
	go func() {
		defer cancel()
		result, err := s.service.SendHeld(ctx, p, s.before)
		s.done <- sendDone{id: p.ID, result: result, err: err}
	}()
}

// finish takes in what a try came to.
func (s *sender) finish(d sendDone, now time.Time) {
	st := s.peers[d.id]
	if st == nil {
		return
	}
	st.cancel = nil
	if d.result.Busy {
		st.newest = "" // look again at the next poll
		return
	}
	if d.result.Sent > 0 {
		st.delay = 0
		s.reached(st.peer, st)
	}
	var failure string
	switch {
	case d.result.Failed != nil:
		failure = fmt.Sprintf("cannot reach machine %q: %v", st.peer.Name, d.result.Failed.Err)
		st.blocked = d.result.Failed.KeyFailure
	case d.err != nil:
		failure = fmt.Sprintf("cannot send to machine %q: %v", st.peer.Name, d.err)
	default:
		st.delay, st.due = 0, time.Time{}
		return
	}
	if !st.unreachable {
		st.unreachable = true
		s.log.line("%s", failure)
	}
	st.delay = min(max(2*st.delay, s.first), s.max)
	st.due = now.Round(0).Add(st.delay)
}

func (s *sender) reached(p machine.Peer, st *peerState) {
	if st.unreachable {
		st.unreachable = false
		s.log.line("reached machine %q again", p.Name)
	}
}

// stop gives up the tries under way and waits for them to end.
func (s *sender) stop(now time.Time) {
	under := 0
	for _, st := range s.peers {
		if st.cancel != nil {
			st.cancel()
			under++
		}
	}
	for range under {
		s.finish(<-s.done, now)
	}
}

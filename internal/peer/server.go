package peer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/deliver"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
	"github.com/vieitesss/recado/internal/store"
)

// Server receives messages from pinned Peers over mutual TLS. Pinned Peers are
// read again for each request, so pinning or removing one needs no restart.
type Server struct {
	Service  *deliver.Service
	Machines *machine.Registry
	Key      *Key
	Log      io.Writer
	// BeforeStore, when set, is called just before a request may store or
	// deliver a message. The release it returns is called after the answer has
	// been flushed, so a listener can mark the process busy for that span only.
	BeforeStore func() (release func(), err error)
	// HeaderTimeout bounds how long a Peer may take to send request headers.
	// Zero uses defaultHeaderTimeout.
	HeaderTimeout time.Duration
	// BodyTimeout bounds how long a Peer may take to send a request body.
	// Zero uses defaultBodyTimeout.
	BodyTimeout time.Duration

	logMu sync.Mutex
}

// HTTPServer returns an HTTP server that serves s with mutual TLS and the
// server's read timeouts.
func (s *Server) HTTPServer() *http.Server {
	header := s.HeaderTimeout
	if header <= 0 {
		header = defaultHeaderTimeout
	}
	body := s.BodyTimeout
	if body <= 0 {
		body = defaultBodyTimeout
	}
	return &http.Server{
		Handler:           s,
		TLSConfig:         s.TLSConfig(),
		ReadHeaderTimeout: header,
		ReadTimeout:       header + body,
	}
}

// TLSConfig returns the server's TLS 1.3-only configuration. Each new
// connection checks the client certificate fingerprint against the Peers pinned
// now.
func (s *Server) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{s.Key.Certificate()},
		ClientAuth:             tls.RequireAnyClientCert,
		SessionTicketsDisabled: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("peer presented no certificate")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("peer certificate: %w", err)
			}
			fp, err := Fingerprint(cert)
			if err != nil {
				return err
			}
			peers, err := s.Machines.ListPeers()
			if err != nil {
				return fmt.Errorf("read pinned peers: %w", err)
			}
			for _, p := range peers {
				if p.Key == fp {
					return nil
				}
			}
			return fmt.Errorf("%w: certificate fingerprint %s is not pinned", ErrKey, fp)
		},
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != messagePath {
		writeStatus(w, http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		writeStatus(w, http.StatusMethodNotAllowed)
		return
	}
	peerInfo, err := s.peerForRequest(r)
	if err != nil {
		if errors.Is(err, errNotPinned) {
			s.logf("refused %s: certificate is not pinned\n", refusedSender)
			w.Header().Set("Connection", "close")
			writeStatus(w, http.StatusForbidden)
			return
		}
		writeStatus(w, http.StatusServiceUnavailable)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxEnvelopeBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.refuse(w, http.StatusRequestEntityTooLarge, refusedTooLarge,
				fmt.Sprintf("message is over the %d byte limit", MaxEnvelopeBytes),
				peerInfo, "", "", "", true)
			return
		}
		writeStatus(w, http.StatusServiceUnavailable)
		return
	}
	env, err := envelope.Decode(body)
	if err != nil {
		s.refuse(w, http.StatusUnprocessableEntity, refusedInvalid, err.Error(), peerInfo, "", "", "", true)
		return
	}
	fromAgent, toAgent := env.From.Agent, env.To.Agent
	if !env.From.Upstream || env.From.Machine != peerInfo.ID {
		s.logf("from mismatch: peer %q (%q) from %q to %q id %q\n",
			peerInfo.Name, peerInfo.ID, env.From.String(), env.To.String(), env.ID)
		s.noteReceived(peerInfo)
		writeRefusal(w, http.StatusForbidden, refusedSender, "from does not match the authenticated peer")
		return
	}
	env.From = addr.Local(fromAgent)
	selfID, err := s.Machines.SelfID()
	if err != nil {
		writeStatus(w, http.StatusServiceUnavailable)
		return
	}
	release, err := s.beforeStore()
	if err != nil {
		writeAnswer(w, http.StatusServiceUnavailable, "text/plain; charset=utf-8", []byte("peer listener busy\n"))
		return
	}
	defer func() {
		_ = http.NewResponseController(w).Flush()
		release()
	}()
	ctx := r.Context()
	route := deliver.Route{
		AcceptedUpstream: []string{selfID},
		AlreadyDealt: func(id string) (string, error) {
			return messageHolder(ctx, s.Service.Store, id)
		},
		Context: ctx,
	}
	ans := s.Service.Accept(env, peerInfo.Name, route)
	switch ans.Outcome {
	case deliver.Accepted:
		s.ack(w, peerInfo, env.ID)
	case deliver.AlreadyHad:
		from, err := storedSender(ctx, s.Service.Store, ans.File, env.ID)
		if err != nil {
			writeStatus(w, http.StatusServiceUnavailable)
			return
		}
		if !samePeerSender(from, peerInfo) {
			s.refuse(w, http.StatusUnprocessableEntity, refusedInvalid,
				"message id is already used by another message",
				peerInfo, fromAgent, toAgent, env.ID, true)
			return
		}
		if err := syncStored(s.Service.Store, ans.File); err != nil {
			writeStatus(w, http.StatusServiceUnavailable)
			return
		}
		s.ack(w, peerInfo, env.ID)
	case deliver.Refused, deliver.TryLater:
		if ans.Stored && ans.Agent != "" {
			if err := syncStored(s.Service.Store, s.Service.Store.MailboxPath(ans.Agent)); err != nil {
				writeStatus(w, http.StatusServiceUnavailable)
				return
			}
			s.ack(w, peerInfo, env.ID)
			return
		}
		if ans.Outcome == deliver.Refused {
			status, code := refusalFor(ans.Refusal)
			s.refuse(w, status, code, ans.Reason, peerInfo, fromAgent, toAgent, env.ID, true)
		} else {
			writeStatus(w, http.StatusServiceUnavailable)
		}
	default:
		writeStatus(w, http.StatusServiceUnavailable)
	}
}

func (s *Server) beforeStore() (func(), error) {
	if s.BeforeStore == nil {
		return func() {}, nil
	}
	release, err := s.BeforeStore()
	if err != nil {
		return nil, err
	}
	if release == nil {
		return func() {}, nil
	}
	return release, nil
}

var errNotPinned = errors.New("peer certificate is not pinned")

func (s *Server) peerForRequest(r *http.Request) (machine.Peer, error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return machine.Peer{}, errNotPinned
	}
	fp, err := Fingerprint(r.TLS.PeerCertificates[0])
	if err != nil {
		return machine.Peer{}, errNotPinned
	}
	peers, err := s.Machines.ListPeers()
	if err != nil {
		return machine.Peer{}, err
	}
	for _, p := range peers {
		if p.Key == fp {
			return p, nil
		}
	}
	return machine.Peer{}, errNotPinned
}

func refusalFor(refusal deliver.Refusal) (int, string) {
	switch refusal {
	case deliver.RefusedRecipient:
		return http.StatusUnprocessableEntity, refusedRecipient
	case deliver.RefusedAttachment:
		return http.StatusUnprocessableEntity, refusedInvalid
	case deliver.RefusedRoute:
		return http.StatusUnprocessableEntity, refusedInvalid
	default:
		return http.StatusUnprocessableEntity, refusedInvalid
	}
}

// messageHolder returns the file that already holds id in any mailbox, or ""
// when none does. It runs before the recipient is resolved and never waits on
// an unrelated locked mailbox.
func messageHolder(ctx context.Context, st *store.Store, id string) (string, error) {
	ids, locked, err := st.MessageIDsWithLocked(func(error) {})
	if err != nil {
		return "", err
	}
	if file := ids[id]; file != "" {
		return file, nil
	}
	for _, mailbox := range locked {
		if _, _, err := st.MailboxIDsContext(ctx, mailbox, id, ids, nil); err != nil {
			return "", err
		}
		if file := ids[id]; file != "" {
			return file, nil
		}
	}
	return "", nil
}

func samePeerSender(from addr.Address, p machine.Peer) bool {
	if from.Upstream {
		return from.Machine == p.ID
	}
	return from.Machine == p.Name
}

func storedSender(ctx context.Context, st *store.Store, file, id string) (addr.Address, error) {
	if file == "" {
		return addr.Address{}, fmt.Errorf("stored file for message %s is unknown", id)
	}
	agent := filepath.Base(filepath.Dir(file))
	from, found, err := st.MailboxSenderContext(ctx, agent, id)
	if err != nil {
		return addr.Address{}, err
	}
	if !found {
		return addr.Address{}, fmt.Errorf("message %s is not in %s", id, file)
	}
	return from, nil
}

func syncStored(st *store.Store, file string) error {
	if file == "" {
		return nil
	}
	err := st.SyncStored(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Server) refuse(w http.ResponseWriter, status int, code, reason string, p machine.Peer, fromAgent, toAgent, id string, log bool) {
	if log {
		s.logf("refused %s: peer %q (%q) agent %q to %q id %q\n",
			code, p.Name, p.ID, fromAgent, toAgent, id)
	}
	s.noteReceived(p)
	writeRefusal(w, status, code, reason)
}

// ack answers that the message p sent is stored.
func (s *Server) ack(w http.ResponseWriter, p machine.Peer, id string) {
	s.noteReceived(p)
	writeJSON(w, http.StatusOK, ackResponse{ID: id})
}

// noteReceived records that a message from p is about to be answered for good,
// stored or refused. It comes before the answer, so that the time is there once
// the sender has it.
func (s *Server) noteReceived(p machine.Peer) {
	s.Service.NoteReached(p.ID, store.Received)
}

func (s *Server) logf(format string, args ...any) {
	if s.Log == nil {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	fmt.Fprintf(s.Log, format, args...)
}

func writeRefusal(w http.ResponseWriter, status int, code, reason string) {
	writeJSON(w, status, refusalResponse{Refused: code, Reason: reason})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeStatus(w, http.StatusInternalServerError)
		return
	}
	writeAnswer(w, status, "application/json", data)
}

// writeStatus answers with a status and no body.
func writeStatus(w http.ResponseWriter, status int) {
	writeAnswer(w, status, "", nil)
}

// writeAnswer writes the whole answer. Its length is given, so that a flush
// sends all of it: the handler may be stopped before it returns.
func writeAnswer(w http.ResponseWriter, status int, contentType string, body []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

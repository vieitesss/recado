package peer

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vieitesss/recado/internal/addr"
	"github.com/vieitesss/recado/internal/envelope"
	"github.com/vieitesss/recado/internal/machine"
)

// Outcome is what sending one envelope to a Peer came to.
type Outcome int

const (
	Stored Outcome = iota
	Refused
	TryAgain
)

// Result is what Client.Send came to. Code and Reason are set for Refused; Err
// is the cause for TryAgain. Ambiguous says the Peer may have stored the
// message: the connection broke after the request was sent, the Peer answered
// 200 without this message's id, or the Peer answered 503 after accepting it.
type Result struct {
	Outcome   Outcome
	Code      string
	Reason    string
	Err       error
	Ambiguous bool
}

// Client sends envelopes to one pinned Peer over mutual TLS.
type Client struct {
	Key    *Key
	SelfID string
	Log    io.Writer
	// DialTimeout bounds opening the connection. Zero uses 10 seconds.
	DialTimeout time.Duration
	// RequestTimeout bounds the whole send, including one retry. Zero uses 60
	// seconds.
	RequestTimeout time.Duration

	logMu sync.Mutex
}

const (
	maxResponseBytes      = 1 << 20
	defaultDialTimeout    = 10 * time.Second
	defaultRequestTimeout = 60 * time.Second
)

// Send hands env to p and reports whether it is stored, finally refused, or
// should be tried again. The caller's context limits the whole request. When a
// sent request gets no matching answer or the Peer answers 503, it retries once
// with the same id and marks a final result Ambiguous: the Peer drops a repeat.
// A refused retry stays Ambiguous too, because the first attempt may have
// stored the message.
func (c *Client) Send(ctx context.Context, p machine.Peer, env envelope.Envelope) Result {
	timeout := c.RequestTimeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := c.attempt(ctx, p, env)
	if res.Outcome != TryAgain || !res.Ambiguous || ctx.Err() != nil {
		return res
	}
	retry := c.attempt(ctx, p, env)
	if retry.Outcome == Stored {
		return retry
	}
	if retry.Outcome == Refused {
		reason := retry.Reason
		if retry.Code != "" {
			if reason == "" {
				reason = retry.Code
			} else {
				reason = retry.Code + ": " + reason
			}
		}
		retry = Result{Outcome: TryAgain, Err: fmt.Errorf("peer %q refused message: %s", p.Name, reason)}
	}
	retry.Ambiguous = true
	if retry.Err == nil {
		retry.Err = res.Err
	} else if res.Err != nil {
		retry.Err = fmt.Errorf("%w (after %v)", retry.Err, res.Err)
	}
	return retry
}

func (c *Client) attempt(ctx context.Context, p machine.Peer, env envelope.Envelope) Result {
	wire := wireEnvelope(env, c.SelfID, p.ID)
	body, err := json.Marshal(wire)
	if err != nil {
		return Result{Outcome: TryAgain, Err: fmt.Errorf("encode envelope: %w", err)}
	}
	if len(body) > MaxEnvelopeBytes {
		c.refused(p, env, refusedTooLarge)
		return Result{
			Outcome: Refused,
			Code:    refusedTooLarge,
			Reason:  fmt.Sprintf("message is over the %d byte limit", MaxEnvelopeBytes),
		}
	}
	if c.Key == nil {
		return Result{Outcome: TryAgain, Err: errors.New("client has no key")}
	}
	tlsConfig, err := c.tlsConfig(p)
	if err != nil {
		return Result{Outcome: TryAgain, Err: err}
	}
	dialTimeout := c.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}
	var dialer net.Dialer
	dialer.Timeout = dialTimeout
	var recorder atomic.Pointer[errorRecorder]
	tr := &http.Transport{
		ForceAttemptHTTP2:     false,
		ExpectContinueTimeout: time.Second,
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			tlsConn, err := dialTLS(ctx, &dialer, tlsConfig, network, address)
			if err != nil {
				return nil, err
			}
			rec := &errorRecorder{Conn: tlsConn}
			recorder.Store(rec)
			return rec, nil
		},
	}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var wrote atomic.Bool
	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				wrote.Store(true)
			}
		},
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, "https://"+p.Address+messagePath, bytes.NewReader(body))
	if err != nil {
		return Result{Outcome: TryAgain, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Expect", "100-continue")
	resp, err := httpClient.Do(req)
	if err != nil {
		var readErr error
		if rec := recorder.Load(); rec != nil {
			readErr = rec.readError()
		}
		err = postError(err, readErr)
		if errors.Is(err, ErrKey) {
			return Result{Outcome: TryAgain, Err: fmt.Errorf("post to peer %q: %w", p.Name, err)}
		}
		return Result{Outcome: TryAgain, Ambiguous: wrote.Load(), Err: fmt.Errorf("post to peer %q: %w", p.Name, err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		ambiguous := resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusServiceUnavailable
		return Result{Outcome: TryAgain, Ambiguous: ambiguous, Err: fmt.Errorf("read answer from peer %q: %w", p.Name, err)}
	}
	if resp.StatusCode == http.StatusOK {
		var ack ackResponse
		if json.Unmarshal(data, &ack) == nil && ack.ID == env.ID {
			return Result{Outcome: Stored}
		}
		return Result{Outcome: TryAgain, Ambiguous: true, Err: fmt.Errorf("peer %q answered 200 without the message id", p.Name)}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		var refusal refusalResponse
		if json.Unmarshal(data, &refusal) == nil && refusal.Refused != "" {
			c.refused(p, env, refusal.Refused)
			return Result{Outcome: Refused, Code: refusal.Refused, Reason: refusal.Reason}
		}
	}
	if resp.StatusCode == http.StatusForbidden {
		return Result{Outcome: TryAgain, Err: fmt.Errorf("%w: peer %q refused the connection without a refusal code", ErrKey, p.Name)}
	}
	if resp.StatusCode == http.StatusServiceUnavailable {
		return Result{Outcome: TryAgain, Ambiguous: true, Err: fmt.Errorf("peer %q answered %s", p.Name, resp.Status)}
	}
	return Result{Outcome: TryAgain, Err: fmt.Errorf("peer %q answered %s", p.Name, resp.Status)}
}

// dialTLS connects to address and completes the TLS handshake. Its error is an
// ErrKey or an ErrUnreachable.
func dialTLS(ctx context.Context, dialer *net.Dialer, cfg *tls.Config, network, address string) (*tls.Conn, error) {
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnreachable, ctx.Err())
		}
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	tlsConn := tls.Client(conn, cfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		if isKeyFailure(err) {
			return nil, fmt.Errorf("%w: %w", ErrKey, err)
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnreachable, ctx.Err())
		}
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return tlsConn, nil
}

func wireEnvelope(env envelope.Envelope, selfID, peerID string) envelope.Envelope {
	wire := env
	wire.From = addr.Address{Machine: selfID, Agent: env.From.Agent, Upstream: true}
	wire.To = addr.Address{Machine: peerID, Agent: env.To.Agent, Upstream: true}
	return wire
}

func (c *Client) tlsConfig(p machine.Peer) (*tls.Config, error) {
	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		Certificates:       []tls.Certificate{c.Key.Certificate()},
		InsecureSkipVerify: true, // verified by fingerprint below, and nothing else
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("%w: peer presented no certificate", ErrKey)
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("%w: %v", ErrKey, err)
			}
			fp, err := Fingerprint(cert)
			if err != nil {
				return fmt.Errorf("%w: %v", ErrKey, err)
			}
			if fp != p.Key {
				return fmt.Errorf("%w: peer %q key %s is not the pinned %s", ErrKey, p.Name, fp, p.Key)
			}
			return nil
		},
	}, nil
}

func postError(err, readErr error) error {
	if !isKeyFailure(err) && isKeyFailure(readErr) {
		// The HTTP transport can close the connection and report its own
		// closed-connection error before handing the TLS alert the read loop
		// already saw to the caller, as a busy machine loses the race.
		err = readErr
	}
	if isKeyFailure(err) {
		// A certificate rejection happens before the Peer reads the HTTP
		// request, even when TLS 1.3 already let the client write it.
		return fmt.Errorf("%w: %w", ErrKey, err)
	}
	if !errors.Is(err, ErrUnreachable) {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return err
}

// errorRecorder remembers the first error its TLS connection returned from a
// read. The HTTP transport may close the connection and report its own error
// before handing the TLS alert the read loop saw to the caller.
type errorRecorder struct {
	net.Conn
	mu      sync.Mutex
	readErr error
}

func (c *errorRecorder) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		c.mu.Lock()
		if c.readErr == nil {
			c.readErr = err
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *errorRecorder) readError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readErr
}

func isKeyFailure(err error) bool {
	return errors.Is(err, ErrKey) || isCertAlert(err)
}

// isCertAlert recognizes a TLS alert about a certificate. Go reports a
// received alert as a *net.OpError with Op "remote error" and an unexported
// alert value, so after matching that type this checks its known certificate
// alert names; where Go exposes tls.AlertError, its numeric code is used.
func isCertAlert(err error) bool {
	pending := []error{err}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		if current == nil {
			continue
		}
		if opErr, ok := current.(*net.OpError); ok && opErr.Op == "remote error" && opErr.Err != nil {
			if isCertAlertName(opErr.Err.Error()) {
				return true
			}
		}
		if alert, ok := current.(tls.AlertError); ok {
			switch uint8(alert) {
			case 42, 43, 44, 45, 46, 48, 111, 113, 114, 116:
				return true
			}
		}
		switch e := current.(type) {
		case interface{ Unwrap() error }:
			pending = append(pending, e.Unwrap())
		case interface{ Unwrap() []error }:
			pending = append(pending, e.Unwrap()...)
		}
	}
	return false
}

func isCertAlertName(name string) bool {
	switch name {
	case "tls: bad certificate",
		"tls: unsupported certificate",
		"tls: revoked certificate",
		"tls: expired certificate",
		"tls: unknown certificate",
		"tls: unknown certificate authority",
		"tls: certificate unobtainable",
		"tls: bad certificate status response",
		"tls: bad certificate hash value",
		"tls: certificate required":
		return true
	}
	return false
}

func (c *Client) refused(p machine.Peer, env envelope.Envelope, code string) {
	if c.Log == nil {
		return
	}
	c.logMu.Lock()
	defer c.logMu.Unlock()
	fmt.Fprintf(c.Log, "refused %s: peer %q (%q) agent %q to %q id %q\n",
		code, p.Name, p.ID, env.From.Agent, env.To.Agent, env.ID)
}

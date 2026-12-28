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
	"strings"
	"sync"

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
// is the cause for TryAgain.
type Result struct {
	Outcome Outcome
	Code    string
	Reason  string
	Err     error
}

// Client sends envelopes to one pinned Peer over mutual TLS.
type Client struct {
	Key    *Key
	SelfID string
	Log    io.Writer

	logMu sync.Mutex
}

const maxResponseBytes = 1 << 20

// Send hands env to p and reports whether it is stored, finally refused, or
// should be tried again. The caller's context limits the whole request.
func (c *Client) Send(ctx context.Context, p machine.Peer, env envelope.Envelope) Result {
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
	var dialer net.Dialer
	tr := &http.Transport{
		ForceAttemptHTTP2: false,
		DialTLSContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("%w: %v", ErrUnreachable, err)
			}
			tlsConn := tls.Client(conn, tlsConfig)
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, fmt.Errorf("%w: %v", ErrKey, err)
			}
			return tlsConn, nil
		},
	}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+p.Address+messagePath, bytes.NewReader(body))
	if err != nil {
		return Result{Outcome: TryAgain, Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		if isTLSFailure(err) {
			err = fmt.Errorf("%w: %w", ErrKey, err)
		}
		return Result{Outcome: TryAgain, Err: fmt.Errorf("post to peer %q: %w", p.Name, err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return Result{Outcome: TryAgain, Err: fmt.Errorf("read answer from peer %q: %w", p.Name, err)}
	}
	if resp.StatusCode == http.StatusOK {
		var ack ackResponse
		if json.Unmarshal(data, &ack) == nil && ack.ID == env.ID {
			return Result{Outcome: Stored}
		}
		return Result{Outcome: TryAgain, Err: fmt.Errorf("peer %q answered 200 without the message id", p.Name)}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		var refusal refusalResponse
		if json.Unmarshal(data, &refusal) == nil && refusal.Refused != "" {
			c.refused(p, env, refusal.Refused)
			return Result{Outcome: Refused, Code: refusal.Refused, Reason: refusal.Reason}
		}
	}
	return Result{Outcome: TryAgain, Err: fmt.Errorf("peer %q answered %s", p.Name, resp.Status)}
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

// isTLSFailure recognizes a TLS alert or error that surfaced after the
// client-side handshake returned, such as a server rejecting the client
// certificate in TLS 1.3.
func isTLSFailure(err error) bool {
	if errors.Is(err, ErrKey) || errors.Is(err, ErrUnreachable) {
		return errors.Is(err, ErrKey)
	}
	return strings.Contains(err.Error(), "tls:")
}

func (c *Client) refused(p machine.Peer, env envelope.Envelope, code string) {
	if c.Log == nil {
		return
	}
	c.logMu.Lock()
	defer c.logMu.Unlock()
	fmt.Fprintf(c.Log, "refused %s: peer %s (%s) agent %s to %s id %s\n",
		code, p.Name, p.ID, env.From.Agent, env.To.Agent, env.ID)
}

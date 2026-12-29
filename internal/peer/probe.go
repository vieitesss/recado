package peer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/machine"
)

// maxProbeReplyBytes is far more than a listener's answer to Probe takes.
const maxProbeReplyBytes = 64 << 10

// LoadExisting returns the Key beside machinesPath without generating one. It is
// os.ErrNotExist when there is none.
func LoadExisting(machinesPath string) (*Key, error) {
	return readExisting(atomicfile.FollowLinks(KeyPath(machinesPath)))
}

// Probe connects to p and reports whether each side accepts the other's key,
// within timeout. It sends no message and the listener stores nothing.
//
// In TLS 1.3 the handshake is over for the client before the listener has
// checked the client's certificate, so Probe asks for a path the listener does
// not serve: any answer means the key was accepted.
func (c *Client) Probe(ctx context.Context, p machine.Peer, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cfg, err := c.tlsConfig(p)
	if err != nil {
		return err
	}
	conn, err := dialTLS(ctx, &net.Dialer{}, cfg, "tcp", p.Address)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	// A listener that rejected the key may already have closed: what it said
	// is still there to read.
	_, writeErr := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", p.Address)
	// Closing the body reads what is left of it, so the limit covers it too.
	reply := &io.LimitedReader{R: conn, N: maxProbeReplyBytes}
	resp, err := http.ReadResponse(bufio.NewReader(reply), nil)
	if err == nil {
		if err = resp.Body.Close(); err == nil {
			return nil
		}
	}
	if reply.N <= 0 {
		return fmt.Errorf("%w: its reply is over %d bytes", ErrUnreachable, maxProbeReplyBytes)
	}
	if isKeyFailure(err) || isKeyFailure(writeErr) {
		return fmt.Errorf("%w: %w", ErrKey, errors.Join(err, writeErr))
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		err = context.DeadlineExceeded
	}
	return fmt.Errorf("%w: %w", ErrUnreachable, err)
}

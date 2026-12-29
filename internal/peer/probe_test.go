package peer

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vieitesss/recado/internal/machine"
)

func TestProbeStopsReadingAnEndlessReply(t *testing.T) {
	for _, tc := range []struct{ name, start, then string }{
		{"header", "HTTP/1.1 200 OK\r\n", "X-Pad: " + strings.Repeat("a", 4096) + "\r\n"},
		{"body", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", "1000\r\n" + strings.Repeat("a", 4096) + "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			here, err := Load(filepath.Join(dir, "here", "machines.toml"))
			if err != nil {
				t.Fatal(err)
			}
			there, err := Load(filepath.Join(dir, "there", "machines.toml"))
			if err != nil {
				t.Fatal(err)
			}
			ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{there.Certificate()},
				ClientAuth:   tls.RequireAnyClientCert,
			})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, err := ln.Accept()
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				if _, err := c.Read(make([]byte, 1024)); err != nil {
					return
				}
				_, err = c.Write([]byte(tc.start))
				for err == nil {
					_, err = c.Write([]byte(tc.then))
				}
			}()
			t.Cleanup(func() {
				_ = ln.Close()
				<-done
			})

			err = (&Client{Key: here}).Probe(context.Background(), machine.Peer{
				Name: "there", ID: "there1111", Address: ln.Addr().String(), Key: there.Fingerprint(),
			}, 2*time.Second)
			// Running into the time limit instead means the reply was read
			// for as long as it came.
			if !errors.Is(err, ErrUnreachable) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrKey) {
				t.Fatalf("Probe = %v, want the general failure", err)
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				t.Fatalf("Probe = %v, want no timeout", err)
			}
		})
	}
}

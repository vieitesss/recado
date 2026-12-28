// Package peer holds this machine's keypair for direct Peer delivery.
package peer

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vieitesss/recado/internal/atomicfile"
	"github.com/vieitesss/recado/internal/store"
)

const (
	// KeyFileName is the key file kept beside machines.toml.
	KeyFileName = "peer.key"
	// KeyMode is the exact mode of the key file.
	KeyMode = 0o600
	// FingerprintPrefix starts every fingerprint.
	FingerprintPrefix = "sha256:"
)

// Key is this machine's self-signed Ed25519 identity.
type Key struct {
	cert        tls.Certificate
	fingerprint string
}

// String keeps the private key out of logs and error output.
func (k Key) String() string { return "peer key " + k.fingerprint }

// GoString keeps the private key out of logs and error output.
func (k Key) GoString() string { return k.String() }

// KeyPath returns the peer.key path beside machinesPath.
func KeyPath(machinesPath string) string {
	return filepath.Join(filepath.Dir(machinesPath), KeyFileName)
}

// Load returns the Key beside machinesPath, generating it on first use. Two
// processes starting at once get the same key.
func Load(machinesPath string) (*Key, error) {
	keyPath := KeyPath(machinesPath)
	path := atomicfile.FollowLinks(keyPath)
	if k, err := readExisting(path); err == nil {
		return k, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(atomicfile.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	lock, err := store.LockFile(path+".lock", os.O_RDWR|os.O_CREATE, syscall.LOCK_EX)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	defer store.Unlock(lock)
	if k, err := readExisting(path); err == nil {
		return k, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	data, err := generate()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	if err := atomicfile.Write(path, data, KeyMode); err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath, err)
	}
	return readExisting(path)
}

func readExisting(path string) (*Key, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%s: peer key is readable by group or others (mode %04o); remove that access, want %04o", path, perm, KeyMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return parseKey(path, data)
}

func generate() ([]byte, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func parseKey(path string, data []byte) (*Key, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s: not a PEM PKCS#8 private key", path)
	}
	if strings.TrimSpace(string(rest)) != "" {
		return nil, fmt.Errorf("%s: unexpected data after the private key", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid PKCS#8 private key: %w", path, err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%s: private key is not Ed25519", path)
	}
	return buildKey(path, priv)
}

func buildKey(path string, priv ed25519.PrivateKey) (*Key, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%s: invalid Ed25519 private key", path)
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("%s: invalid Ed25519 private key", path)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "recado peer"},
		NotBefore:             time.Unix(0, 0).UTC(),
		NotAfter:              time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, fmt.Errorf("%s: build certificate: %w", path, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("%s: parse certificate: %w", path, err)
	}
	fp, err := Fingerprint(leaf)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &Key{
		cert: tls.Certificate{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
			Leaf:        leaf,
		},
		fingerprint: fp,
	}, nil
}

// Certificate returns the TLS certificate built from the key.
func (k *Key) Certificate() tls.Certificate { return k.cert }

// Fingerprint returns the key's fingerprint, independent of certificate dates.
func (k *Key) Fingerprint() string { return k.fingerprint }

// Fingerprint is "sha256:" plus the lowercase hex SHA-256 of cert's
// SubjectPublicKeyInfo.
func Fingerprint(cert *x509.Certificate) (string, error) {
	if cert == nil || len(cert.RawSubjectPublicKeyInfo) == 0 {
		return "", fmt.Errorf("certificate has no SubjectPublicKeyInfo")
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return FingerprintPrefix + hex.EncodeToString(sum[:]), nil
}

package peer

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func noUmask(t *testing.T) {
	t.Helper()
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
}

func wantMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s has mode %v, want %v", path, got, want)
	}
}

func TestLoadCreatesTheKeyOnce(t *testing.T) {
	noUmask(t)
	dir := t.TempDir()
	machines := filepath.Join(dir, "recado", "machines.toml")
	k, err := Load(machines)
	if err != nil {
		t.Fatal(err)
	}
	path := KeyPath(machines)
	if path != filepath.Join(dir, "recado", "peer.key") {
		t.Errorf("KeyPath = %q, want peer.key beside machines.toml", path)
	}
	wantMode(t, path, 0o600)
	wantMode(t, filepath.Dir(path), 0o700)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" || strings.TrimSpace(string(rest)) != "" {
		t.Fatalf("peer.key is not one PEM private key: %q", data)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("peer.key is not PKCS#8: %v", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		t.Fatalf("peer.key holds %T, want ed25519.PrivateKey", parsed)
	}

	cert := k.Certificate()
	if len(cert.Certificate) != 1 || cert.Leaf == nil {
		t.Fatalf("Certificate() = %+v, want one parsed certificate", cert)
	}
	gotPriv, ok := cert.PrivateKey.(ed25519.PrivateKey)
	if !ok || !gotPriv.Equal(priv) {
		t.Errorf("tls.Certificate private key does not match peer.key")
	}
	leaf := cert.Leaf
	if leaf.PublicKeyAlgorithm != x509.Ed25519 {
		t.Errorf("certificate algorithm = %v, want Ed25519", leaf.PublicKeyAlgorithm)
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
		t.Errorf("certificate is not self-signed: %v", err)
	}

	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	wantFP := "sha256:" + hex.EncodeToString(sum[:])
	if k.Fingerprint() != wantFP {
		t.Errorf("Fingerprint() = %q, want sha256 of SubjectPublicKeyInfo %q", k.Fingerprint(), wantFP)
	}
	if len(k.Fingerprint()) != len("sha256:")+64 || k.Fingerprint() != strings.ToLower(k.Fingerprint()) {
		t.Errorf("fingerprint %q is not lowercase sha256 hex", k.Fingerprint())
	}

	again, err := Load(machines)
	if err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint() != k.Fingerprint() {
		t.Errorf("second Load fingerprint = %q, want %q", again.Fingerprint(), k.Fingerprint())
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(data) {
		t.Error("second Load rewrote an existing key")
	}
}

func TestRegeneratingCertificateKeepsFingerprint(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certFor := func(serial int64, notBefore, notAfter time.Time) *x509.Certificate {
		t.Helper()
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: "test"},
			NotBefore:    notBefore,
			NotAfter:     notAfter,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return leaf
	}
	a := certFor(1, time.Unix(0, 0), time.Unix(100, 0))
	b := certFor(99, time.Unix(500, 0), time.Unix(1000, 0))
	fpA, err := Fingerprint(a)
	if err != nil {
		t.Fatal(err)
	}
	fpB, err := Fingerprint(b)
	if err != nil {
		t.Fatal(err)
	}
	if fpA != fpB {
		t.Errorf("fingerprint changed with certificate dates: %q != %q", fpA, fpB)
	}
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "other"},
		NotBefore:    time.Unix(0, 0),
		NotAfter:     time.Unix(100, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, otherTmpl, otherTmpl, otherPriv.Public(), otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	other, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	fpOther, err := Fingerprint(other)
	if err != nil {
		t.Fatal(err)
	}
	if fpOther == fpA {
		t.Errorf("different keys share fingerprint %q", fpA)
	}
}

func TestKeyFileReadableByOthersIsRefused(t *testing.T) {
	noUmask(t)
	dir := t.TempDir()
	machines := filepath.Join(dir, "recado", "machines.toml")
	if _, err := Load(machines); err != nil {
		t.Fatal(err)
	}
	path := KeyPath(machines)
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644, 0o666} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(machines); err == nil {
			t.Errorf("Load accepted a peer key with mode %04o", mode)
		} else if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "group or others") {
			t.Errorf("Load error = %q, want the path and a clear mode refusal", err)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(machines); err != nil {
		t.Errorf("Load refused a 0600 key: %v", err)
	}
}

func TestConcurrentFirstUseGivesOneKey(t *testing.T) {
	noUmask(t)
	dir := t.TempDir()
	machines := filepath.Join(dir, "recado", "machines.toml")
	const count = 32
	start := make(chan struct{})
	type result struct {
		fp  string
		err error
	}
	results := make(chan result, count)
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			k, err := Load(machines)
			if err != nil {
				results <- result{err: err}
				return
			}
			results <- result{fp: k.Fingerprint()}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	want := ""
	for r := range results {
		if r.err != nil {
			t.Fatalf("Load: %v", r.err)
		}
		if want == "" {
			want = r.fp
		} else if r.fp != want {
			t.Errorf("concurrent Load gave fingerprints %q and %q", want, r.fp)
		}
	}
	final, err := Load(machines)
	if err != nil {
		t.Fatal(err)
	}
	if final.Fingerprint() != want {
		t.Errorf("stored key fingerprint = %q, want %q", final.Fingerprint(), want)
	}
	wantMode(t, KeyPath(machines), 0o600)
}

func TestErrorsAndFormattingHideThePrivateKey(t *testing.T) {
	noUmask(t)
	dir := t.TempDir()
	machines := filepath.Join(dir, "recado", "machines.toml")
	k, err := Load(machines)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(KeyPath(machines))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("no PEM block")
	}
	secret := strings.TrimSpace(string(pem.EncodeToMemory(block)))
	secret = strings.Split(secret, "\n")[1]
	for _, got := range []string{k.String(), fmt.Sprintf("%v", k), fmt.Sprintf("%#v", k), fmt.Sprintf("%+v", k)} {
		if strings.Contains(got, secret) || strings.Contains(got, "PRIVATE KEY") {
			t.Errorf("formatting printed the private key: %q", got)
		}
	}

	const bogus = "SECRETPRIVATEKEYMATERIAL"
	badDir := t.TempDir()
	badMachines := filepath.Join(badDir, "recado", "machines.toml")
	if err := os.MkdirAll(filepath.Dir(badMachines), 0o700); err != nil {
		t.Fatal(err)
	}
	badPath := KeyPath(badMachines)
	if err := os.WriteFile(badPath, []byte(bogus), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(badMachines); err == nil {
		t.Fatal("Load accepted bogus key content")
	} else if strings.Contains(err.Error(), bogus) {
		t.Errorf("Load error echoed key content: %q", err)
	}
}

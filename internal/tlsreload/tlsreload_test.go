package tlsreload

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writePair writes cert<n>/key<n> files for a self-signed certificate with serial n.
func writePair(t *testing.T, dir, certName, keyName string, serial int64) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "t"}, DNSNames: []string{"t.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	must(t, os.WriteFile(filepath.Join(dir, certName), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, keyName), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPickHighestNumberNotLexical(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"fullchain2.pem", "fullchain10.pem", "privkey2.pem", "privkey10.pem"} {
		must(t, os.WriteFile(filepath.Join(d, n), nil, 0o600))
	}
	c, k, err := pick(filepath.Join(d, "fullchain*.pem"), filepath.Join(d, "privkey*.pem"))
	must(t, err)
	if filepath.Base(c) != "fullchain10.pem" || filepath.Base(k) != "privkey10.pem" {
		t.Fatalf("picked %s %s", c, k)
	}
}

func TestPickNeedsMatchingKey(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"fullchain1.pem", "fullchain2.pem", "privkey1.pem"} {
		must(t, os.WriteFile(filepath.Join(d, n), nil, 0o600))
	}
	c, _, err := pick(filepath.Join(d, "fullchain*.pem"), filepath.Join(d, "privkey*.pem"))
	must(t, err)
	if filepath.Base(c) != "fullchain1.pem" {
		t.Fatalf("picked %s, want the only complete pair", c)
	}
	if _, _, err := pick(filepath.Join(d, "nothing*.pem"), filepath.Join(d, "privkey*.pem")); err == nil {
		t.Fatal("expected an error when nothing matches")
	}
}

func TestFixedFilesHaveNoWildcards(t *testing.T) {
	c, k, err := pick("/x/tls.crt", "/x/tls.key")
	must(t, err)
	if c != "/x/tls.crt" || k != "/x/tls.key" {
		t.Fatal(c, k)
	}
}

func TestFollowsNewerPairAndSurvivesBadFiles(t *testing.T) {
	d := t.TempDir()
	writePair(t, d, "fullchain1.pem", "privkey1.pem", 1)
	s, err := New(filepath.Join(d, "fullchain*.pem"), filepath.Join(d, "privkey*.pem"), time.Minute)
	must(t, err)
	clock := time.Now()
	s.now = func() time.Time { return clock }
	serial := func() int64 {
		c, err := s.GetCertificate(nil)
		must(t, err)
		return c.Leaf.SerialNumber.Int64()
	}
	if got := serial(); got != 1 {
		t.Fatalf("serial %d, want 1", got)
	}

	writePair(t, d, "fullchain2.pem", "privkey2.pem", 2)
	if got := serial(); got != 1 {
		t.Fatalf("serial %d: looked for a new pair before the interval passed", got)
	}
	clock = clock.Add(2 * time.Minute)
	if got := serial(); got != 2 {
		t.Fatalf("serial %d, want 2 after the interval", got)
	}

	// A broken newer pair must not take the server down.
	must(t, os.WriteFile(filepath.Join(d, "fullchain3.pem"), []byte("garbage"), 0o600))
	must(t, os.WriteFile(filepath.Join(d, "privkey3.pem"), []byte("garbage"), 0o600))
	clock = clock.Add(2 * time.Minute)
	if got := serial(); got != 2 {
		t.Fatalf("serial %d, want 2 to keep serving after a bad pair", got)
	}

	// Once the pair is fixed it is used.
	writePair(t, d, "fullchain3.pem", "privkey3.pem", 3)
	clock = clock.Add(2 * time.Minute)
	if got := serial(); got != 3 {
		t.Fatalf("serial %d, want 3", got)
	}
}

func TestSameNameReplacedInPlaceIsReloaded(t *testing.T) {
	d := t.TempDir()
	writePair(t, d, "tls.crt", "tls.key", 1)
	s, err := New(filepath.Join(d, "tls.crt"), filepath.Join(d, "tls.key"), time.Minute)
	must(t, err)
	clock := time.Now()
	s.now = func() time.Time { return clock }
	writePair(t, d, "tls.crt", "tls.key", 2)
	future := time.Now().Add(time.Hour)
	must(t, os.Chtimes(filepath.Join(d, "tls.crt"), future, future))
	clock = clock.Add(2 * time.Minute)
	c, _ := s.GetCertificate(nil)
	if c.Leaf.SerialNumber.Int64() != 2 {
		t.Fatal("a certificate replaced under the same name was not reloaded")
	}
}

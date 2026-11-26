// Package tlsreload serves a TLS certificate that follows files on disk.
//
// certbot keeps every issued certificate as fullchainN.pem and privkeyN.pem in
// an archive directory and never overwrites them. Given the patterns
// "/le/fullchain*.pem" and "/le/privkey*.pem", Source serves the pair with the
// highest N and picks up a newer pair without a restart.
package tlsreload

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var numSuffix = regexp.MustCompile(`([0-9]+)\.[A-Za-z0-9]+$`)

// Source returns the current certificate from GetCertificate.
type Source struct {
	certPat, keyPat string
	every           time.Duration
	now             func() time.Time

	mu      sync.Mutex
	cur     *tls.Certificate
	curCert string
	curKey  string
	curMod  [2]time.Time
	checked time.Time
}

// New loads the first pair and fails if there is none. A pattern without
// wildcard characters names one fixed file. Newer pairs are looked for at most
// once per every.
func New(certPat, keyPat string, every time.Duration) (*Source, error) {
	s := &Source{certPat: certPat, keyPat: keyPat, every: every, now: time.Now}
	if err := s.refresh(); err != nil {
		return nil, err
	}
	return s, nil
}

// GetCertificate satisfies tls.Config.GetCertificate.
func (s *Source) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Sub(s.checked) >= s.every {
		if err := s.refresh(); err != nil {
			log.Printf("tls: keeping the current certificate: %v", err)
		}
	}
	return s.cur, nil
}

// refresh must be called with s.mu held, or before s is shared.
func (s *Source) refresh() error {
	s.checked = s.now()
	cert, key, err := pick(s.certPat, s.keyPat)
	if err != nil {
		return err
	}
	mods, err := modTimes(cert, key)
	if err != nil {
		return err
	}
	if s.cur != nil && cert == s.curCert && key == s.curKey && mods == s.curMod {
		return nil
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("load %s and %s: %w", cert, key, err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	pair.Leaf = leaf
	s.cur, s.curCert, s.curKey, s.curMod = &pair, cert, key, mods
	log.Printf("tls: serving %s for %v, valid until %s", cert, leaf.DNSNames, leaf.NotAfter.UTC().Format(time.RFC3339))
	return nil
}

func modTimes(paths ...string) ([2]time.Time, error) {
	var out [2]time.Time
	for i, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return out, err
		}
		out[i] = fi.ModTime()
	}
	return out, nil
}

// pick chooses the certificate and key files to serve.
func pick(certPat, keyPat string) (cert, key string, err error) {
	if !strings.ContainsAny(certPat, "*?[") && !strings.ContainsAny(keyPat, "*?[") {
		return certPat, keyPat, nil
	}
	certs, err := numbered(certPat)
	if err != nil {
		return "", "", err
	}
	keys, err := numbered(keyPat)
	if err != nil {
		return "", "", err
	}
	best, found := -1, false
	for n := range certs {
		if _, ok := keys[n]; ok && (!found || n > best) {
			best, found = n, true
		}
	}
	if !found {
		return "", "", errors.New("no certificate/key pair with the same number matches " + certPat + " and " + keyPat)
	}
	return certs[best], keys[best], nil
}

// numbered maps the number in each matching file name to its path. A name
// without a number maps to -1.
func numbered(pattern string) (map[int]string, error) {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	out := map[int]string{}
	for _, m := range matches {
		n := -1
		if sub := numSuffix.FindStringSubmatch(filepath.Base(m)); sub != nil {
			n, _ = strconv.Atoi(sub[1])
		}
		out[n] = m
	}
	return out, nil
}

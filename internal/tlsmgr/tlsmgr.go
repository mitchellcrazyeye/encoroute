// Package tlsmgr provides certificates for the TLS listeners Encoroute terminates itself
// (RTMPS, RTSPS). Caddy obtains and renews the certificates; this package reads them from
// Caddy's storage (mounted read-only) and reloads them when they change. Without one it
// falls back to a self-signed certificate.
package tlsmgr

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Status describes the certificate currently served.
type Status struct {
	Source   string    `json:"source"` // acme | self-signed
	Domain   string    `json:"domain"`
	Path     string    `json:"path,omitempty"`
	NotAfter time.Time `json:"not_after"`
	Issuer   string    `json:"issuer"`
}

type Manager struct {
	dir, domain string
	log         *slog.Logger

	mu      sync.RWMutex
	cert    *tls.Certificate
	status  Status
	modTime time.Time
}

func New(certDir, domain string, log *slog.Logger) *Manager {
	return &Manager{dir: certDir, domain: domain, log: log}
}

// Start loads a certificate now and re-checks Caddy's storage every minute until ctx ends.
func (m *Manager) Start(ctx context.Context) {
	m.reload()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.reload()
			}
		}
	}()
}

// GetCertificate is used as tls.Config.GetCertificate by RTMPS/RTSPS listeners.
func (m *Manager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cert, nil
}

// TLSConfig returns a server config that always serves the current certificate.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{GetCertificate: m.GetCertificate, MinVersion: tls.VersionTLS12}
}

func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *Manager) reload() {
	crt, key, mod, ok := m.find()
	if ok {
		m.mu.RLock()
		unchanged := m.status.Source == "acme" && m.status.Path == crt && mod.Equal(m.modTime)
		m.mu.RUnlock()
		if unchanged {
			return
		}
		pair, err := tls.LoadX509KeyPair(crt, key)
		if err == nil {
			leaf, _ := x509.ParseCertificate(pair.Certificate[0])
			pair.Leaf = leaf
			st := Status{Source: "acme", Domain: m.domain, Path: crt}
			if leaf != nil {
				st.NotAfter, st.Issuer = leaf.NotAfter, leaf.Issuer.CommonName
			}
			m.mu.Lock()
			m.cert, m.status, m.modTime = &pair, st, mod
			m.mu.Unlock()
			m.log.Info("tls certificate loaded", "domain", m.domain, "path", crt, "not_after", st.NotAfter)
			return
		}
		m.log.Warn("tls certificate unreadable; using self-signed", "path", crt, "err", err)
	}
	m.mu.RLock()
	have := m.cert != nil
	m.mu.RUnlock()
	if have {
		return // keep whatever we already serve
	}
	pair, leaf, err := selfSigned(m.domain)
	if err != nil {
		m.log.Error("generate self-signed certificate", "err", err)
		return
	}
	m.mu.Lock()
	m.cert = pair
	m.status = Status{Source: "self-signed", Domain: m.domain, NotAfter: leaf.NotAfter, Issuer: leaf.Issuer.CommonName}
	m.mu.Unlock()
	m.log.Info("tls: no Caddy certificate found yet; serving self-signed", "domain", m.domain, "cert_dir", m.dir)
}

// find looks for "<domain>.crt"/"<domain>.key" anywhere under Caddy's certificates directory
// (e.g. acme-v02.api.letsencrypt.org-directory/<domain>/ or local/<domain>/).
func (m *Manager) find() (crt, key string, mod time.Time, ok bool) {
	if m.dir == "" {
		return "", "", time.Time{}, false
	}
	want := m.domain + ".crt"
	_ = filepath.WalkDir(m.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != want {
			return nil
		}
		k := filepath.Join(filepath.Dir(p), m.domain+".key")
		if _, err := os.Stat(k); err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		// Prefer the newest (e.g. a production ACME cert over Caddy's local CA cert).
		if !ok || info.ModTime().After(mod) {
			crt, key, mod, ok = p, k, info.ModTime(), true
		}
		return nil
	})
	return crt, key, mod, ok
}

func selfSigned(domain string) (*tls.Certificate, *x509.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: domain, Organization: []string{"Encoroute self-signed"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(1, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{domain, "localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf}, leaf, nil
}

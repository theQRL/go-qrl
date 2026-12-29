// Package pqtls defines the TLS policy for remote QRL RPC and telemetry.
package pqtls

import (
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// IsLoopback accepts literal loopback addresses and localhost. Do not resolve
// arbitrary DNS names here: a later lookup could return a different address.
func IsLoopback(host string) bool {
	addr, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || (err == nil && addr.IsLoopback())
}

// PinLocalhost keeps plaintext connections on loopback even if the local
// resolver maps "localhost" to another address. Preserve explicit IPv6 URLs.
func PinLocalhost(u *url.URL) {
	if strings.EqualFold(u.Hostname(), "localhost") {
		port := u.Port()
		u.Host = "127.0.0.1"
		if port != "" {
			u.Host = net.JoinHostPort(u.Host, port)
		}
	}
}

// CheckRedirect prevents forwarding credentials or replaying an RPC on another
// endpoint. The configured URL must be the final destination.
func CheckRedirect(*http.Request, []*http.Request) error {
	return errors.New("redirects are disabled for QRL endpoints")
}

func config() *tls.Config {
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.MLKEM1024},
		// Require a fresh exchange and certificate validation on every connection.
		SessionTicketsDisabled: true,
	}
}

func validCertificate(cert *x509.Certificate) bool {
	key, ok := cert.PublicKey.(*mldsa.PublicKey)
	return ok && key.Parameters() == mldsa.MLDSA87() && cert.SignatureAlgorithm == x509.MLDSA87
}

// ClientConfig uses normal hostname and trust verification, then requires a
// complete ML-DSA-87 path up to and including the trusted root.
func ClientConfig() *tls.Config {
	return ConfigureClient(nil)
}

// ConfigureClient retains caller-supplied roots and verification hooks without
// modifying the original configuration or allowing weaker TLS settings.
func ConfigureClient(base *tls.Config) *tls.Config {
	if base == nil {
		cfg := config()
		cfg.VerifyConnection = verifyConnection
		return cfg
	}
	cfg := base.Clone()
	cfg.MinVersion = tls.VersionTLS13
	cfg.CurvePreferences = []tls.CurveID{tls.MLKEM1024}
	cfg.SessionTicketsDisabled = true
	cfg.InsecureSkipVerify = false
	check := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := verifyConnection(cs); err != nil {
			return err
		}
		if check != nil {
			return check(cs)
		}
		return nil
	}
	return cfg
}

func verifyConnection(cs tls.ConnectionState) error {
	if cs.Version != tls.VersionTLS13 || cs.CurveID != tls.MLKEM1024 {
		return errors.New("QRL requires TLS 1.3 with ML-KEM-1024")
	}
	for _, chain := range cs.VerifiedChains {
		if len(chain) == 0 {
			continue
		}
		valid := true
		for _, cert := range chain {
			if !validCertificate(cert) {
				valid = false
				break
			}
		}
		if valid {
			return nil
		}
	}
	return errors.New("QRL requires a trusted ML-DSA-87 certificate chain")
}

// LoadServer returns nil if no certificate was supplied. Only loopback listeners
// may use this plaintext mode.
func LoadServer(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("both TLS certificate and private key files are required")
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("loading TLS certificate: %w", err)
	}
	for _, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, err
		}
		if !validCertificate(cert) {
			return nil, errors.New("QRL server requires ML-DSA-87 keys and signatures throughout the certificate chain")
		}
	}
	cfg := config()
	cfg.Certificates = []tls.Certificate{pair}
	return cfg, nil
}

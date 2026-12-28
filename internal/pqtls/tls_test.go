package pqtls_test

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/theQRL/go-qrl/internal/pqtls"
	"github.com/theQRL/go-qrl/internal/pqtls/testcert"
)

func TestLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"": false, "::": false, "0.0.0.0": false, "localhost.example": false,
		"localhost": true, "LOCALHOST": true, "127.0.0.1": true, "::1": true,
		"192.0.2.1": false, "rpc.example": false,
	} {
		if got := pqtls.IsLoopback(host); got != want {
			t.Errorf("IsLoopback(%q) = %v", host, got)
		}
	}
}

func TestPinLocalhost(t *testing.T) {
	for host, want := range map[string]string{
		"LOCALHOST:8551": "127.0.0.1:8551", "localhost": "127.0.0.1",
		"[::1]:8545": "[::1]:8545", "localhost.example": "localhost.example",
	} {
		u := &url.URL{Host: host}
		pqtls.PinLocalhost(u)
		if u.Host != want {
			t.Errorf("got %q for %q, want %q", u.Host, host, want)
		}
	}
}

func TestPQTLSHandshake(t *testing.T) {
	cert, key, client := testcert.New(t)
	server, err := pqtls.LoadServer(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	client.ServerName = "localhost"
	for _, tc := range []struct {
		name    string
		change  func(*tls.Config)
		wantErr bool
	}{
		{"strict", func(*tls.Config) {}, false},
		{"hostname", func(c *tls.Config) { c.ServerName = "other.example" }, true},
		{"untrusted", func(c *tls.Config) { c.RootCAs = x509.NewCertPool() }, true},
		{"classical", func(c *tls.Config) { c.CurvePreferences = []tls.CurveID{tls.CurveP384} }, true},
		{"hybrid", func(c *tls.Config) { c.CurvePreferences = []tls.CurveID{tls.SecP384r1MLKEM1024} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := client.Clone()
			tc.change(cfg)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			complete := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err == nil {
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(5 * time.Second))
					err = tls.Server(conn, server).Handshake()
				}
				complete <- err
			}()
			c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", listener.Addr().String(), cfg)
			if c != nil {
				defer c.Close()
			}
			listener.Close()
			serverErr := <-complete
			if tc.wantErr {
				if err == nil {
					t.Fatal("unexpected successful handshake")
				}
				if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
					t.Fatalf("handshake timed out instead of rejecting configuration: %v", err)
				}
				return
			}
			if err != nil || serverErr != nil {
				t.Fatalf("handshake failed: %v, %v", err, serverErr)
			}
			state := c.ConnectionState()
			if state.Version != tls.VersionTLS13 || state.CurveID != tls.MLKEM1024 {
				t.Fatalf("unexpected TLS version %x / group %v", state.Version, state.CurveID)
			}
		})
	}
}

// A verified ML-DSA-87 leaf alone cannot establish the policy. Check the
// issuer's signature algorithm and public key as well.
func TestPQTLSVerifiedChain(t *testing.T) {
	for _, params := range []mldsa.Parameters{mldsa.MLDSA87(), mldsa.MLDSA65()} {
		issuer, err := mldsa.GenerateKey(params)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := mldsa.GenerateKey(mldsa.MLDSA87())
		if err != nil {
			t.Fatal(err)
		}
		root := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "QRL test CA"},
			BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		}
		makeCert := func(tmpl *x509.Certificate, key *mldsa.PrivateKey) *x509.Certificate {
			der, err := x509.CreateCertificate(rand.Reader, tmpl, root, key.Public(), issuer)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			return parsed
		}
		roots := x509.NewCertPool()
		roots.AddCert(makeCert(root, issuer))
		end := makeCert(&x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"localhost"}, NotBefore: root.NotBefore, NotAfter: root.NotAfter}, leaf)
		chains, err := end.Verify(x509.VerifyOptions{Roots: roots, DNSName: "localhost"})
		if err != nil {
			t.Fatal(err)
		}
		err = pqtls.ClientConfig().VerifyConnection(tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.MLKEM1024, VerifiedChains: chains})
		if (err == nil) != (params == mldsa.MLDSA87()) {
			t.Fatalf("unexpected validation of issuer %v: %v", params, err)
		}
	}
}

package qrltest

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/internal/pqtls"
	"github.com/theQRL/go-qrl/internal/pqtls/testcert"
)

func TestEngineClientEndpoints(t *testing.T) {
	for _, endpoint := range []string{
		"http://engine.example:8551", "http://192.0.2.1", "http://localhost.example",
		"https://", "https://user@engine.example", "ws://127.0.0.1", "://",
	} {
		if _, err := NewEngineClient(endpoint, "", nil); err == nil {
			t.Errorf("accepted %q", endpoint)
		}
	}
	for endpoint, want := range map[string]string{
		"http://localhost:8551/engine": "http://127.0.0.1:8551/engine",
		"http://[::1]:8551":            "http://[::1]:8551",
		"https://engine.example":       "https://engine.example",
	} {
		client, err := NewEngineClient(endpoint, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if client.url != want {
			t.Errorf("got %q, want %q", client.url, want)
		}
		if strings.HasPrefix(endpoint, "http://") && client.http.Transport.(*http.Transport).Proxy != nil {
			t.Error("loopback HTTP must bypass proxies")
		}
	}
}

func TestEngineClientTLS(t *testing.T) {
	cert, key, _ := testcert.New(t)
	server, err := pqtls.LoadServer(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		group        tls.CurveID
		certificates []tls.Certificate
		wantErr      string
	}{
		{"post-quantum", tls.MLKEM1024, server.Certificates, ""},
		{"classical key exchange", tls.CurveP384, server.Certificates, "handshake failure"},
		{"hybrid key exchange", tls.SecP384r1MLKEM1024, server.Certificates, "handshake failure"},
		// A nil certificate list selects httptest's default classical certificate.
		{"classical certificate", tls.MLKEM1024, nil, "ML-DSA-87"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.wantErr != "" {
					t.Error("received an Engine request over disallowed TLS")
				}
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
					t.Error("missing JWT")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			s.TLS = &tls.Config{
				MinVersion:       tls.VersionTLS13,
				CurvePreferences: []tls.CurveID{tc.group},
				Certificates:     tc.certificates,
			}
			s.StartTLS()
			defer s.Close()

			client, err := NewEngineClient(s.URL, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			// Trust the test certificate without changing the client's TLS policy.
			roots := x509.NewCertPool()
			roots.AddCert(s.Certificate())
			client.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
			err = client.call("engine_exchangeCapabilities")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Engine request error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestEngineClientRejectsRedirect(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Error("followed Engine redirect")
			return
		}
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	client, err := NewEngineClient(s.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.call("engine_exchangeCapabilities"); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("unexpected redirect result: %v", err)
	}
}

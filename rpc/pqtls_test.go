package rpc

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func TestRemoteRPCRequiresTLS(t *testing.T) {
	for _, endpoint := range []string{"http://rpc.example", "http://192.0.2.10", "ws://rpc.example", "ws://0.0.0.0"} {
		if c, err := DialContext(t.Context(), endpoint); err == nil {
			c.Close()
			t.Errorf("accepted %s", endpoint)
		} else if !strings.Contains(err.Error(), "requires") {
			t.Fatalf("expected rejection before dialing %s: %v", endpoint, err)
		}
	}
	if c, err := DialWebsocket(t.Context(), "ws://rpc.example", ""); err == nil {
		c.Close()
		t.Fatal("DialWebsocket allowed remote plaintext")
	}
}

func TestRPCRejectsClassicalTLS(t *testing.T) {
	// Offer ML-KEM-1024 with a trusted classical certificate. Neither
	// transport may send an application request after the key exchange.
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected HTTP request")
	}))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.MLKEM1024}}
	s.StartTLS()
	defer s.Close()
	hc := s.Client()
	cfg := hc.Transport.(*http.Transport).TLSClientConfig
	c, err := DialOptions(t.Context(), s.URL, WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.CallContext(t.Context(), nil, "web3_clientVersion"); err == nil || !strings.Contains(err.Error(), "ML-DSA-87") {
		t.Fatalf("classical HTTPS endpoint: %v", err)
	}
	wsURL := "wss" + strings.TrimPrefix(s.URL, "https")
	if ws, err := DialOptions(t.Context(), wsURL, WithWebsocketDialer(websocket.Dialer{TLSClientConfig: cfg})); err == nil {
		ws.Close()
		t.Fatal("accepted classical WSS")
	} else if !strings.Contains(err.Error(), "ML-DSA-87") {
		t.Fatal(err)
	}
	if cfg.VerifyConnection != nil {
		t.Fatal("modified caller TLS configuration")
	}
}

func TestRPCRejectsCustomTLSDialer(t *testing.T) {
	tr := &http.Transport{DialTLSContext: func(context.Context, string, string) (net.Conn, error) { panic("unexpected dial") }}
	if c, err := DialOptions(t.Context(), "https://rpc.example", WithHTTPClient(&http.Client{Transport: tr})); err == nil {
		c.Close()
		t.Fatal("accepted custom TLS dialer")
	}
}

func TestRPCRejectsRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("RPC followed redirect") }))
	defer target.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	c, err := Dial(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.CallContext(t.Context(), nil, "web3_clientVersion"); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("unexpected redirect result: %v", err)
	}
}

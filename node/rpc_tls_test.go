package node

import (
	"crypto/tls"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/theQRL/go-qrl/internal/pqtls/testcert"
	"github.com/theQRL/go-qrl/rpc"
)

func TestRPCPlaintextOnlyOnLoopback(t *testing.T) {
	n, err := New(&Config{})
	require.NoError(t, err)
	defer n.Close()
	for _, host := range []string{"", "0.0.0.0", "::", "192.0.2.1", "rpc.example.org"} {
		for _, server := range []*httpServer{n.http, n.ws, n.httpAuth, n.wsAuth} {
			require.ErrorContains(t, server.setListenAddr(host, 0), "--rpc.tlscert")
		}
	}
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		require.NoError(t, n.http.setListenAddr(host, 0))
	}
}

func TestSignerRPCEndpoint(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.CurveID != tls.MLKEM1024 {
			t.Error("missing post-quantum TLS")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	_, _, err := StartHTTPEndpoint("0.0.0.0:0", rpc.DefaultHTTPTimeouts, handler)
	require.ErrorContains(t, err, "--rpc.tlscert")
	cert, key, cfg := testcert.New(t)
	srv, addr, err := StartRPCEndpoint("127.0.0.1:0", rpc.DefaultHTTPTimeouts, handler, cert, key)
	require.NoError(t, err)
	defer srv.Close()
	client := http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("https://" + addr.String())
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}

func TestRPCTLS(t *testing.T) {
	cert, key, client := testcert.New(t)
	_, err := New(&Config{RPCTLSCert: cert})
	require.Error(t, err)
	_, err = New(&Config{RPCTLSKey: key})
	require.Error(t, err)

	const host = "127.0.0.1"
	conf := &Config{
		RPCTLSCert: cert, RPCTLSKey: key,
		HTTPHost: host, WSHost: host, AuthAddr: host,
		JWTSecret: filepath.Join(t.TempDir(), "jwt"),
	}
	conf.P2P.NoDiscovery = true
	secret, err := ObtainJWTSecret(conf.JWTSecret)
	require.NoError(t, err)
	n, err := New(conf)
	require.NoError(t, err)
	defer n.Close()
	n.RegisterAPIs([]rpc.API{
		{Namespace: "qrl", Service: helloRPC("qrl")},
		{Namespace: "engine", Service: helloRPC("engine"), Authenticated: true},
	})
	require.NoError(t, n.Start())

	// Both RPC transports must negotiate TLS. Engine RPC still requires a JWT.
	check := func(endpoint, prefix string, authenticated bool) {
		t.Helper()
		require.True(t, strings.HasPrefix(endpoint, prefix), "wrong scheme for %s", endpoint)
		hc := &http.Client{Transport: &http.Transport{TLSClientConfig: client.Clone()}}
		defer hc.CloseIdleConnections()
		opts := []rpc.ClientOption{
			rpc.WithHTTPClient(hc),
			rpc.WithWebsocketDialer(websocket.Dialer{TLSClientConfig: client.Clone()}),
		}
		if authenticated {
			c, err := rpc.DialOptions(t.Context(), endpoint, opts...)
			if err == nil {
				_, err = c.SupportedModules()
				c.Close()
			}
			require.Error(t, err, "missing JWT accepted at %s", endpoint)
			opts = append(opts, rpc.WithHTTPAuth(NewJWTAuth([32]byte(secret))))
		}
		c, err := rpc.DialOptions(t.Context(), endpoint, opts...)
		require.NoError(t, err)
		defer c.Close()
		modules, err := c.SupportedModules()
		require.NoError(t, err)
		require.Contains(t, modules, "qrl")
		_, hasEngine := modules["engine"]
		require.Equal(t, authenticated, hasEngine)
	}
	check(n.HTTPEndpoint(), "https://", false)
	check(n.WSEndpoint(), "wss://", false)
	check(n.HTTPAuthEndpoint(), "https://", true)
	check(n.WSAuthEndpoint(), "wss://", true)
	require.False(t, checkRPC("http://"+n.http.listenAddr()))
	// Leave only the standard certificate checks on this client. The server
	// itself must reject the classical group even if a client would accept it.
	classical := &tls.Config{
		MinVersion:       tls.VersionTLS13,
		RootCAs:          client.RootCAs,
		CurvePreferences: []tls.CurveID{tls.X25519},
	}
	conn, err := tls.Dial("tcp", n.http.listenAddr(), classical)
	if err == nil {
		conn.Close()
		t.Fatal("classical key exchange accepted")
	}

	// Reopening via admin must preserve TLS and exclude JWT-only namespaces.
	api := &adminAPI{n}
	_, err = api.StopHTTP()
	require.NoError(t, err)
	_, err = api.StartHTTP(sp(host), ip(0), nil, sp("qrl,engine"), nil)
	require.NoError(t, err)
	_, err = api.StartWS(sp(host), ip(0), nil, sp("qrl,engine"))
	require.NoError(t, err)
	check(n.HTTPEndpoint(), "https://", false)
	check(n.WSEndpoint(), "wss://", false)
}

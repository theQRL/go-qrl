// Copyright 2021 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package qrlstats

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/theQRL/go-qrl/internal/pqtls"
	"github.com/theQRL/go-qrl/internal/pqtls/testcert"
)

func TestParseQRLstatsURL(t *testing.T) {
	cases := []struct {
		url              string
		node, pass, host string
	}{
		{
			url:  "node:pass@stats.example:443",
			node: "node", pass: "pass", host: "wss://stats.example:443",
		},
		{
			url:  "node:pass@wss://[::1]:8443/report/",
			node: "node", pass: "pass", host: "wss://[::1]:8443/report",
		},
		{
			url:  `"debug meowsbits":mypass@wss://mordor.dash.fault.dev:3000`,
			node: "debug meowsbits", pass: "mypass", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `"debug @meowsbits":mypass@wss://mordor.dash.fault.dev:3000`,
			node: "debug @meowsbits", pass: "mypass", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `"debug: @meowsbits":mypass@wss://mordor.dash.fault.dev:3000`,
			node: "debug: @meowsbits", pass: "mypass", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `name:@wss://mordor.dash.fault.dev:3000`,
			node: "name", pass: "", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `name@wss://mordor.dash.fault.dev:3000`,
			node: "name", pass: "", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `:mypass@wss://mordor.dash.fault.dev:3000`,
			node: "", pass: "mypass", host: "wss://mordor.dash.fault.dev:3000",
		},
		{
			url:  `:@wss://mordor.dash.fault.dev:3000`,
			node: "", pass: "", host: "wss://mordor.dash.fault.dev:3000",
		},
	}

	for i, c := range cases {
		parts, err := parseQRLstatsURL(c.url)
		if err != nil {
			t.Fatal(err)
		}
		node, pass, host := parts[0], parts[1], parts[2]

		// unquote because the value provided will be used as a CLI flag value, so unescaped quotes will be removed
		nodeUnquote, err := strconv.Unquote(node)
		if err == nil {
			node = nodeUnquote
		}

		if node != c.node {
			t.Errorf("case=%d mismatch node value, got: %v ,want: %v", i, node, c.node)
		}
		if pass != c.pass {
			t.Errorf("case=%d mismatch pass value, got: %v ,want: %v", i, pass, c.pass)
		}
		if host != c.host {
			t.Errorf("case=%d mismatch host value, got: %v ,want: %v", i, host, c.host)
		}
	}
}

func TestRejectInsecureQRLStatsURLs(t *testing.T) {
	for _, host := range []string{"ws://localhost", "ws://stats.example", "https://stats.example", "wss://", "wss://:443", "bad host"} {
		if _, err := parseQRLstatsURL("node:secret@" + host); err == nil {
			t.Errorf("accepted %q", host)
		} else if strings.Contains(err.Error(), "secret") {
			t.Error("parse error exposed the reporting secret")
		}
	}
}

func TestStatsWSS(t *testing.T) {
	cert, key, client := testcert.New(t)
	cfg, err := pqtls.LoadServer(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.CurveID != tls.MLKEM1024 {
			t.Error("missing ML-KEM-1024")
			return
		}
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	srv.TLS = cfg
	srv.StartTLS()
	defer srv.Close()

	parts, err := parseQRLstatsURL("node:secret@" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dialer := statsDialer()
	dialer.TLSClientConfig.RootCAs = client.RootCAs
	conn, _, err := dialer.Dial(parts[2]+"/api", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

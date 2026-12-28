// Copyright 2023 The go-ethereum Authors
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

package influxdb

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/metrics"
	"github.com/theQRL/go-qrl/metrics/internal"
)

func TestMain(m *testing.M) {
	metrics.Enable()
	os.Exit(m.Run())
}

func TestExampleV1(t *testing.T) {
	if runtime.GOARCH == "arm64" {
		t.Skip("test skipped on ARM64 due to floating point precision differences")
	}

	r := internal.ExampleMetrics()
	var have, want string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		haveB, _ := io.ReadAll(r.Body)
		have = string(haveB)
		r.Body.Close()
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	rep := &reporter{
		reg:       r,
		url:       *u,
		namespace: "goth.",
	}
	if err := rep.makeClient(); err != nil {
		t.Fatal(err)
	}
	if err := rep.send(978307200); err != nil {
		t.Fatal(err)
	}
	if wantB, err := os.ReadFile("./testdata/influxdbv1.want"); err != nil {
		t.Fatal(err)
	} else {
		want = string(wantB)
	}
	if have != want {
		t.Errorf("\nhave:\n%v\nwant:\n%v\n", have, want)
		t.Logf("have vs want:\n%v", findFirstDiffPos(have, want))
	}
}

func TestExampleV2(t *testing.T) {
	if runtime.GOARCH == "arm64" {
		t.Skip("test skipped on ARM64 due to floating point precision differences")
	}

	r := internal.ExampleMetrics()
	var have, want string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		haveB, _ := io.ReadAll(r.Body)
		have = string(haveB)
		r.Body.Close()
	}))
	defer ts.Close()

	rep := &v2Reporter{
		reg:       r,
		endpoint:  ts.URL,
		namespace: "goth.",
	}
	if err := rep.makeClient(); err != nil {
		t.Fatal(err)
	}
	defer rep.client.Close()

	rep.send(978307200)

	if wantB, err := os.ReadFile("./testdata/influxdbv2.want"); err != nil {
		t.Fatal(err)
	} else {
		want = string(wantB)
	}
	if have != want {
		t.Errorf("\nhave:\n%v\nwant:\n%v\n", have, want)
		t.Logf("have vs want:\n%v", findFirstDiffPos(have, want))
	}
}

func TestRejectPlaintextRemote(t *testing.T) {
	for _, endpoint := range []string{"http://metrics.example", "http://127.0.0.1.example", "http://[::]", "http://", "ws://localhost"} {
		u, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		v1 := reporter{url: *u}
		if err := v1.makeClient(); err == nil {
			v1.client.Close()
			t.Errorf("v1 accepted %q", endpoint)
		}
		v2 := v2Reporter{endpoint: endpoint}
		if err := v2.makeClient(); err == nil {
			v2.client.Close()
			t.Errorf("v2 accepted %q", endpoint)
		}
	}
}

func TestInfluxDBRedirects(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect followed by a metrics client")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer dst.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL, http.StatusTemporaryRedirect)
	}))
	defer src.Close()

	u, _ := url.Parse(src.URL)
	v1 := reporter{url: *u, username: "user", password: "secret", reg: internal.ExampleMetrics()}
	if err := v1.makeClient(); err != nil {
		t.Fatal(err)
	}
	defer v1.client.Close()
	if err := v1.send(978307200); err == nil {
		t.Error("v1 write accepted a redirect")
	}
	if _, _, err := v1.client.Ping(0); err == nil {
		t.Error("v1 ping accepted a redirect")
	}
	v2 := v2Reporter{endpoint: src.URL, token: "secret"}
	if err := v2.makeClient(); err != nil {
		t.Fatal(err)
	}
	defer v2.client.Close()
	if err := v2.client.WriteAPIBlocking("org", "bucket").WriteRecord(t.Context(), "metric value=1"); err == nil {
		t.Error("v2 write accepted a redirect")
	}
}

func findFirstDiffPos(a, b string) string {
	yy := strings.Split(b, "\n")
	for i, x := range strings.Split(a, "\n") {
		if i >= len(yy) {
			return fmt.Sprintf("have:%d: %s\nwant:%d: <EOF>", i, x, i)
		}
		if y := yy[i]; x != y {
			return fmt.Sprintf("have:%d: %s\nwant:%d: %s", i, x, i, y)
		}
	}
	return ""
}

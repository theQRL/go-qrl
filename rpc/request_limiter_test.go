// Copyright 2026 The go-qrl Authors
// This file is part of the go-qrl library.
//
// The go-qrl library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-qrl library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-qrl library. If not, see <http://www.gnu.org/licenses/>.

package rpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type limitedTestService struct {
	limiter *RequestLimiter
	gate    chan struct{}
}

func (s *limitedTestService) Query(ctx context.Context, mode string) (any, error) {
	if err := s.limiter.Acquire(ctx); err != nil {
		return nil, err
	}
	switch mode {
	case "execute":
		<-s.gate // Simulate a backend that doesn't return immediately on cancellation.
	case "encode":
		return &limitedTestResult{gate: s.gate}, nil
	case "marshal error":
		return make(chan int), nil
	case "method error":
		return nil, errors.New("method failed")
	case "panic":
		panic("method panicked")
	}
	return "ok", nil
}

type limitedTestResult struct{ gate chan struct{} }

func (r *limitedTestResult) MarshalJSON() ([]byte, error) {
	<-r.gate
	return []byte(`"ok"`), nil
}

type limitedTestWriter struct {
	*httptest.ResponseRecorder
	gate chan struct{}
	err  error
}

func (w *limitedTestWriter) Write(p []byte) (int, error) {
	<-w.gate
	if w.err != nil {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}

func limitTestRequest(mode string, batch bool) *http.Request {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"limit_query","params":[%q]}`, mode)
	if batch {
		// Both calls must share the slot even when the limit is one.
		body = `[{"jsonrpc":"2.0","id":2,"method":"limit_query","params":["ok"]},` + body + `]`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	return req
}

func checkLimitTestRequest(t *testing.T, srv *Server, wantCode int) {
	t.Helper()
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, limitTestRequest("ok", false))
	var msg jsonrpcMessage
	if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
		t.Fatal(err)
	}
	if wantCode == 0 {
		if msg.Error != nil || string(msg.Result) != `"ok"` {
			t.Fatalf("expected successful request, got %s", w.Body)
		}
	} else if msg.Error == nil || msg.Error.Code != wantCode {
		t.Fatalf("expected error %d, got %s", wantCode, w.Body)
	}
}

func TestRequestLimitThroughResponse(t *testing.T) {
	for _, batch := range []bool{false, true} {
		for _, mode := range []string{"encode", "write", "write error"} {
			t.Run(fmt.Sprintf("batch=%t/%s", batch, mode), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					srv := NewServer()
					defer srv.Stop()
					gate := make(chan struct{})
					if err := srv.RegisterName("limit", &limitedTestService{NewRequestLimiter(1), gate}); err != nil {
						t.Fatal(err)
					}
					recorder := httptest.NewRecorder()
					var w http.ResponseWriter = recorder
					if mode != "encode" {
						writer := &limitedTestWriter{ResponseRecorder: recorder, gate: gate}
						if mode == "write error" {
							writer.err = io.ErrClosedPipe
						}
						w = writer
					}
					go srv.ServeHTTP(w, limitTestRequest(mode, batch))
					synctest.Wait()
					checkLimitTestRequest(t, srv, errcodeLimitExceeded)
					close(gate)
					synctest.Wait()
					if mode != "write error" && strings.Contains(recorder.Body.String(), `"error"`) {
						t.Fatalf("admitted request failed: %s", recorder.Body)
					}
					checkLimitTestRequest(t, srv, 0)
				})
			})
		}
	}
}

func TestRequestLimitTimeout(t *testing.T) {
	for _, batch := range []bool{false, true} {
		for _, finishWorkerFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("batch=%t/workerFirst=%t", batch, finishWorkerFirst), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					srv := NewServer()
					defer srv.Stop()
					workerGate, writerGate := make(chan struct{}), make(chan struct{})
					if err := srv.RegisterName("limit", &limitedTestService{NewRequestLimiter(1), workerGate}); err != nil {
						t.Fatal(err)
					}
					w := &limitedTestWriter{ResponseRecorder: httptest.NewRecorder(), gate: writerGate}
					req := limitTestRequest("execute", batch)
					ctx := context.WithValue(req.Context(), http.ServerContextKey, &http.Server{WriteTimeout: 1100 * time.Millisecond})
					go srv.ServeHTTP(w, req.WithContext(ctx))
					synctest.Wait()
					time.Sleep(2 * time.Second) // Advance virtual time past the RPC timeout.
					synctest.Wait()
					checkLimitTestRequest(t, srv, errcodeLimitExceeded)
					first, second := writerGate, workerGate
					if finishWorkerFirst {
						first, second = workerGate, writerGate
					}
					close(first)
					if !finishWorkerFirst {
						synctest.Wait()
					}
					checkLimitTestRequest(t, srv, errcodeLimitExceeded)
					close(second)
					synctest.Wait()
					if !strings.Contains(w.Body.String(), `"code":-32002`) {
						t.Fatalf("expected timeout response, got %s", w.Body)
					}
					checkLimitTestRequest(t, srv, 0)
				})
			})
		}
	}
}

func TestRequestLimitStreaming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := NewServer()
		defer srv.Stop()
		if err := srv.RegisterName("limit", &limitedTestService{limiter: NewRequestLimiter(1)}); err != nil {
			t.Fatal(err)
		}
		client, server := net.Pipe()
		defer client.Close()
		go srv.ServeCodec(NewCodec(server))
		reader := bufio.NewReader(client)
		for range 2 {
			// Leave the stream response blocked in Write, as on a slow IPC/WS connection.
			io.WriteString(client, `{"jsonrpc":"2.0","id":1,"method":"limit_query","params":["ok"]}`+"\n")
			synctest.Wait()
			checkLimitTestRequest(t, srv, errcodeLimitExceeded)
			line, err := reader.ReadString('\n')
			if err != nil || !strings.Contains(line, `"result":"ok"`) {
				t.Fatalf("stream response: %q, %v", line, err)
			}
			synctest.Wait()
			checkLimitTestRequest(t, srv, 0)
		}
	})
}

func TestRequestLimitErrorRelease(t *testing.T) {
	srv := NewServer()
	defer srv.Stop()
	if err := srv.RegisterName("limit", &limitedTestService{limiter: NewRequestLimiter(1)}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"method error", "marshal error", "panic"} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, limitTestRequest(mode, false))
		if !strings.Contains(w.Body.String(), `"error"`) {
			t.Fatalf("expected %s, got %s", mode, w.Body)
		}
		checkLimitTestRequest(t, srv, 0)
	}
}

func TestRequestScope(t *testing.T) {
	limiter := NewRequestLimiter(1)
	ctx, release := WithRequestScope(t.Context())
	defer release()
	nested, finishNested := WithRequestScope(ctx)
	if err := limiter.Acquire(nested); err != nil {
		t.Fatal(err)
	}
	finishNested()
	other, finishOther := WithRequestScope(t.Context())
	defer finishOther()
	if err := limiter.Acquire(other); err == nil {
		t.Fatal("nested scope released the parent's slot")
	}
	if err := NewRequestLimiter(0).Acquire(other); err != nil {
		t.Fatalf("zero should disable limiting: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := limiter.Acquire(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	release()
	if err := limiter.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed scope acquired a new slot: %v", err)
	}
	if err := limiter.Acquire(other); err != nil {
		t.Fatal(err)
	}
}

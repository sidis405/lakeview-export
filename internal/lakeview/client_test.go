package lakeview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientWaitsOutTheRateLimit(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"exp_1","attributes":{"status":"running"}},"meta":{"poll_after_seconds":3}}`))
	}))
	defer srv.Close()
	var waited []time.Duration
	c := New(srv.URL, "tok")
	c.Sleep = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }

	exp, err := c.GetExport(context.Background(), "exp_1")

	if err != nil || exp.Status != "running" || exp.PollAfter != 3*time.Second {
		t.Fatalf("export = %+v, err = %v", exp, err)
	}
	if len(waited) != 1 || waited[0] != 7*time.Second {
		t.Fatalf("waited = %v", waited)
	}
}

func TestClientReportsTheAPIErrorDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":[{"status":"403","title":"Forbidden","detail":"This token lacks the operations:read ability."}]}`))
	}))
	defer srv.Close()

	_, err := New(srv.URL, "tok").GetExport(context.Background(), "exp_1")

	if err == nil || !strings.Contains(err.Error(), "operations:read") || !IsStatus(err, http.StatusForbidden) {
		t.Fatalf("err = %v", err)
	}
}

func TestClientRetriesAServerError(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"exp_1","attributes":{"status":"running"}},"meta":{}}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	c.Sleep = func(context.Context, time.Duration) error { return nil }

	exp, err := c.GetExport(context.Background(), "exp_1")

	if err != nil || exp.Status != "running" || calls != 2 {
		t.Fatalf("export = %+v, err = %v, calls = %d", exp, err, calls)
	}
}

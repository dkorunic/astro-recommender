// SPDX-FileCopyrightText: 2026 Dinko Korunic <dinko.korunic@gmail.com>
// SPDX-License-Identifier: MIT

package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// dropping serves "ok" after closing the first drops connections unanswered,
// as a server or a middlebox restarting does, and counts the requests.
func dropping(t *testing.T, drops int32) (string, *atomic.Int32) {
	t.Helper()
	old := RetryDelay
	RetryDelay = 0
	t.Cleanup(func() { RetryDelay = old })
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) > drops {
			_, _ = w.Write([]byte("ok"))

			return
		}
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			c.Close()
		}
	}))
	t.Cleanup(srv.Close)

	return srv.URL, &n
}

// A dropped connection is retried once, as a 5xx is.
func TestRetryDroppedConnection(t *testing.T) {
	url, n := dropping(t, 1)
	if got, err := GetText(t.Context(), url); err != nil || string(got) != "ok" || n.Load() != 2 {
		t.Errorf("%q, %v after %d requests; want ok after 2", got, err, n.Load())
	}
	url, n = dropping(t, 9)
	if _, err := GetText(t.Context(), url); err == nil || n.Load() != 2 {
		t.Errorf("%v after %d requests; want an error after 2", err, n.Load())
	}
}

// A cancelled run and a server too slow to answer get no second request:
// nobody waits for the first, and the second would wait as long again.
func TestNoRetryTimeout(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		n.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	old, oldDelay := httpClient, RetryDelay
	RetryDelay = 0
	t.Cleanup(func() { httpClient, RetryDelay = old, oldDelay })

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := GetText(ctx, srv.URL); err == nil || n.Load() != 1 {
		t.Errorf("cancelled: %v after %d requests; want an error after 1", err, n.Load())
	}
	httpClient = &http.Client{Timeout: 50 * time.Millisecond}
	if _, err := GetText(t.Context(), srv.URL); err == nil || n.Load() != 2 {
		t.Errorf("timed out: %v after %d requests in all; want an error after 2", err, n.Load())
	}
}

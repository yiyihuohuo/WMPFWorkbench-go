package launch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPCMgrPostRetriesTransientErrors(t *testing.T) {
	origBackoff := pcmgrRetryBackoff
	pcmgrRetryBackoff = 0
	t.Cleanup(func() { pcmgrRetryBackoff = origBackoff })

	t.Run("recovers_after_eof", func(t *testing.T) {
		var attempts atomic.Int32
		c := &Client{
			PcmgrEndpoint: "https://example.invalid/pcmgr",
			HTTP: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					n := attempts.Add(1)
					if n < 3 {
						return nil, io.EOF
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("ok-packet")),
						Header:     make(http.Header),
					}, nil
				}),
			},
		}
		raw, err := pcmgrPost(context.Background(), c, []byte("req"))
		if err != nil {
			t.Fatalf("expected recovery after EOF, got %v", err)
		}
		if string(raw) != "ok-packet" || attempts.Load() != 3 {
			t.Fatalf("raw=%q attempts=%d", raw, attempts.Load())
		}
	})

	t.Run("recovers_after_http_503", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("recovered"))
		}))
		defer srv.Close()
		c := &Client{PcmgrEndpoint: srv.URL, HTTP: srv.Client()}
		raw, err := pcmgrPost(context.Background(), c, []byte("req"))
		if err != nil || string(raw) != "recovered" || attempts.Load() != 2 {
			t.Fatalf("raw=%q err=%v attempts=%d", raw, err, attempts.Load())
		}
	})

	t.Run("no_retry_on_http_400", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}))
		defer srv.Close()
		c := &Client{PcmgrEndpoint: srv.URL, HTTP: srv.Client()}
		if _, err := pcmgrPost(context.Background(), c, []byte("req")); err == nil {
			t.Fatal("expected HTTP 400 error")
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 attempt on HTTP 400, got %d", attempts.Load())
		}
	})

	t.Run("no_retry_on_canceled_context", func(t *testing.T) {
		var attempts atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c := &Client{
			PcmgrEndpoint: "https://example.invalid/pcmgr",
			HTTP: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					attempts.Add(1)
					return nil, context.Canceled
				}),
			},
		}
		if _, err := pcmgrPost(ctx, c, []byte("req")); err == nil {
			t.Fatal("expected error on canceled context")
		}
		if attempts.Load() > 1 {
			t.Fatalf("expected at most 1 attempt on canceled context, got %d", attempts.Load())
		}
	})
}

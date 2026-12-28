package macpreview

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestWarmReleaseRunAppletLifecycle(t *testing.T) {
	t.Run("normal_launch_visible_closed", func(t *testing.T) {
		lines := make(chan string, 4)
		lines <- "launch 0"
		lines <- "visible"
		lines <- "closed"
		var buf bytes.Buffer
		w := &warmReleaseHost{
			accountKey: "pcmgr:1",
			pid:        0,
			input:      &frameWriter{buf},
			lines:      lines,
			waitCh:     make(chan error, 1),
		}
		var stages []string
		err, retryCold := w.runApplet(context.Background(), "wx0123456789abcdef", []byte("cfg"), func(s string) {
			stages = append(stages, s)
		}, nil)
		if err != nil || retryCold {
			t.Fatalf("unexpected err=%v retryCold=%v", err, retryCold)
		}
		if len(stages) < 2 || stages[len(stages)-1] != "正式版窗口已显示" {
			t.Fatalf("unexpected stages: %v", stages)
		}
	})

	t.Run("retry_cold_on_session_expired_101", func(t *testing.T) {
		lines := make(chan string, 2)
		lines <- "launch 101"
		w := &warmReleaseHost{
			input:  new(frameWriter),
			lines:  lines,
			waitCh: make(chan error, 1),
		}
		err, retryCold := w.runApplet(context.Background(), "wx0123456789abcdef", []byte("cfg"), func(string) {}, nil)
		if err == nil || !strings.Contains(err.Error(), "101") || !retryCold {
			t.Fatalf("expected retryCold on 101, got err=%v retryCold=%v", err, retryCold)
		}
	})

	t.Run("no_retry_cold_on_forbidden_301", func(t *testing.T) {
		lines := make(chan string, 2)
		lines <- "launch 301"
		w := &warmReleaseHost{
			input:  new(frameWriter),
			lines:  lines,
			waitCh: make(chan error, 1),
		}
		err, retryCold := w.runApplet(context.Background(), "wx0123456789abcdef", []byte("cfg"), func(string) {}, nil)
		if err == nil || !strings.Contains(err.Error(), "301") || retryCold {
			t.Fatalf("expected non-retryable 301, got err=%v retryCold=%v", err, retryCold)
		}
	})

	t.Run("cancel_sends_warm_close_not_shutdown", func(t *testing.T) {
		lines := make(chan string, 4)
		lines <- "launch 0"
		lines <- "visible"
		fw := new(frameWriter)
		w := &warmReleaseHost{
			input:  fw,
			lines:  lines,
			waitCh: make(chan error, 1),
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
			time.Sleep(10 * time.Millisecond)
			lines <- "closed"
		}()
		err, retryCold := w.runApplet(ctx, "wx0123456789abcdef", []byte("cfg"), func(string) {}, nil)
		if err == nil || retryCold {
			t.Fatalf("expected context cancel without retryCold, got err=%v retryCold=%v", err, retryCold)
		}
		raw := fw.Bytes()
		if len(raw) == 0 || raw[len(raw)-1] != warmOpClose {
			t.Fatalf("expected trailing warmOpClose (2), got %x", raw)
		}
	})
}

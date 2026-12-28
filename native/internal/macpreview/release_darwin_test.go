package macpreview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type frameWriter struct{ bytes.Buffer }

func (*frameWriter) Close() error                          { return nil }
func fixtureGrant(context.Context) ([]byte, string, error) { return []byte("config"), "private", nil }

func TestReleaseCallbacks(t *testing.T) {
	for _, tc := range []struct{ events, want string }{
		{"login -22", "-22"}, {"login 0\nRELEASE launch 101", "101"}, {"login 0\nRELEASE launch 0\nRELEASE closed", "窗口确认前"}, {"login 0\nRELEASE visible\nRELEASE launch 0\nRELEASE closed", ""},
		{"login 22", "重新扫码"}, {"login 0\nRELEASE launch 304", "没有启动权限"},
		{"visible\nRELEASE login 0\nRELEASE launch 0", "异常窗口通知"},
		{"launch 0", "登录成功回调"}, {"login private", "意外退出"},
	} {
		r := releaseSession{id: "wx1234567890abcdef", authorize: fixtureGrant, stage: func(stage string) {
			if strings.Contains(stage, "private") {
				t.Fatal(stage)
			}
		}}
		w := new(frameWriter)
		err := r.watch(context.Background(), 0, strings.NewReader("RELEASE waiting\nRELEASE "+tc.events+"\n"), w)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private")) {
			t.Fatal(tc.events, err)
		}
		if w.Len() != 12+18+7+6 {
			t.Fatal("invalid frame")
		}
	}
}
func TestNativeReleaseHandshake(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" || os.Getenv("WMPF_PREVIEW_ENGINE") != "wmpf" {
		t.Skip("requires signed WMPF host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	// Close before any login input is supplied.
	err := m.RunRelease(ctx, "wx0123456789abcdef", func(context.Context) ([]byte, string, error) {
		return nil, "", io.EOF
	}, func(s string) { t.Log(s) }, nil)
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestReleaseCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rd, wr := io.Pipe()
	defer rd.Close()
	defer wr.Close()
	ready := make(chan struct{})
	observed := make(chan struct{})
	r := releaseSession{
		id: "wx0123456789abcdef", authorize: func(context.Context) ([]byte, string, error) { return make([]byte, 1<<20), "fixture", nil },
		stage: func(s string) {
			if s == "正在验证扫码授权" {
				close(ready)
			}
		},
		observe: func(ctx context.Context, _ int) { <-ctx.Done(); close(observed) },
	}
	result := make(chan error, 1)
	go func() { result <- r.watch(ctx, 0, strings.NewReader("RELEASE waiting\n"), wr) }()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("missing handshake")
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("blocked startup succeeded")
		}
		select {
		case <-observed:
			t.Fatal("sampler started before login")
		default:
		}
	case <-time.After(2 * time.Second):
		t.Fatal("release did not stop")
	}
}

func TestReleaseSamplerLifecycle(t *testing.T) {
	done := make(chan struct{})
	r := releaseSession{id: "wx0123456789abcdef", authorize: fixtureGrant, stage: func(string) {},
		observe: func(ctx context.Context, pid int) {
			defer close(done)
			if pid != 42 {
				t.Error("wrong process")
			}
			<-ctx.Done()
		}}
	err := r.watch(context.Background(), 42, strings.NewReader("RELEASE waiting\nRELEASE login 0\nRELEASE launch 0\nRELEASE visible\nRELEASE closed\n"), new(frameWriter))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("sampler was not joined")
	}
}

func TestReleaseGrantOnlyAfterHandshake(t *testing.T) {
	for _, tc := range []struct {
		lines string
		calls int
	}{{"unavailable", 0}, {"disconnected", 0}, {"waiting", 1}} {
		calls := 0
		r := releaseSession{id: "wx0123456789abcdef", stage: func(string) {}, authorize: func(context.Context) ([]byte, string, error) { calls++; return nil, "", errors.New("denied") }}
		input := new(frameWriter)
		err := r.watch(context.Background(), 42, strings.NewReader("RELEASE "+tc.lines+"\n"), input)
		if err == nil || input.Len() != 0 || calls != tc.calls {
			t.Fatal(tc, err, calls, input.Len())
		}
	}
}

func TestLoginOnlyFrames(t *testing.T) {
	for _, tc := range []struct{ events, want string }{
		{"login 0\nRELEASE verified 0", ""}, {"login 0", "意外退出"}, {"verified 0", "未确认"}, {"login 0\nRELEASE verified 1", "未确认"}, {"login 22", "重新扫码"}, {"launch 0", "意外启动回调"}, {"visible", "异常窗口通知"},
	} {
		r := releaseSession{loginOnly: true, authorize: func(context.Context) ([]byte, string, error) { return nil, "fixture", nil }, stage: func(string) {}}
		w := new(frameWriter)
		err := r.watch(context.Background(), 0, strings.NewReader("RELEASE waiting\nRELEASE "+tc.events+"\n"), w)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatal(err)
		}
		if w.String() != "\x00\x00\x00\x07fixture" {
			t.Fatal("login probe must send exactly one ticket frame")
		}
	}
}

func TestLoginOnlySampling(t *testing.T) {
	for _, verified := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		reader, writer := io.Pipe()
		done := make(chan struct{})
		r := releaseSession{loginOnly: true, authorize: func(context.Context) ([]byte, string, error) { return nil, "fixture", nil }, stage: func(string) {},
			observe: func(ctx context.Context, pid int) {
				defer close(done)
				if !verified || pid != 42 {
					t.Error("sampled before verification or wrong process")
				}
				cancel()
				<-ctx.Done()
			},
		}
		go func() {
			defer writer.Close()
			code := "1"
			if verified {
				code = "0"
			}
			io.WriteString(writer, "RELEASE waiting\nRELEASE login 0\nRELEASE verified "+code+"\n")
			<-ctx.Done()
		}()
		err := r.watch(ctx, 42, reader, new(frameWriter))
		cancel()
		reader.Close()
		if verified && !errors.Is(err, context.Canceled) || !verified && (err == nil || !strings.Contains(err.Error(), "未确认")) {
			t.Fatal(err)
		}
		select {
		case <-done:
			if !verified {
				t.Fatal("started before verification")
			}
		default:
			if verified {
				t.Fatal("observer still running")
			}
		}
	}
}

package macpreview

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRuntimeVerifyCacheAndInvalidation(t *testing.T) {
	resetRuntimeVerifyCache()
	origRun := runCodesignVerify
	origNow := runtimeVerifyNow
	t.Cleanup(func() {
		runCodesignVerify = origRun
		runtimeVerifyNow = origNow
		resetRuntimeVerifyCache()
	})

	dir := t.TempDir()
	appDir := filepath.Join(dir, "WeChatAppEx.app")
	if err := os.MkdirAll(filepath.Join(appDir, "Contents/_CodeSignature"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(appDir, "Contents/MacOS"), 0o700); err != nil {
		t.Fatal(err)
	}
	crPath := filepath.Join(appDir, "Contents/_CodeSignature/CodeResources")
	if err := os.WriteFile(crPath, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "Contents/Info.plist"), []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "Contents/MacOS/WeChatAppEx"), []byte("bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	libPath := filepath.Join(dir, "WeChatAppEx Framework")
	if err := os.WriteFile(libPath, []byte("lib"), 0o700); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	now := time.Unix(1700000000, 0)
	runtimeVerifyNow = func() time.Time { return now }
	runCodesignVerify = func(ctx context.Context, app, lib string, strictOnline bool) error {
		calls.Add(1)
		return nil
	}

	// Non-strict call runs once, second hits cache.
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, false); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 verify call, got %d", calls.Load())
	}

	// Strict online check must NOT reuse a non-strict cached result.
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected strictOnline to re-verify, got %d", calls.Load())
	}

	// Strict online cache satisfies both strict and non-strict checks.
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected strict cache hit, got %d", calls.Load())
	}

	// Mutating CodeResources invalidates cache immediately.
	if err := os.WriteFile(crPath, []byte("v2-changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected re-verify after CodeResources edit, got %d", calls.Load())
	}

	// TTL expiry re-verifies.
	now = now.Add(runtimeVerifyTTL + time.Second)
	if err := verifyRuntimeBundles(context.Background(), appDir, libPath, true); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected re-verify after TTL expiry, got %d", calls.Load())
	}
}

func TestStopHostProcessGracefulAndForced(t *testing.T) {
	// Graceful exit on stdin EOF without requiring SIGTERM.
	cmd := exec.Command("/bin/sh", "-c", "read -r _ || exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	start := time.Now()
	stopHostProcess(in, cmd.Process.Pid, waitCh)
	if time.Since(start) > time.Second {
		t.Fatalf("graceful exit took too long: %v", time.Since(start))
	}

	// Unresponsive process ignoring stdin EOF gets terminated cleanly.
	cmd2 := exec.Command("/bin/sh", "-c", "trap '' TERM; sleep 30")
	cmd2.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in2, err := cmd2.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd2.Start(); err != nil {
		t.Fatal(err)
	}
	waitCh2 := make(chan error, 1)
	go func() { waitCh2 <- cmd2.Wait() }()
	stopHostProcess(in2, cmd2.Process.Pid, waitCh2)
	if syscall.Kill(-cmd2.Process.Pid, 0) == nil {
		t.Fatal("process group still alive after stopHostProcess")
	}
}

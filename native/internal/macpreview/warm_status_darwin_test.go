package macpreview

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Never let ClearReleaseCache touch a real user profile, even on platforms
// where UserHomeDir might ignore HOME.
func tempReleaseCache(tb testing.TB) string {
	tb.Helper()
	home := tb.TempDir()
	tb.Setenv("HOME", home)
	dir := releaseCacheDir()
	if rel, err := filepath.Rel(home, dir); err != nil || !filepath.IsLocal(rel) || rel == "." {
		tb.Fatalf("cache path outside test home: %q", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		tb.Fatal(err)
	}
	return dir
}

func TestWarmStatusSizeSnapshotAndClear(t *testing.T) {
	dir := tempReleaseCache(t)
	f := filepath.Join(dir, "data")
	if err := os.WriteFile(f, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := new(Manager)
	if s := m.WarmStatus(); s.CacheBytes != 3 || s.CacheHuman != "3 B" || s.Active {
		t.Fatalf("initial: %+v", s)
	}

	// Only disk usage may be reused. A newly active host must be visible
	// immediately and a clear must count actual bytes, not the snapshot.
	m.warm = &warmReleaseHost{pid: 42, inUse: true}
	if err := os.WriteFile(filepath.Join(dir, "more"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := m.WarmStatus()
	m.warm = nil
	if !s.Active || !s.InUse || s.HostPID != 42 || s.CacheBytes != 3 {
		t.Fatalf("cached: %+v", s)
	}
	if freed, err := m.ClearReleaseCache(); err != nil || freed != 6 {
		t.Fatalf("clear: freed=%d err=%v", freed, err)
	}
	if s := m.WarmStatus(); s.CacheBytes != 0 || s.CacheHuman != "0 B" || s.Active {
		t.Fatalf("after clear: %+v", s)
	}
}

func TestWarmStatusSizeExpiryAndDirectoryChange(t *testing.T) {
	dir := tempReleaseCache(t)
	m := new(Manager)
	if s := m.WarmStatus(); s.CacheBytes != 0 {
		t.Fatalf("empty: %+v", s)
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate expiry without sleeping in the test.
	releaseUsage.mu.Lock()
	releaseUsage.expires = time.Time{}
	releaseUsage.mu.Unlock()
	if s := m.WarmStatus(); s.CacheBytes != 3 {
		t.Fatalf("expired: %+v", s)
	}
	tempReleaseCache(t)
	if s := m.WarmStatus(); s.CacheBytes != 0 {
		t.Fatalf("different profile: %+v", s)
	}
}

func TestWarmStatusConcurrentClear(t *testing.T) {
	dir := tempReleaseCache(t)
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := new(Manager)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range 16 {
				if n := m.WarmStatus().CacheBytes; n != 0 && n != 3 {
					t.Errorf("unexpected bytes: %d", n)
				}
			}
		}()
	}
	close(start)
	if n, err := m.ClearReleaseCache(); err != nil || n != 3 {
		t.Errorf("clear: %d, %v", n, err)
	}
	wg.Wait()
	if n := m.WarmStatus().CacheBytes; n != 0 {
		t.Fatalf("stale bytes after concurrent clear: %d", n)
	}
}

func BenchmarkWarmStatusRepeated(b *testing.B) {
	dir := tempReleaseCache(b)
	for i := range 16 {
		sub := filepath.Join(dir, fmt.Sprint(i))
		if err := os.Mkdir(sub, 0o700); err != nil {
			b.Fatal(err)
		}
		for j := range 64 {
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprint(j)), []byte("x"), 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	m := new(Manager)
	if got := m.WarmStatus().CacheBytes; got != 1024 {
		b.Fatalf("initial size: %d", got)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := m.WarmStatus().CacheBytes; got != 1024 {
			b.Fatalf("size: %d", got)
		}
	}
}

package macpreview

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// Run alone in a fresh process. Count cache-owned bytes as well as the
// post-GC heap: neither one represents RSS of a WebKit or desktop process.
func TestCacheIdleHeapProbe(t *testing.T) {
	if os.Getenv("WMPF_TEST_IDLE_HEAP") != "1" {
		t.Skip("opt-in, takes just over three minutes")
	}
	heap := func() int64 {
		runtime.GC()
		var s runtime.MemStats
		runtime.ReadMemStats(&s)
		return int64(s.HeapAlloc)
	}
	baseline := heap()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	payload := bytes.Repeat([]byte("a"), 1<<20)
	for i := 0; i < 8; i++ {
		if err := os.WriteFile(fmt.Sprintf("%s/data%d.txt", dir, i), payload, 0600); err != nil {
			t.Fatal(err)
		}
		projectCache.store(compilerResult{key: fmt.Sprint(i), html: bytes.Repeat([]byte("h"), 4<<20)})
	}
	if _, err := walkProjectTextCached(dir, root); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	sample := func(when time.Duration, want int) {
		time.Sleep(time.Until(start.Add(when)))
		n := 0
		projectCache.mu.Lock()
		for _, entry := range projectCache.entries {
			n += cap(entry.html)
		}
		projectCache.mu.Unlock()
		projectFilesMu.Lock()
		for _, file := range projectFilesCache.files {
			n += len(file.text)
		}
		projectFilesMu.Unlock()
		t.Logf("elapsed=%s cache=%d B heap_delta=%d B", time.Since(start).Round(time.Second), n, heap()-baseline)
		if n != want {
			t.Errorf("expected %d cache bytes, got %d", want, n)
		}
	}
	sample(0, 40<<20)
	sample(12*time.Second, 32<<20)
	sample(183*time.Second, 0)
}

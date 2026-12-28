package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestLogBurstBounded(t *testing.T) {
	var gui Backend
	for i := 0; i < 3000; i++ {
		gui.logf("entry %d", i)
	}
	lines := gui.Logs()
	if len(lines) != 400 || len(gui.logSignatures) != 400 {
		t.Fatalf("retained lines=%d signatures=%d", len(lines), len(gui.logSignatures))
	}
	for i, line := range lines {
		if !strings.HasSuffix(line, fmt.Sprintf("   entry %d", 2600+i)) {
			t.Fatalf("slot %d: %q", i, line)
		}
	}
	gui.ClearLogs()
	if len(gui.Logs()) != 0 || len(gui.logSignatures) != 0 {
		t.Fatal("clear did not drop retained log state")
	}
	gui.logf("12:01:02 hello Bearer sample1")
	gui.logf("12:01:03 hello Bearer sample2")
	if lines = gui.Logs(); len(lines) != 1 || !strings.HasSuffix(lines[0], "hello Bearer ***") {
		t.Fatal("timestamp stripping or masking failed")
	}
}

// An expired duplicate may still have an older row in the ring.
func TestLogOldSlotDoesNotEvictNewerDuplicate(t *testing.T) {
	var gui Backend
	gui.logf("same")
	gui.logs[0].at = gui.logs[0].at.Add(-logSignatureWindow)
	gui.logf("same")
	for i := 0; i < logCapacity-1; i++ {
		gui.logf("new %d", i)
	}
	gui.logf("same")
	if got := gui.Logs(); len(got) != logCapacity || !strings.HasSuffix(got[0], "   same") || strings.HasSuffix(got[len(got)-1], "   same") {
		t.Fatal("overwriting an older duplicate lost deduplication")
	}
}

func BenchmarkLogBurst(b *testing.B) {
	line := strings.Repeat("x", 256)
	b.ReportAllocs()
	for b.Loop() {
		var gui Backend
		for i := 0; i < 3000; i++ {
			gui.logf("%d %s", i, line)
		}
		b.ReportMetric(float64(len(gui.logSignatures)), "keys")
	}
}

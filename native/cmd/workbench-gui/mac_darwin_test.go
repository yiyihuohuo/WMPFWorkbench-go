package main

import (
	"testing"
	"wmpfworkbench/internal/macpreview"
)

func TestMacDesktopReportsMissingComponents(t *testing.T) {
	d := &MacDesktop{preview: macpreview.New(t.TempDir(), t.TempDir())}
	if err := d.StartPreview(); err == nil {
		t.Fatal("missing runtime accepted")
	}
	if d.PreviewStatus().Running {
		t.Fatal("missing runtime shown as active")
	}
	if len(d.Logs()) == 0 {
		t.Fatal("no launch diagnostic")
	}
}

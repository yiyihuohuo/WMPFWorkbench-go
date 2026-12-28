package macpreview

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestMacDiagnosticsIsolation(t *testing.T) {
	m := New("", "")
	m.state = Status{SessionID: "private-session", AppID: "private-app", Running: true, Error: "private-error"}
	m.beginReport()
	_, w := io.Pipe()
	events := "PREVIEW stage framework\nPREVIEW arch x86_64\nPREVIEW versions 26795 1695\nPREVIEW stage private-unknown\nPREVIEW login 1\nPREVIEW applet 1\nPREVIEW stage widget\nPREVIEW ready 1 390 540 0 0 1 0\nPREVIEW failure script\n"
	err := m.watch(context.Background(), strings.NewReader(events), w, []string{"private-path"})
	w.Close()
	if err == nil {
		t.Fatal("missing script error")
	}
	m.finishReport(true)
	m.state = Status{}
	d := m.Diagnostics()
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "private") || d.State != "failed" || d.HostArchitecture != "x86_64" || d.XWeb != 26795 || d.PublicLib != 1695 || !d.ManagerV3 || d.Login != "manual" || d.Failure != "script" || len(d.Stages) < 4 {
		t.Fatalf("incorrect report %s", b)
	}
	d.Stages[0].Stage = "mutated"
	if m.Diagnostics().Stages[0].Stage == "mutated" {
		t.Fatal("mutable snapshot")
	}
	m.beginReport()
	if d := m.Diagnostics(); d.Failure != "" || d.XWeb != 0 || len(d.Stages) != 0 {
		t.Fatal("prior run leaked", d)
	}
}

func TestMacDiagnosticsMissingRuntime(t *testing.T) {
	m := New(t.TempDir(), t.TempDir())
	if err := m.Start(""); err == nil {
		t.Fatal("missing runtime")
	}
	d := m.Diagnostics()
	if d.Failure != "components" || d.State != "failed" || len(d.Stages) == 0 {
		t.Fatal(d)
	}
}

func TestMacDiagnosticsCompileFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := fakePreviewInstallation(t)
	if err := m.Start(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for m.Status().Running {
		select {
		case <-deadline:
			t.Fatal("expected compile failure")
		case <-time.After(20 * time.Millisecond):
		}
	}
	d := m.Diagnostics()
	if d.State != "failed" || d.Failure != "compile" {
		t.Fatal(d)
	}
}

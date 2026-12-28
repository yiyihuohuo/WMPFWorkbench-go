package macpreview

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSampleLaunchResultIsSeparateFromPreview(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"PREVIEW sample 8 101", "101"},
		{"PREVIEW sample 8 0", "0"},
		{"PREVIEW sample 7 101", ""},
		{"PREVIEW sample 8 bad", ""},
	} {
		m := New("", "")
		m.state = Status{BuiltIn: true, AppID: "touristappid"}
		m.control = &control{seq: 8, probeSeq: 8}
		_, w := io.Pipe()
		events := "PREVIEW applet 1\nPREVIEW ready 1 390 540 0 0 1 0\n" + tc.line + "\nPREVIEW ready 1 390 540 1 1 1 0\nPREVIEW closed\n"
		_ = m.watch(context.Background(), strings.NewReader(events), w, []string{"index", "details"})
		w.Close()
		s := m.Status()
		if !s.Ready || !s.BuiltIn || s.Route != "details" || s.SampleLaunchCode != tc.want || s.Error != "" {
			t.Fatalf("%q -> %+v", tc.line, s)
		}
	}
}

func TestSampleLaunchRequiresBuiltin(t *testing.T) {
	m := New("", "")
	m.state = Status{Ready: true, AppID: "touristappid", AppletManagerV3: true, SessionID: "sample"}
	m.control = &control{input: io.Discard}
	if _, err := m.CheckSampleLaunch(context.Background(), "sample"); err == nil || m.control.seq != 0 {
		t.Fatal("custom project sent to SDK")
	}
}

func TestNativeSampleLaunchResult(t *testing.T) {
	res := os.Getenv("WMPF_TEST_RESOURCES")
	if res == "" {
		t.Skip("requires signed native host")
	}
	m := New("/Applications/WeChat.app/Contents/MacOS", res)
	if err := m.Start(""); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	for !m.Status().Ready {
		if s := m.Status(); !s.Running || ctx.Err() != nil {
			t.Fatal(s)
		}
		time.Sleep(100 * time.Millisecond)
	}
	before := m.Status()
	if before.Engine == "webkit" {
		if before.AppletManagerV3 || m.LoginState() != "unknown" || before.SampleLaunchCode != "" {
			t.Fatal(before)
		}
		if _, err := m.CheckSampleLaunch(ctx, before.SessionID); err == nil {
			t.Fatal("WebKit accepted LaunchApplet")
		}
		t.Log("WebKit preview correctly reports no SDK")
		return
	}
	if !before.BuiltIn || before.SampleLaunchCode != "" || !before.AppletManagerV3 {
		t.Fatal(before)
	}
	s, err := m.CheckSampleLaunch(ctx, before.SessionID)
	if err != nil || s.SampleLaunchCode == "" || !s.Ready || s.WidgetID != before.WidgetID {
		t.Fatalf("no SDK callback %+v %v", m.Status(), err)
	}
	if want := os.Getenv("WMPF_TEST_ARCH"); want != "" && s.HostArchitecture != want {
		t.Fatalf("expected %s native host, got %s", want, s.HostArchitecture)
	}
	t.Logf("%s IAppletManagerV3::LaunchApplet(%s) result=%s, preview widget=%s", s.HostArchitecture, s.AppID, s.SampleLaunchCode, s.WidgetID)
	if got := m.LoginState(); got != "manual" || s.SampleLaunchCode != "101" {
		t.Fatalf("expected offline sandbox to require login, state=%s result=%s", got, s.SampleLaunchCode)
	}
	t.Logf("isolated host GetUserInfo=%s", m.LoginState())
	report := m.Diagnostics()
	if report.XWeb <= 0 || report.PublicLib <= 0 || report.HostArchitecture != s.HostArchitecture || report.SampleLaunch != "101" || !report.Embedded || report.State != "ready" {
		t.Fatal(report)
	}
	t.Logf("XWeb=%d PublicLib=%d", report.XWeb, report.PublicLib)
	if _, err = m.CheckSampleLaunch(ctx, s.SessionID); err == nil {
		t.Fatal("repeated sample launch accepted")
	}
	after, err := m.Navigate(ctx, s.SessionID, "pages/stats/stats", "switchTab")
	if err != nil || after.SampleLaunchCode != s.SampleLaunchCode || after.Route != "pages/stats/stats" || after.WidgetID != s.WidgetID {
		t.Fatal(after, err)
	}
	m.Stop()
	if d := m.Diagnostics(); d.State != "stopped" || d.XWeb != report.XWeb || d.SampleLaunch != "101" || !d.Embedded {
		t.Fatal(d)
	}
}

func TestSandboxLoginEvents(t *testing.T) {
	for _, row := range []struct{ event, want string }{
		{"0", "logged_in"}, {"1", "manual"}, {"2", "auto_required"}, {"-1", "unknown"}, {"999", "unknown"}, {"private", "unknown"},
	} {
		m := New("", "")
		_, w := io.Pipe()
		events := "PREVIEW login " + row.event + "\nPREVIEW ready 1 390 540 0 0 1 0\nPREVIEW closed\n"
		_ = m.watch(context.Background(), strings.NewReader(events), w, []string{"home"})
		w.Close()
		if got := m.LoginState(); got != row.want {
			t.Fatalf("event %s: %v", row.event, got)
		}
		m.state = Status{}
		if got := m.LoginState(); got != "unknown" {
			t.Fatal("cached previous sandbox state", got)
		}
	}
}

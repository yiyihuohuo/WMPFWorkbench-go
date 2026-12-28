package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMacCaptureCommand(t *testing.T) {
	path := "/private/tmp/wmpf-tap-123"
	for _, tc := range []struct {
		dir, user string
		pid       int
	}{
		{"/tmp/a", "test", 42}, {path + ";x", "test", 42}, {path, "root", 42}, {path, "-a", 42}, {path, "a' b", 42}, {path, "test", 0},
	} {
		if _, err := scopedCaptureCommand(tc.dir, tc.user, false, []int{tc.pid}); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
	for _, local := range []bool{true, false} {
		cmd, err := scopedCaptureCommand(path, "test", local, []int{42, 52})
		if err != nil || !strings.Contains(cmd, "/usr/sbin/tcpdump ") || !strings.Contains(cmd, "'-Z' 'test'") || !strings.Contains(cmd, "'(pid=42 or pid=52)'") || strings.Contains(cmd, "pktap,lo0") != local || strings.Contains(cmd, "'-w'") {
			t.Fatal(cmd, err)
		}
	}
}

func TestMacCaptureRelay(t *testing.T) {
	for _, tc := range []struct{ name, child string }{
		{"term", "/bin/sh -c 'echo ready; exec /bin/sleep 10'"},
		{"ignore_term", "/bin/sh -c 'trap \"\" TERM INT; echo ready; exec /bin/sleep 10'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, e := newCaptureRelay()
			if e != nil {
				t.Fatal(e)
			}
			defer r.close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// Run the real pipe, relay and watchdog at normal user privileges.
			command := relayCommand(r.dir, tc.child)
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
			cmd.WaitDelay = time.Second
			var diag strings.Builder
			cmd.Stderr = &diag
			if e = cmd.Start(); e != nil {
				t.Fatal(e)
			}
			dl, _ := ctx.Deadline()
			r.control.SetDeadline(dl)
			r.data.SetDeadline(dl)
			ctl, e := acceptRelay(r.control, uint32(os.Getuid()))
			if e != nil {
				t.Fatal(e)
			}
			defer ctl.Close()
			data, e := acceptRelay(r.data, uint32(os.Getuid()))
			if e != nil {
				t.Fatal(e)
			}
			defer data.Close()
			data.SetDeadline(dl)
			fmt.Fprintln(ctl, "start")
			line, e := bufio.NewReader(data).ReadString('\n')
			if e != nil || line != "ready\n" {
				t.Fatal(line, e)
			}
			ctl.Close()
			data.Close()
			if e = cmd.Wait(); e != nil || ctx.Err() != nil {
				t.Fatal(e, ctx.Err(), diag.String())
			}
			r.close()
			if _, e = os.Stat(r.dir); !os.IsNotExist(e) {
				t.Fatal("relay directory left behind")
			}
		})
	}
}
func TestMacCapturePeer(t *testing.T) {
	r, e := newCaptureRelay()
	if e != nil {
		t.Fatal(e)
	}
	defer r.close()
	c, e := net.Dial("unix", r.dir+"/control")
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	if _, e = acceptRelay(r.control, uint32(os.Getuid()+1)); e == nil {
		t.Fatal("foreign peer accepted")
	}
}

// Explicitly opt in at a logged-in Mac desktop. Never show a system password
// dialog during ordinary tests, CI, or release verification.
func TestMacTemporaryPacketPermission(t *testing.T) {
	if os.Getenv("WMPF_TEST_LOCAL_PACKET_DIALOG") != "1" {
		t.Skip("requires interactive system authorization")
	}
	d := new(MacDesktop)
	d.backend.ctx = context.Background()
	if e := d.NetworkSelfCheck(true); e != nil {
		t.Fatal(e)
	}
	defer d.StopOnline()
	last := ""
	for d.OnlineStatus().Busy {
		p := d.OnlineStatus()
		if p.PacketStatus != last {
			last = p.PacketStatus
			t.Log(last)
		}
		time.Sleep(100 * time.Millisecond)
	}
	p := d.OnlineStatus()
	t.Log(p.Stage, p.PacketStatus, "packet count", p.PacketCount)
	if !p.SelfCheck || p.PacketCount == 0 || !strings.Contains(p.Stage, "连接统计正常") {
		t.Fatal("no verified loopback packets")
	}
	for _, row := range p.Packets {
		if !strings.HasPrefix(row.Remote, "127.0.0.1:") {
			t.Fatal("unexpected endpoint")
		}
	}
}

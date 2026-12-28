package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Synthetic Ethernet frames in a pcapng section with Apple process metadata.
// Deliberately use two process IDs to check the system filter independently
// from our parser. No live interface or account is used here.
func packetFixture(pid int) []byte {
	var capture bytes.Buffer
	le := binary.LittleEndian
	block := func(kind uint32, body []byte) {
		n := uint32(len(body) + 12)
		binary.Write(&capture, le, []uint32{kind, n})
		capture.Write(body)
		binary.Write(&capture, le, n)
	}
	words := func(v ...uint32) []byte {
		var b bytes.Buffer
		binary.Write(&b, le, v)
		return b.Bytes()
	}
	block(0x0a0d0d0a, words(0x1a2b3c4d, 1, 0xffffffff, 0xffffffff))
	block(1, words(1, 65535, 0x00030002, 0x306e65, 0))
	for _, id := range []uint32{uint32(pid), uint32(pid + 100000)} {
		block(0x80000001, words(id, 0x00040002, 0x74736574, 0))
	}
	for proc := uint32(0); proc < 2; proc++ {
		for dir := uint32(1); dir <= 2; dir++ {
			for _, proto := range []byte{6, 17} {
				trans := []byte{0xcc, 0xee, 1, 187, 0, 12, 0, 0}
				if proto == 6 {
					trans = []byte{0xcc, 0xee, 1, 187, 0, 0, 0, 1, 0, 0, 0, 2, 0x50, 0x10, 0, 128, 0, 0, 0, 0}
				}
				header := []byte{0x45, 0, 0, byte(24 + len(trans)), 0, 0, 0, 0, 64, proto, 0, 0, 192, 0, 2, 1, 198, 51, 100, 2}
				frame := append(make([]byte, 12), 8, 0)
				frame = append(frame, header...)
				frame = append(frame, trans...)
				frame = append(frame, []byte("data")...)
				n := uint32(len(frame))
				body := append(words(0, 400000, 1234, n, n), frame...)
				body = append(body, 0, 0)
				body = append(body, words(0x00040002, dir, 0x00048001, proc, 0)...)
				block(6, body)
			}
		}
	}
	return capture.Bytes()
}

func TestMacOnlinePacketFilter(t *testing.T) {
	pid := os.Getpid()
	pids := []int{pid}
	args, err := packetArgs(pids)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.pcapng")
	if err := os.WriteFile(path, packetFixture(pid), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/usr/sbin/tcpdump", append([]string{"-r", path}, args...)...)
	var diag bytes.Buffer
	cmd.Stderr = &diag
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err, diag.String())
	}
	if bytes.Count(raw, []byte("\n")) != 4 || bytes.Contains(raw, []byte(fmt.Sprintf("proc %d,", pid+100000))) {
		t.Fatalf("system filter failed: %s", raw)
	}
	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	j := new(onlineJob)
	if err = j.readPackets(bytes.NewReader(raw), group, pids); err != nil {
		t.Fatal(err)
	}
	if j.panel.PacketCount != 4 {
		t.Fatalf("rows missing: %s", raw)
	}
	for i, p := range j.panel.Packets {
		if p.PayloadBytes != 4 || p.PID != pid || p.Protocol != []string{"tcp4", "udp4"}[i%2] || p.Direction != []string{"in", "out"}[i/2] {
			t.Fatal(p)
		}
		if p.Direction == "in" && p.Remote != "192.0.2.1:52462" || p.Direction == "out" && p.Remote != "198.51.100.2:443" {
			t.Fatal(p)
		}
	}
	for _, bad := range [][]int{nil, {0}, {pid, -1}} {
		if _, err = packetArgs(bad); err == nil {
			t.Fatal("unsafe PID selection")
		}
	}
	if err = j.readPackets(bytes.NewReader(raw), group+1, pids); err != nil || j.panel.PacketCount != 4 {
		t.Fatal("foreign group recorded")
	}
}
func TestMacOnlinePacketPrivacy(t *testing.T) {
	s := "1717986918.401234 (proc 1234, out) IP6 2001:db8::1.54321 > 2001:db8::2.443: tcp 16"
	p, ok := parsePacket(s, []int{1234})
	if !ok || p.Remote != "[2001:db8::2]:443" {
		t.Fatal(p)
	}
	for _, other := range []string{s + " body", strings.Replace(s, "1234,", "1235,", 1), strings.Replace(s, "(proc 1234, out)", "", 1)} {
		if _, ok := parsePacket(other, []int{1234}); ok {
			t.Fatal("unscoped data accepted")
		}
	}
	d := new(MacDesktop)
	d.online.panel = OnlinePanel{AppID: "private", Folder: "private", Stage: "private", Capture: "private", PacketStatus: "private"}
	if _, err := d.OnlineStatus().networkJSON(); err == nil {
		t.Fatal("empty export")
	}
	for i := 0; i < 130; i++ {
		p.Time = strconv.Itoa(i)
		d.online.addPacket(p)
	}
	panel := d.OnlineStatus()
	if len(panel.Packets) != 128 || panel.Packets[0].Time != "2" || panel.PacketCount != 130 {
		t.Fatal("incorrect retention")
	}
	b, err := panel.networkJSON()
	if err != nil || strings.Contains(string(b), "private") || !strings.Contains(string(b), "[2001:db8::2]:443") {
		t.Fatal("unsafe export", err)
	}
	panel.Packets[0].Time = "changed"
	if d.OnlineStatus().Packets[0].Time != "2" {
		t.Fatal("shared packet state")
	}
}

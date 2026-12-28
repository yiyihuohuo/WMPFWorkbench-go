package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// PacketSample stores the length reported by tcpdump, not a raw frame.
type PacketSample struct {
	Seq                               uint64
	Time, Protocol, Remote, Direction string
	PID, PayloadBytes                 int
}

// Use only numeric endpoints and known fields. Reject unrecognized output,
// including output without process attribution or with extra protocol data.
var packetLine = regexp.MustCompile(`^([0-9]{1,11})\.([0-9]{6}) \(proc ([0-9]+), (in|out)\) (IP6?) ([0-9a-fA-F:.]+)\.([0-9]+) > ([0-9a-fA-F:.]+)\.([0-9]+): (tcp |UDP, length )([0-9]+)$`)

func parsePacket(line string, pids []int) (PacketSample, bool) {
	match := packetLine.FindStringSubmatch(line)
	if match == nil {
		return PacketSample{}, false
	}
	pid, err := strconv.Atoi(match[3])
	if err != nil || pid <= 1 || !slices.Contains(pids, pid) {
		return PacketSample{}, false
	}
	size, err := strconv.ParseUint(match[11], 10, 16)
	if err != nil {
		return PacketSample{}, false
	}
	index := 8
	if match[4] == "in" {
		index = 6
	}
	ip := net.ParseIP(match[index])
	port, err := strconv.ParseUint(match[index+1], 10, 16)
	if ip == nil || err != nil || port == 0 {
		return PacketSample{}, false
	}
	sec, _ := strconv.ParseInt(match[1], 10, 64)
	us, _ := strconv.ParseInt(match[2], 10, 64)
	protocol := "tcp"
	if match[10] == "UDP, length " {
		protocol = "udp"
	}
	if match[5] == "IP6" {
		protocol += "6"
	} else {
		protocol += "4"
	}
	return PacketSample{Time: time.Unix(sec, us*1000).Format("15:04:05.000000"), PID: pid, Direction: match[4], Protocol: protocol, Remote: net.JoinHostPort(ip.String(), match[index+1]), PayloadBytes: int(size)}, true
}

// Apple packet metadata filters are mandatory. The UI cannot specify a PID,
// filter, interface or file. No raw output is written to disk.
func packetArgs(pids []int) ([]string, error) {
	if len(pids) == 0 || len(pids) > 128 {
		return nil, errors.New("无有效宿主进程组")
	}
	terms := make([]string, len(pids))
	for i, pid := range pids {
		if pid <= 1 {
			return nil, errors.New("无效的宿主进程")
		}
		terms[i] = "pid=" + strconv.Itoa(pid)
	}
	return []string{"-nn", "-q", "-tt", "-K", "-l", "--apple-md-print", "PD", "--apple-md-filter", "(" + strings.Join(terms, " or ") + ")", "(tcp or udp)"}, nil
}

func (j *onlineJob) packetStatus(s string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.panel.PacketStatus = s
	j.emitDirtyLocked(true)
}

func (j *onlineJob) addPacket(p PacketSample) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.panel.PacketCount++
	p.Seq = j.panel.PacketCount
	j.panel.PacketStatus = "正在逐包记录"
	if len(j.panel.Packets) == 128 {
		copy(j.panel.Packets, j.panel.Packets[1:])
		j.panel.Packets = j.panel.Packets[:127]
	}
	j.panel.Packets = append(j.panel.Packets, p)
	j.emitDirtyLocked(false)
}

func (j *onlineJob) readPackets(r io.Reader, leader int, pids []int) error {
	return j.scanPackets(r, leader, pids, nil)
}

func (j *onlineJob) scanPackets(r io.Reader, leader int, pids []int, onLine func(string) bool) error {
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		if onLine != nil && onLine(scan.Text()) {
			return errors.New("系统采集未就绪")
		}
		row, ok := parsePacket(scan.Text(), pids)
		if !ok {
			continue
		}
		// A child may have exited between the process snapshot and this packet.
		if g, err := syscall.Getpgid(row.PID); err == nil && g == leader {
			j.addPacket(row)
		}
	}
	return scan.Err()
}

func (j *onlineJob) packetRun(ctx context.Context, leader int, pids []int) string {
	args, err := packetArgs(pids)
	if err != nil {
		return "没有可记录的宿主进程"
	}
	device := "pktap"
	if j.panel.SelfCheck {
		device = "pktap,lo0"
	}
	args = append([]string{"-p", "-i", device, "-s", "256"}, args...)
	cmd := exec.CommandContext(ctx, "/usr/sbin/tcpdump", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	var diag bytes.Buffer
	cmd.Stderr = &diag
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return "无法启动系统抓包工具"
	}
	j.packetStatus("正在等待有进程标记的数据包")
	if err = j.readPackets(pipe, leader, pids); err != nil {
		cmd.Process.Kill()
	}
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return ""
	}
	if strings.Contains(diag.String(), "Operation not permitted") || strings.Contains(diag.String(), "Permission denied") || strings.Contains(diag.String(), "permission to capture") {
		return "系统未授予逐包抓取权限，仍可查看连接统计"
	}
	return "逐包记录不可用，仍可查看连接统计"
}

// Replace the exact PID filter when the host spawns or closes a helper.
// Permission failures end packet capture for this session without elevation.
func (j *onlineJob) observePackets(ctx context.Context, leader int) {
	if j.ready != nil {
		// A temporary grant is valid for one snapshot. Never re-prompt for
		// new children or silently widen the authorized filter.
		defer j.signalCapture()
		// For formal launch, wait briefly until LaunchApplet accepts so late
		// renderer children (WeApp.app) join the single PID snapshot too.
		j.mu.Lock()
		lr := j.launchReady
		j.mu.Unlock()
		if lr != nil {
			j.packetStatus("正在等待小程序渲染进程就绪以便纳入逐包过滤")
			wait := time.NewTimer(4 * time.Second)
			select {
			case <-lr:
				wait.Stop()
				grace := time.NewTimer(250 * time.Millisecond)
				select {
				case <-grace.C:
				case <-ctx.Done():
					grace.Stop()
					return
				}
			case <-wait.C:
			case <-ctx.Done():
				wait.Stop()
				return
			}
		}
		pids := groupPIDs(ctx, leader)
		if len(pids) == 0 {
			j.packetStatus("没有可记录的宿主进程")
			return
		}
		j.packetStatus(j.adminPackets(ctx, leader, pids))
		return
	}
	var active []int
	var stop context.CancelFunc
	var done chan string
	finish := func() {
		if stop != nil {
			stop()
			<-done
			stop = nil
			done = nil
		}
	}
	defer finish()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		pids := groupPIDs(ctx, leader)
		slices.Sort(pids)
		if !slices.Equal(pids, active) {
			finish()
			active = pids
			if len(active) > 0 {
				runCtx, cancel := context.WithCancel(ctx)
				stop = cancel
				result := make(chan string, 1)
				done = result
				go func(targets []int) { result <- j.packetRun(runCtx, leader, targets) }(pids)
			}
		}
		select {
		case reason := <-done:
			stop()
			stop = nil
			if reason != "" {
				j.packetStatus(reason)
			} else {
				j.packetStatus("逐包记录已结束")
			}
			return
		case <-ctx.Done():
			finish()
			j.packetStatus("逐包记录已结束")
			return
		case <-ticker.C:
		}
	}
}

// The export deliberately omits AppID, session parameters, status text,
// account details, project paths and output folders.
func (p OnlinePanel) networkJSON() ([]byte, error) {
	if len(p.Connections)+len(p.Packets) == 0 {
		return nil, errors.New("暂无可导出的网络记录")
	}
	return json.MarshalIndent(map[string]any{
		"loopback_self_check":    p.SelfCheck,
		"exported_at":            time.Now().Format(time.RFC3339),
		"connections_cumulative": p.Connections, "packets": p.Packets, "observed_packets": p.PacketCount,
	}, "", "  ")
}

func (d *MacDesktop) ExportNetworkSamples() (string, error) {
	data, err := d.OnlineStatus().networkJSON()
	if err != nil {
		return "", err
	}
	dest, err := runtime.SaveFileDialog(d.backend.ctx, runtime.SaveDialogOptions{
		Title: "导出网络记录（包含远端 IP 和端口）", DefaultFilename: "wmpf-network-" + time.Now().Format("20060102-150405") + ".json",
		Filters: []runtime.FileFilter{{DisplayName: "网络记录", Pattern: "*.json"}},
	})
	if err != nil || dest == "" {
		return "", err
	}
	if !strings.HasSuffix(strings.ToLower(dest), ".json") {
		return "", errors.New("请使用 .json 扩展名")
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", errors.New("无法创建文件，请选择新的文件名")
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		os.Remove(dest)
		return "", errors.New("无法写入网络记录")
	}
	return dest, nil
}

package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Samples are per socket, cumulative since it opened. Keep no DNS names,
// request bodies, cookies, local addresses, or unrelated process information.
type ConnectionSample struct {
	Time, Protocol, Remote string
	PID                    int
	Received, Sent         uint64
	FirstSeen              string    `json:",omitempty"`
	Samples                int       `json:",omitempty"`
	RxRateKB               float64   `json:",omitempty"`
	TxRateKB               float64   `json:",omitempty"`
	lastAt                 time.Time `json:"-"`
}

func groupPIDs(_ context.Context, leader int) []int {
	if leader <= 1 {
		return nil
	}
	group, err := syscall.Getpgid(leader)
	if err != nil || group != leader {
		return nil
	}
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", leader)
	if err != nil {
		return nil
	}
	pids := make([]int, 0, len(procs))
	for i := range procs {
		n := int(procs[i].Proc.P_pid)
		if n <= 1 {
			continue
		}
		if g, e := syscall.Getpgid(n); e == nil && g == leader {
			pids = append(pids, n)
		}
	}
	return pids
}

func socketSnapshot(ctx context.Context, pids []int) ([]ConnectionSample, error) {
	args := []string{"-n", "-x", "-L", "1", "-J", "state,bytes_in,bytes_out"}
	selected := map[int]bool{}
	for _, pid := range pids {
		if pid <= 1 {
			continue
		}
		args = append(args, "-p", strconv.Itoa(pid))
		selected[pid] = true
	}
	if len(selected) == 0 {
		return nil, errors.New("没有可采样的宿主进程")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/nettop", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	b, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseSockets(string(b), selected)
}

func parseSockets(raw string, selected map[int]bool) ([]ConnectionSample, error) {
	reader := csv.NewReader(strings.NewReader(raw))
	rows, err := reader.ReadAll()
	if err != nil || len(rows) == 0 {
		return nil, errors.New("无法读取网络统计")
	}
	index := map[string]int{}
	for i, k := range rows[0] {
		index[k] = i
	}
	if index["bytes_in"] == 0 || index["bytes_out"] == 0 {
		return nil, errors.New("缺少字节统计")
	}
	now := time.Now().Format("15:04:05")
	var result []ConnectionSample
	var pid int
	for _, row := range rows[1:] {
		local, remote, ok := strings.Cut(row[0], "<->")
		if !ok {
			pid = 0
			if i := strings.LastIndexByte(local, '.'); i > 0 {
				pid, _ = strconv.Atoi(local[i+1:])
			}
			continue
		}
		if !selected[pid] {
			continue
		}
		proto, _, _ := strings.Cut(local, " ")
		switch proto {
		case "tcp4", "tcp6", "udp4", "udp6":
		default:
			continue
		}
		host, port, e := net.SplitHostPort(remote)
		if e != nil && strings.HasSuffix(proto, "6") {
			// nettop uses an unbracketed IPv6 address with a dot before the port.
			if i := strings.LastIndexByte(remote, '.'); i > 0 {
				host, port = remote[:i], remote[i+1:]
			}
		}
		ip := net.ParseIP(strings.SplitN(host, "%", 2)[0])
		n, e := strconv.ParseUint(port, 10, 16)
		if ip == nil || e != nil || n == 0 {
			continue
		}
		rx, e1 := strconv.ParseUint(row[index["bytes_in"]], 10, 64)
		tx, e2 := strconv.ParseUint(row[index["bytes_out"]], 10, 64)
		if e1 != nil || e2 != nil || (rx == 0 && tx == 0) {
			continue
		}
		result = append(result, ConnectionSample{
			Time:      now,
			Protocol:  proto,
			Remote:    net.JoinHostPort(ip.String(), port),
			PID:       pid,
			Received:  rx,
			Sent:      tx,
			FirstSeen: now,
			Samples:   1,
		})
		if len(result) == 128 {
			break
		}
	}
	return result, nil
}

func (j *onlineJob) recordFlowSamples(rows []ConnectionSample, err error) {
	j.mu.Lock()
	if err != nil {
		j.panel.Capture = "无法读取当前宿主网络统计"
		j.emitDirtyLocked(false)
		j.mu.Unlock()
		return
	}
	j.panel.Capture = "按连接原地聚合（约 1.5 秒/次）· 最多 128 条独立连接 · 含实时速率"
	if len(rows) > 0 {
		now := time.Now()
		existing := j.panel.Connections
		for _, row := range rows {
			found := -1
			for i := range existing {
				if existing[i].PID == row.PID && existing[i].Protocol == row.Protocol && existing[i].Remote == row.Remote {
					found = i
					break
				}
			}
			if found >= 0 {
				prev := existing[found]
				dt := now.Sub(prev.lastAt).Seconds()
				rxRate, txRate := 0.0, 0.0
				if dt > 0.1 {
					if row.Received >= prev.Received {
						rxRate = float64(row.Received-prev.Received) / 1024.0 / dt
					}
					if row.Sent >= prev.Sent {
						txRate = float64(row.Sent-prev.Sent) / 1024.0 / dt
					}
				}
				if row.Received < prev.Received {
					row.Received = prev.Received
				}
				if row.Sent < prev.Sent {
					row.Sent = prev.Sent
				}
				if prev.FirstSeen != "" {
					row.FirstSeen = prev.FirstSeen
				} else {
					row.FirstSeen = prev.Time
				}
				row.Samples = prev.Samples + 1
				row.RxRateKB = float64(int(rxRate*10+0.5)) / 10.0
				row.TxRateKB = float64(int(txRate*10+0.5)) / 10.0
				row.lastAt = now
				// Move most recently updated connection to the top.
				copy(existing[1:found+1], existing[:found])
				existing[0] = row
			} else {
				if row.FirstSeen == "" {
					row.FirstSeen = row.Time
				}
				if row.Samples <= 0 {
					row.Samples = 1
				}
				row.lastAt = now
				existing = append([]ConnectionSample{row}, existing...)
			}
		}
		if len(existing) > 128 {
			existing = existing[:128]
		}
		j.panel.Connections = existing
		j.panel.FlowRev++
		j.emitDirtyLocked(false)
	}
	j.mu.Unlock()
}

// The SDK host owns a new process group. Discovery uses in-process sysctl
// (zero pgrep forks) and targeted one-shot `nettop -L 1 -p` (~12ms, <0.8% CPU),
// avoiding macOS `nettop -L 0` continuous-mode 140%+ CPU spin bugs.
func (j *onlineJob) observe(ctx context.Context, leader int) {
	interval := 1500 * time.Millisecond
	if j.panel.SelfCheck {
		interval = 600 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		pids := groupPIDs(ctx, leader)
		if len(pids) > 0 {
			sampleCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			rows, err := socketSnapshot(sampleCtx, pids)
			cancel()
			if ctx.Err() != nil {
				return
			}
			j.recordFlowSamples(rows, err)
		} else if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (j *onlineJob) observeNetwork(ctx context.Context, leader int) {
	done := make(chan struct{})
	go func() { defer close(done); j.observePackets(ctx, leader) }()
	j.observe(ctx, leader)
	<-done
}

// Use a dedicated short-lived process for the local check so no other
// workbench traffic (including account service requests) is selected.
func (d *MacDesktop) NetworkSelfCheck(temporary bool) error {
	return d.startJob(OnlinePanel{SelfCheck: true, temporaryGrant: temporary, Stage: "正在检查本机回环连接…"}, d.online.checkLoopback)
}

func (j *onlineJob) checkLoopback(parent context.Context) (string, string, error) {
	limit := 8 * time.Second
	if j.ready != nil {
		limit = 110 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", "", errors.New("无法创建本机回环连接")
	}
	defer l.Close()
	server := &http.Server{ReadHeaderTimeout: 2 * time.Second, MaxHeaderBytes: 4096, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/check" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", "4096")
		for i := 0; i < 4; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(450 * time.Millisecond):
			}
			if _, err := w.Write(make([]byte, 1024)); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	})}
	go server.Serve(l)
	defer server.Close()
	cmd := exec.CommandContext(ctx, "/usr/bin/curl", "--disable", "--noproxy", "*", "--silent", "--fail", "--max-time", "6", "http://"+l.Addr().String()+"/check")
	if j.ready != nil {
		// Keep the test PID stable through the prompt and defer even the
		// first SYN until tcpdump confirms the interface is ready.
		cmd = exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", `read -r go && [ "$go" = start ] && exec "$@"`, "gate"}, cmd.Args...)...)
	}
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var response bytes.Buffer
	cmd.Stdout = &response
	gate, err := cmd.StdinPipe()
	if err != nil {
		return "", "", errors.New("无法准备回环测试")
	}
	defer gate.Close()
	if cmd.Start() != nil {
		return "", "", errors.New("无法启动回环测试")
	}
	done := make(chan struct{})
	go func() { defer close(done); j.observeNetwork(ctx, cmd.Process.Pid) }()
	if j.ready != nil {
		j.stage("正在等待逐包记录权限")
		select {
		case <-j.ready:
		case <-ctx.Done():
		}
		j.stage("正在验证本机回环传输")
		gate.Write([]byte("start\n"))
	}
	gate.Close()
	err = cmd.Wait()
	cancel()
	<-done
	if err != nil || response.Len() != 4096 {
		return "", "", errors.New("本机回环传输未完成")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, row := range j.panel.Connections {
		if row.PID == cmd.Process.Pid && row.Remote == l.Addr().String() && row.Received > 0 {
			return "", "自检完成 · 本机传输 4096 字节，连接统计正常", nil
		}
	}
	return "", "", errors.New("本机传输成功，但未捕获该连接的统计信息")
}

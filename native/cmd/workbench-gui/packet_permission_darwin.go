package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Standard Additions presents macOS's own authentication dialog. Only the
// fixed system-tool pipeline below runs with privileges. No shell input,
// executable, interface, path or filter can be supplied by the web view.
const captureAuthorization = `on run argv
try
 do shell script (item 1 of argv) with administrator privileges with prompt "小程序工作台请求本次逐包记录权限。仅记录测试进程的 TCP/UDP 元数据，停止任务后结束。"
on error number n
 if n is -128 then return "cancelled"
 return "failed"
end try
return "done"
end run`

var captureDirPattern = regexp.MustCompile(`^/private/tmp/wmpf-tap-[0-9]+$`)
var captureUserPattern = regexp.MustCompile(`^[A-Za-z_][a-zA-Z0-9._-]{0,63}$`)

// The private control socket carries only a start signal followed by EOF.
// No writes to privileged filesystem paths. The shell's job reference can
// only terminate its own child. A lost controller also stops an idle capture.
func scopedCaptureCommand(dir, username string, loopback bool, pids []int) (string, error) {
	if !captureDirPattern.MatchString(dir) || !captureUserPattern.MatchString(username) || username == "root" {
		return "", errors.New("无效的采集环境")
	}
	args, err := packetArgs(pids)
	if err != nil {
		return "", err
	}
	device := "pktap"
	if loopback {
		device = "pktap,lo0"
	}
	args = append([]string{"-p", "-i", device, "-Z", username, "-s", "512", "--immediate-mode"}, args...)
	return relayCommand(dir, "/usr/sbin/tcpdump '"+strings.Join(args, "' '")+"'"), nil
}

func relayCommand(dir, command string) string {
	return fmt.Sprintf(`export LC_ALL=C
/usr/bin/nc -d -w 1800 -U %s/control | (
 IFS= read -r start && [ "$start" = start ] || exit 1
 %s </dev/null 2>&1 &
 child=$!
 IFS= read -r stop
 kill -TERM %%1 2>/dev/null
 /bin/sleep 0.2
 kill -KILL %%1 2>/dev/null
 wait "$child" 2>/dev/null
) | /usr/bin/nc -U %s/data >/dev/null`, dir, command, dir)
}

func acceptRelay(l *net.UnixListener, uid uint32) (*net.UnixConn, error) {
	c, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	raw, err := c.SyscallConn()
	allowed := false
	if err == nil {
		err = raw.Control(func(fd uintptr) {
			cred, e := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
			allowed = e == nil && cred.Uid == uid
		})
	}
	if err != nil || !allowed {
		c.Close()
		return nil, errors.New("无法确认采集进程身份")
	}
	return c, nil
}

type captureRelay struct {
	dir           string
	control, data *net.UnixListener
}

func newCaptureRelay() (*captureRelay, error) {
	dir, err := os.MkdirTemp("/private/tmp", "wmpf-tap-")
	if err != nil {
		return nil, err
	}
	r := &captureRelay{dir: dir}
	r.control, err = net.ListenUnix("unix", &net.UnixAddr{Name: dir + "/control", Net: "unix"})
	if err == nil {
		r.data, err = net.ListenUnix("unix", &net.UnixAddr{Name: dir + "/data", Net: "unix"})
	}
	if err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}
func (r *captureRelay) close() {
	if r.control != nil {
		r.control.Close()
	}
	if r.data != nil {
		r.data.Close()
	}
	os.Remove(r.dir)
}

func (j *onlineJob) adminPackets(ctx context.Context, leader int, pids []int) string {
	const failure = "临时采集未启动，仍可查看连接统计"
	u, err := user.Current()
	if err != nil || os.Getuid() == 0 {
		return failure
	}
	relay, err := newCaptureRelay()
	if err != nil {
		return failure
	}
	defer relay.close()
	command, err := scopedCaptureCommand(relay.dir, u.Username, j.panel.SelfCheck, pids)
	if err != nil {
		return failure
	}
	j.packetStatus("请在 macOS 系统窗口中确认本次逐包记录")
	cmd := exec.Command("/usr/bin/osascript", "-e", captureAuthorization, "--", command)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	var result strings.Builder
	cmd.Stdout = &result
	cmd.WaitDelay = time.Second
	if cmd.Start() != nil {
		return failure
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done); relay.control.Close(); relay.data.Close() }()
	defer func() {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	}()
	setup, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stop := context.AfterFunc(setup, func() { relay.control.Close(); relay.data.Close() })
	defer stop()
	ctl, err := acceptRelay(relay.control, 0)
	if err != nil {
		select {
		case <-done:
			if strings.TrimSpace(result.String()) == "cancelled" {
				return "已取消临时授权，仍可查看连接统计"
			}
		default:
		}
		if setup.Err() != nil {
			return "临时授权已超时或停止"
		}
		return failure
	}
	defer ctl.Close()
	data, err := acceptRelay(relay.data, 0)
	if err != nil {
		return failure
	}
	defer data.Close()
	stop()
	if setup.Err() != nil {
		return failure
	}
	// Recheck group ownership after waiting for the user. Never use stale PIDs.
	current := groupPIDs(ctx, leader)
	if !slices.Contains(current, leader) {
		return failure
	}
	for _, pid := range pids {
		if !slices.Contains(current, pid) {
			return "宿主进程已变化，请重新开始采集"
		}
	}
	if _, err = io.WriteString(ctl, "start\n"); err != nil {
		return failure
	}
	end := context.AfterFunc(ctx, func() { ctl.Close(); data.Close() })
	defer end()
	data.SetReadDeadline(time.Now().Add(8 * time.Second))
	j.packetStatus("正在等待系统采集接口就绪")
	ready := false
	err = j.scanPackets(data, leader, pids, func(line string) bool {
		if !ready && strings.Contains(line, "listening on ") {
			ready = true
			data.SetReadDeadline(time.Time{})
			j.packetStatus("临时授权已生效，等待宿主数据包")
			j.signalCapture()
		}
		return false
	})
	if ctx.Err() != nil {
		return "逐包记录已结束"
	}
	if !ready || err != nil {
		return "系统未能开启临时采集，请检查授权与接口"
	}
	return "本次授权采集已结束"
}

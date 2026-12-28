package macpreview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const runtimeVerifyTTL = 30 * time.Minute

type runtimeVerifyKey struct {
	appReal      string
	libReal      string
	appStamp     string
	libStamp     string
	strictOnline bool
}

var (
	runtimeVerifyMu    sync.Mutex
	runtimeVerifyCache = map[runtimeVerifyKey]time.Time{}
	runtimeVerifyNow   = time.Now
	runCodesignVerify  = defaultCodesignVerify
)

func resetRuntimeVerifyCache() {
	runtimeVerifyMu.Lock()
	runtimeVerifyCache = map[runtimeVerifyKey]time.Time{}
	runtimeVerifyMu.Unlock()
}

func defaultCodesignVerify(ctx context.Context, app, lib string, strictOnline bool) error {
	for i, p := range []string{app, lib} {
		args := []string{"--verify", "--strict"}
		if strictOnline {
			// A valid ad-hoc signature alone is insufficient for a runtime
			// that receives an account grant (including WMPF_RUNTIME_DIR).
			identifiers := [2]string{"com.tencent.flue.WeChatAppEx", "com.tencent.flue.framework"}
			requirement := `-R=anchor apple generic and certificate leaf[subject.OU] = "5A4RE8SF68" and identifier "` + identifiers[i] + `"`
			args = append(args, "--all-architectures", requirement)
		}
		if err := exec.CommandContext(ctx, "/usr/bin/codesign", append(args, p)...).Run(); err != nil {
			return fmt.Errorf("微信运行时签名验证失败 · %w", err)
		}
	}
	return nil
}

func verifyRuntimeBundles(ctx context.Context, app, lib string, strictOnline bool) error {
	key, ok := buildRuntimeVerifyKey(app, lib, strictOnline)
	now := runtimeVerifyNow()
	if ok {
		runtimeVerifyMu.Lock()
		if ts, hit := runtimeVerifyCache[key]; hit && now.Sub(ts) >= 0 && now.Sub(ts) < runtimeVerifyTTL {
			runtimeVerifyMu.Unlock()
			return nil
		}
		// A strictOnline verification strictly dominates a non-strict check for the exact same bundle fingerprint.
		if !strictOnline {
			strictKey := key
			strictKey.strictOnline = true
			if ts, hit := runtimeVerifyCache[strictKey]; hit && now.Sub(ts) >= 0 && now.Sub(ts) < runtimeVerifyTTL {
				runtimeVerifyMu.Unlock()
				return nil
			}
		}
		runtimeVerifyMu.Unlock()
	}
	if err := runCodesignVerify(ctx, app, lib, strictOnline); err != nil {
		if ok {
			runtimeVerifyMu.Lock()
			delete(runtimeVerifyCache, key)
			runtimeVerifyMu.Unlock()
		}
		return err
	}
	if ok {
		runtimeVerifyMu.Lock()
		if len(runtimeVerifyCache) >= 16 {
			runtimeVerifyCache = map[runtimeVerifyKey]time.Time{}
		}
		runtimeVerifyCache[key] = now
		runtimeVerifyMu.Unlock()
	}
	return nil
}

func buildRuntimeVerifyKey(app, lib string, strictOnline bool) (runtimeVerifyKey, bool) {
	appReal, err1 := filepath.EvalSymlinks(app)
	libReal, err2 := filepath.EvalSymlinks(lib)
	if err1 != nil || err2 != nil {
		return runtimeVerifyKey{}, false
	}
	appStamp, ok1 := bundleFingerprint(appReal)
	libStamp, ok2 := bundleFingerprint(libReal)
	if !ok1 || !ok2 {
		return runtimeVerifyKey{}, false
	}
	return runtimeVerifyKey{
		appReal:      appReal,
		libReal:      libReal,
		appStamp:     appStamp,
		libStamp:     libStamp,
		strictOnline: strictOnline,
	}, true
}

func bundleFingerprint(target string) (string, bool) {
	info, err := os.Stat(target)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	appendStat(&b, "root", info)
	if info.IsDir() {
		// Bundle directory (e.g., WeChatAppEx.app)
		candidates := []struct {
			label   string
			rel     string
			hashMax int64
		}{
			{"bin", "Contents/MacOS/WeChatAppEx", 0},
			{"plist", "Contents/Info.plist", 1 << 20},
			{"cr", "Contents/_CodeSignature/CodeResources", 16 << 20},
		}
		for _, c := range candidates {
			p := filepath.Join(target, c.rel)
			fi, err := os.Stat(p)
			if err != nil {
				b.WriteString("|" + c.label + ":missing")
				continue
			}
			appendStat(&b, c.label, fi)
			if c.hashMax > 0 && fi.Mode().IsRegular() {
				h, err := hashFilePrefix(p, c.hashMax)
				if err != nil {
					return "", false
				}
				b.WriteString(":" + h)
			}
		}
	} else {
		// Mach-O binary inside framework bundle (e.g., WeChatAppEx Framework.framework/Versions/A/WeChatAppEx Framework)
		dir := filepath.Dir(target)
		for _, c := range []struct {
			label   string
			rel     string
			hashMax int64
		}{
			{"plist", "Resources/Info.plist", 1 << 20},
			{"cr", "_CodeSignature/CodeResources", 16 << 20},
		} {
			p := filepath.Join(dir, c.rel)
			fi, err := os.Stat(p)
			if err != nil {
				b.WriteString("|" + c.label + ":missing")
				continue
			}
			appendStat(&b, c.label, fi)
			if c.hashMax > 0 && fi.Mode().IsRegular() {
				h, err := hashFilePrefix(p, c.hashMax)
				if err != nil {
					return "", false
				}
				b.WriteString(":" + h)
			}
		}
	}
	return b.String(), true
}

func appendStat(b *strings.Builder, label string, fi os.FileInfo) {
	var dev, ino, csec, cnsec int64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st != nil {
		dev = int64(st.Dev)
		ino = int64(st.Ino)
		csec = st.Ctimespec.Sec
		cnsec = st.Ctimespec.Nsec
	}
	fmt.Fprintf(b, "|%s:%d:%d:%d:%d:%d:%d", label, dev, ino, fi.Size(), fi.ModTime().UnixNano(), csec, cnsec)
}

func hashFilePrefix(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, limit)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// stopHostProcess gives PreviewHost a brief window after closing stdin to run
// CloseApplet + UninitializeBrowsingCore and exit(0) cleanly, preventing
// WeChatAppEx SIGTRAP DiagnosticReports on normal teardown, while guaranteeing
// zero orphan children in the preview process group.
func stopHostProcess(input io.Closer, pid int, waitCh <-chan error) {
	if input != nil {
		_ = input.Close()
	}
	const gracefulTimeout = 1200 * time.Millisecond
	const termTimeout = 400 * time.Millisecond
	exited := false
	timer := time.NewTimer(gracefulTimeout)
	select {
	case <-waitCh:
		exited = true
	case <-timer.C:
	}
	timer.Stop()

	if !exited {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		t2 := time.NewTimer(termTimeout)
		select {
		case <-waitCh:
			exited = true
		case <-t2.C:
		}
		t2.Stop()
	}
	if !exited {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-waitCh
	}
	// Ensure no descendant processes remain in the host process group.
	if pid > 1 && syscall.Kill(-pid, 0) == nil {
		time.Sleep(150 * time.Millisecond)
		if syscall.Kill(-pid, 0) == nil {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			time.Sleep(200 * time.Millisecond)
			if syscall.Kill(-pid, 0) == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	}
}

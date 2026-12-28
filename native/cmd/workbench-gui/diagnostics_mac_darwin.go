package main

import (
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// The Mac preview has no Windows worker directory. Export just the structured
// observations from the current or last preview, never raw application logs.
func (d *MacDesktop) ExportDiagnostics() (string, error) {
	diagnosticExportMu.Lock()
	defer diagnosticExportMu.Unlock()
	dest, err := runtime.SaveFileDialog(d.backend.ctx, runtime.SaveDialogOptions{
		Title: "导出 Mac 预览诊断", DefaultFilename: "wmpf-mac-" + time.Now().Format("20060102-150405") + ".zip",
		CanCreateDirectories: true, Filters: []runtime.FileFilter{{DisplayName: "ZIP 压缩包", Pattern: "*.zip"}},
	})
	if err != nil || dest == "" {
		return "", err
	}
	if !strings.HasSuffix(strings.ToLower(dest), ".zip") {
		return "", errors.New("请选择以 .zip 结尾的文件名")
	}
	if err := d.writeMacDiagnostics(dest); err != nil {
		return "", err
	}
	return dest, nil
}

func (d *MacDesktop) writeMacDiagnostics(dest string) error {
	now := time.Now().UTC()
	osVersion, _ := syscall.Sysctl("kern.osproductversion")
	env, err := json.MarshalIndent(map[string]any{
		"exported_at": now, "app_version": appVersion, "architecture": d.Architecture(),
		"macos": osVersion, "runtime_files_present": d.preview.CheckRuntime() == nil,
	}, "", "  ")
	if err != nil {
		return err
	}
	preview, err := json.MarshalIndent(d.preview.Diagnostics(), "", "  ")
	if err != nil {
		return err
	}
	return writeDiagnosticZip(dest, []diagnosticEntry{
		{Name: "environment.json", data: env, mod: now},
		{Name: "preview.json", data: preview, mod: now},
		{Name: "README.txt", data: []byte(`Mac 预览诊断

environment.json 记录导出时的系统、工作台架构和组件检查结果。
preview.json 记录本次工作台进程最近一次预览的情况。elapsed_ms 从启动请求开始计时。
stopped 表示该次预览已结束，其他字段保留结束前的观测结果。failed 时可从 failure 和 stages 定位阶段。
embedded 表示工作台已挂载本地页面。sample_launch_code 是可选的正式启动接口回调，101 表示预览沙盒未登录。
不含项目路径、源码、账号标识、票据和原始日志。请检查内容后再决定是否分享。
`), mod: now},
	})
}

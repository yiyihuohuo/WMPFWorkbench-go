//go:build darwin

package app

import (
	"os"
	"path/filepath"
)

// macAppletContainers lists the directories that, like a Windows
// users/<hash>/applet dir, directly contain a packages/<appid>/<ver> tree.
// On macOS WeChat keeps them in the app sandbox under .wxapplet.
func macAppletContainers() []string {
	if v := os.Getenv("WMPF_WECHAT_APPLET_DIR"); v != "" {
		return []string{v}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, "Library", "Containers", "com.tencent.xinWeChat", "Data", ".wxapplet"),
	}
}

// platformAppletDirs returns macOS WeChat applet roots that hold a packages
// subdirectory. The synthetic UID is only a label source and need not be a
// real user hash.
func platformAppletDirs() []Applet {
	out := []Applet{}
	for _, dir := range macAppletContainers() {
		pkgs := filepath.Join(dir, "packages")
		if st, err := os.Stat(pkgs); err != nil || !st.IsDir() {
			continue
		}
		out = append(out, Applet{Label: "wechat-mac", UID: "wechatmaccontainer00000000000000", Path: dir})
	}
	return out
}

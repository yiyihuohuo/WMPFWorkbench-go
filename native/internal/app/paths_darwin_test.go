package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMacDefaultUsesApplicationSupport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"WMPF_HOME", "WMPF_RUNTIME_DIR", "WMPF_DATA_ROOT"} {
		t.Setenv(key, "")
	}
	paths, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "Library", "Application Support", "WMPFWorkbench")
	if paths.Data != filepath.Join(root, "data") || paths.Out != filepath.Join(root, "out") {
		t.Fatalf("unexpected data paths %v", paths)
	}
	if paths.Runtime != "/Applications/WeChat.app/Contents/MacOS" {
		t.Fatalf("not a Mac runtime: %s", paths.Runtime)
	}
	override := t.TempDir()
	t.Setenv("WMPF_HOME", override)
	t.Setenv("WMPF_RUNTIME_DIR", "/opt/runtime")
	paths, err = Resolve("")
	if err != nil || paths.Data != filepath.Join(override, "data") || paths.Runtime != "/opt/runtime" {
		t.Fatalf("overrides lost %v %v", paths, err)
	}
	if _, err := os.Stat(paths.Out); err != nil {
		t.Fatal(err)
	}
}

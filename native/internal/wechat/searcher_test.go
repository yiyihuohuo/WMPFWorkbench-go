package wechat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAccountStore(t *testing.T, content string) (store, exe string) {
	t.Helper()
	store = t.TempDir()
	if err := os.WriteFile(filepath.Join(store, "account.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(t.TempDir(), "wx-search.exe")
	if err := os.WriteFile(exe, []byte("stub"), 0o700); err != nil {
		t.Fatal(err)
	}
	return store, exe
}

func TestSearcherRejectsHiddenProviderAccounts(t *testing.T) {
	store, exe := writeAccountStore(t, `{"schema":2,"account":{"identity":"gameassist:g1","provider":"gameassist","session":{"login_buffer":"bG9naW4=","credentials":{"provider":"gameassist"}}}}`)
	s := &Searcher{Exe: exe, Store: store}
	if s.Available() {
		t.Fatal("hidden gameassist account must not enable WeChat search")
	}
	if reason := s.UnavailableReason(); !strings.Contains(reason, "电脑管家") {
		t.Fatalf("reason = %q", reason)
	}
}

func TestSearcherAllowsPCManagerWithoutRewritingAccount(t *testing.T) {
	legacy := `{"schema":2,"account":{"identity":"pcmgr:42","provider":"pcmgr","session":{"login_buffer":"bG9naW4=","credentials":{"provider":"pcmgr","extra":{"account_id":"42"}}}},"extra_top":"keep"}`
	store, exe := writeAccountStore(t, legacy)
	s := &Searcher{Exe: exe, Store: store}
	if !s.Available() {
		t.Fatalf("pcmgr account unavailable: %s", s.UnavailableReason())
	}
	if _, err := s.Search(context.Background(), "fixture", 1, ""); err == nil {
		t.Fatal("stub unexpectedly succeeded")
	}
	raw, err := os.ReadFile(filepath.Join(store, "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != legacy {
		t.Fatal("search changed wx-dump account")
	}
}

func TestSearcherAllowsAppStoreAccount(t *testing.T) {
	store, exe := writeAccountStore(t, `{"schema":2,"account":{"identity":"appstore:o1","provider":"appstore","session":{"login_buffer":"bG9naW4=","credentials":{"provider":"appstore"}}}}`)
	s := &Searcher{Exe: exe, Store: store}
	if !s.Available() {
		t.Fatalf("appstore account unavailable: %s", s.UnavailableReason())
	}
	before, _ := os.ReadFile(filepath.Join(store, "account.json"))
	_, _ = s.Search(context.Background(), "fixture", 1, "")
	after, _ := os.ReadFile(filepath.Join(store, "account.json"))
	if string(before) != string(after) {
		t.Fatal("non-PCMgr account must not be rewritten")
	}
}

func TestLocateFindsPlatformBinary(t *testing.T) {
	dataDir := t.TempDir()
	binDir := filepath.Join(dataDir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(binDir, primaryBinaryName())
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WMPF_WX_SEARCH", "")
	if primaryBinaryName() == "wx-search" {
		if got := Locate(dataDir); got == target {
			t.Fatalf("non-executable file should not be located: %s", got)
		}
	}
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := Locate(dataDir); got != target {
		t.Fatalf("Locate(%q) = %q, want %q", dataDir, got, target)
	}
	override := filepath.Join(t.TempDir(), "custom-wx-search")
	if err := os.WriteFile(override, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WMPF_WX_SEARCH", override)
	if got := Locate(dataDir); got != override {
		t.Fatalf("Locate override = %q, want %q", got, override)
	}
}

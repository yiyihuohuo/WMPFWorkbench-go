package macpreview

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCorrelateHARWithProject(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "project.config.json"), []byte(`{"appid":"wx1234567890abcdef","projectname":"HAR测试"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"pages":["pages/index/index"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pages/index"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pages/index/index.js"), []byte(`wx.request({url:"https://api.example.test/v1/books"});`), 0o600); err != nil {
		t.Fatal(err)
	}
	har := `{
	  "log": {
	    "version": "1.2",
	    "entries": [
	      {"request":{"method":"GET","url":"https://api.example.test/v1/books?token=secret123"},"response":{"status":200}},
	      {"request":{"method":"GET","url":"https://api.example.test/v1/books?token=secret456"},"response":{"status":200}},
	      {"request":{"method":"POST","url":"https://dynamic.example.test/v2/audio?sig=xyz"},"response":{"status":201}}
	    ]
	  }
	}`
	harPath := filepath.Join(t.TempDir(), "capture.har")
	if err := os.WriteFile(harPath, []byte(har), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := CorrelateHARWithProject(harPath, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalHAREntries != 3 || res.ConfirmedCount != 1 || res.LiveOnlyCount != 1 {
		t.Fatalf("unexpected HAR correlation: %+v", res)
	}
	if res.ConfirmedStaticAndLive[0].URL != "https://api.example.test/v1/books" || res.ConfirmedStaticAndLive[0].Count != 2 {
		t.Fatalf("unexpected confirmed endpoint (query secrets must be stripped): %+v", res.ConfirmedStaticAndLive[0])
	}
	if res.LiveOnly[0].URL != "https://dynamic.example.test/v2/audio" {
		t.Fatalf("unexpected live-only endpoint: %+v", res.LiveOnly[0])
	}
}

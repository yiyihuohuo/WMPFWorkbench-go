package main

import (
	"archive/zip"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"wmpfworkbench/internal/macpreview"
)

func TestMacDesktopDiagnosticZip(t *testing.T) {
	dir := t.TempDir()
	project := localFixture(t, "private-project", "touristappid")
	d := &MacDesktop{preview: macpreview.New(dir, dir), project: project}
	d.backend.logf("private-log")
	if d.StartPreview() == nil {
		t.Fatal("no runtime expected")
	}
	dest := filepath.Join(dir, "report.zip")
	if err := d.writeMacDiagnostics(dest); err != nil {
		t.Fatal(err)
	}
	z, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	entries := map[string][]byte{}
	for _, f := range z.File {
		file, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(file)
		file.Close()
		if err != nil || strings.Contains(string(b), "private") || strings.Contains(string(b), dir) {
			t.Fatal("unexpected raw data", f.Name)
		}
		entries[f.Name] = b
	}
	if len(entries) != 3 || !json.Valid(entries["environment.json"]) || !json.Valid(entries["preview.json"]) || !strings.Contains(string(entries["preview.json"]), "components") || !strings.Contains(string(entries["environment.json"]), d.Architecture()) || len(entries["README.txt"]) == 0 {
		t.Fatal("report missing required fields")
	}
}

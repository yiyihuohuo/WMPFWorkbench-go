package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
)

// Keep the same sidebar, theme, About page, and log view as Windows. Drop
// the Windows-only panel bodies and their handlers together, before Wails
// parses the document or WebKit builds the DOM. The input is a private copy.
func macDesktopIndex(index []byte) ([]byte, bool) {
	for _, pair := range [][2]string{
		{"<!-- windows-only:start -->", "<!-- windows-only:end -->"},
		{"// windows-only:start", "// windows-only:end"},
	} {
		dst, rest := index[:0], index
		for {
			before, tail, found := bytes.Cut(rest, []byte(pair[0]))
			dst = append(dst, before...)
			if !found {
				break
			}
			_, next, ok := bytes.Cut(tail, []byte(pair[1]))
			if !ok {
				return nil, false
			}
			rest = next
		}
		index = dst
	}
	return index, true
}

// Only the built-in sample of a new desktop may be embedded. Never cache
// the snapshot or put library entries, account data or local paths in HTML.
func (d *MacDesktop) initialDesktopJSON() []byte {
	status := d.PreviewStatus()
	if status.Running || status.SessionID != "" {
		return nil
	}
	project := d.DisplayProject()
	if project.Dir != "" {
		return nil
	}
	data, err := json.Marshal(map[string]any{
		"architecture": d.Architecture(), "preferredEngine": d.PreviewEngine(),
		"firstStatus": status, "firstProject": project,
		"hasAccountService": d.HasAccountService(),
	})
	if err != nil {
		return nil
	}
	return data
}

func (d *MacDesktop) macDesktopAssets(next http.Handler) http.Handler {
	// Overlap bundled sample metadata with native window creation. A buffered
	// channel hands it to exactly one navigation. Reloads use live IPC instead.
	initial := make(chan []byte, 1)
	go func() {
		initial <- d.initialDesktopJSON()
		close(initial)
	}()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || (r.URL.Path != "/" && r.URL.Path != "/index.html" && r.URL.Path != "") {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := assets.ReadFile("frontend/dist/index.html")
		index, ok := macDesktopIndex(raw)
		if err != nil || !ok {
			next.ServeHTTP(w, r)
			return
		}
		const slot = `<script type="application/json" id="mac-startup">`
		if data := <-initial; len(data) > 0 {
			if at := bytes.Index(index, []byte(slot)); at >= 0 {
				at += len(slot)
				// json.Marshal escapes HTML delimiters, including closing script tags.

				index = slices.Insert(index, at, data...)
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(index)
	})
}

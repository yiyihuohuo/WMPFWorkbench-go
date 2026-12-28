package core

import (
	"crypto/sha256"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Mirror the public display contract in account-view.js. Never publish credentials or local paths.
const PublicSchemaVersion = 1

type AccountCheckView struct {
	ID        string `json:"id"`
	CheckedAt int64  `json:"checked_at"`
	State     string `json:"state"`
	ErrorCode string `json:"error_code"`
}

func PublicWorkspaceID(root string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:16]
}
func publicCheckState(state string) string { return publicStatusClass(state) }
func PublicCheckStateForBackend(online bool, status string) string {
	state := publicCheckState(status)
	if !online && state == "valid" {
		return "offline"
	}
	return state
}

var safeCode = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

func publicErrorCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if code != "" && !safeCode.MatchString(code) {
		return "error"
	}
	return code
}
func (s *Service) RecordAccountCheck(id string, at int64, state, code string) AccountCheckView {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastAccountChecks == nil {
		s.lastAccountChecks = make(map[string]AccountCheckView)
	}
	if old := s.lastAccountChecks[id]; old.CheckedAt > at {
		return old
	}
	check := AccountCheckView{id, at, publicCheckState(state), publicErrorCode(code)}
	if id != "" {
		s.lastAccountChecks[id] = check
	}
	return check
}

func finalizePublicSnapshot(out map[string]any, failed bool) {
	out["schema_version"] = PublicSchemaVersion
	out["complete"] = !failed
	out["current_id"] = publicString(out, "identity")
	diag, _ := out["diagnostic"].(map[string]any)
	if diag == nil {
		diag = map[string]any{}
		out["diagnostic"] = diag
	}
	if publicString(diag, "code") == "" {
		if failed {
			diag["code"] = "unavailable"
		} else {
			diag["code"] = "ok"
		}
	}
	bit := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	hash := fnv.New32a()
	fmt.Fprintf(hash, "v1\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s", publicString(out, "state"), bit(!failed), out["current_id"], publicString(out, "workspace_id"), diag["code"])
	rows := slices.Clone(publicRows(out))
	sort.Slice(rows, func(i, j int) bool { return publicString(rows[i], "id") < publicString(rows[j], "id") })
	for _, r := range rows {
		at := ""
		if v := r["last_checked_at"]; v != nil && fmt.Sprint(v) != "0" {
			at = fmt.Sprint(v)
		}
		fmt.Fprint(hash, "\x1e", strings.Join([]string{publicString(r, "id"), publicString(r, "nickname"), publicString(r, "status"), bit(r["current"] == true), bit(r["online"] == true), at, publicString(r, "check_status"), publicString(r, "check_error"), ""}, "\x1f"))
	}
	out["revision"] = int64(hash.Sum32())
}

type AccountChanged struct {
	Revision int64
	Reason   string
}
type AccountEventHub struct {
	mu        sync.Mutex
	listeners map[chan AccountChanged]struct{}
}

func (s *Service) Events() *AccountEventHub {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accountEvents == nil {
		s.accountEvents = &AccountEventHub{listeners: make(map[chan AccountChanged]struct{})}
	}
	return s.accountEvents
}
func (h *AccountEventHub) Subscribe() (<-chan AccountChanged, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan AccountChanged, 1)
	h.listeners[ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.listeners[ch]; ok {
			delete(h.listeners, ch)
			close(ch)
		}
	}
}
func (s *Service) observeAccountStatus(out map[string]any, reason string) {
	rev, _ := out["revision"].(int64)
	s.mu.Lock()
	defer s.mu.Unlock()
	old, h := s.lastAccountRevision, s.accountEvents
	s.lastAccountRevision = rev
	if old == 0 || old == rev || h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.listeners {
		select {
		case <-ch:
		default:
		}
		ch <- AccountChanged{rev, reason}
	}
}

type AccountChange struct {
	Schema    int    `json:"schema_version"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	OK        bool   `json:"ok"`
	Changed   bool   `json:"changed"`
	Revision  int64  `json:"revision"`
	CurrentID string `json:"current_id"`
}

func AccountFailureChangeResult(reason string, after map[string]any) AccountChange {
	rev, _ := after["revision"].(int64)
	return AccountChange{PublicSchemaVersion, "failed", reason, false, false, rev, publicString(after, "current_id")}
}
func accountChange(before, after map[string]any, ref string, remove bool) AccountChange {
	c := AccountFailureChangeResult("readback_unavailable", after)
	if after["complete"] != true {
		return c
	}
	ref = strings.TrimSpace(ref)
	c.Status = "conflict"
	if ref == "" {
		c.Reason = "missing_target"
		return c
	}
	var row map[string]any
	for _, r := range publicRows(after) {
		if r["id"] == ref || r["openid"] == ref {
			row = r
			break
		}
	}
	if remove && row != nil {
		c.Reason = "deleted_account_still_visible"
		return c
	}
	if !remove && (row["current"] != true || row["id"] != c.CurrentID) {
		c.Reason = "selection_not_reflected"
		return c
	}
	c.OK, c.Status, c.Reason = true, "ok", ""
	c.Changed = before["revision"] != after["revision"] || before["current_id"] != after["current_id"]
	return c
}
func AccountSelectChangeResult(before, after map[string]any, ref string) AccountChange {
	return accountChange(before, after, ref, false)
}
func AccountDeleteChangeResult(before, after map[string]any, ref string) AccountChange {
	return accountChange(before, after, ref, true)
}

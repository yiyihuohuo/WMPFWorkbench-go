package core

import "testing"

func TestAccountSnapshotRevisionPreservesDisplayOrder(t *testing.T) {
	a := map[string]any{"id": "a"}
	b := map[string]any{"id": "b"}
	rows := []map[string]any{b, a}
	first := map[string]any{"accounts": rows}
	other := map[string]any{"accounts": []map[string]any{a, b}}
	finalizePublicSnapshot(first, false)
	finalizePublicSnapshot(other, false)
	if first["revision"] != other["revision"] || rows[0]["id"] != "b" {
		t.Fatalf("revision must ignore order without reordering display rows: %+v", first)
	}
}

func TestAccountChangeRequiresConfirmedReadback(t *testing.T) {
	before := map[string]any{"revision": int64(1), "complete": true}
	selected := map[string]any{"revision": int64(2), "complete": true, "current_id": "a", "accounts": []map[string]any{{"id": "a", "current": true}}}
	if c := AccountSelectChangeResult(before, selected, "a"); !c.OK || !c.Changed || c.Revision != 2 {
		t.Fatal(c)
	}
	if c := AccountSelectChangeResult(selected, selected, "a"); !c.OK || c.Changed {
		t.Fatal(c)
	}
	if c := AccountSelectChangeResult(before, selected, "b"); c.OK || c.Status != "conflict" {
		t.Fatal(c)
	}
	if c := AccountDeleteChangeResult(selected, selected, "a"); c.OK || c.Status != "conflict" {
		t.Fatal(c)
	}
	if c := AccountDeleteChangeResult(selected, nil, "a"); c.OK || c.Status != "failed" {
		t.Fatal(c)
	}
	if c := AccountDeleteChangeResult(selected, before, "a"); !c.OK || !c.Changed {
		t.Fatal(c)
	}
}

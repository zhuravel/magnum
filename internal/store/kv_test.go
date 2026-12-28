package store

import (
	"context"
	"maps"
	"testing"
	"time"
)

// SetKV with the value a key already holds writes nothing (the daemon sets
// the same gate, wait and pause keys every tick); a new value, such as the
// daemon.last_tick heartbeat's, is written with its time.
func TestSetKVSkipsAnUnchangedValue(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	updatedAt := func(key string) string {
		t.Helper()
		var at string
		if err := st.db.QueryRowContext(ctx, "SELECT updated_at FROM kv WHERE key = ?", key).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if err := st.SetKV(ctx, "pr.7.gate", "slot"); err != nil {
		t.Fatal(err)
	}
	first := updatedAt("pr.7.gate")
	clk.Add(time.Minute)
	if err := st.SetKV(ctx, "pr.7.gate", "slot"); err != nil {
		t.Fatal(err)
	}
	if got := updatedAt("pr.7.gate"); got != first {
		t.Fatalf("an unchanged value was written again: updated_at %s, was %s", got, first)
	}

	if err := st.SetKV(ctx, KVDaemonLastTick, FormatTime(clk.Now())); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	if err := st.SetKV(ctx, KVDaemonLastTick, FormatTime(clk.Now())); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := st.GetKV(ctx, KVDaemonLastTick); err != nil || !ok || v != FormatTime(clk.Now()) {
		t.Fatalf("heartbeat = %q, %v, %v; want the new tick", v, ok, err)
	}
	if got := updatedAt(KVDaemonLastTick); got != FormatTime(clk.Now()) {
		t.Fatalf("heartbeat updated_at = %s, want %s", got, FormatTime(clk.Now()))
	}
	if err := st.SetKV(ctx, "pr.7.gate", "human"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := st.GetKV(ctx, "pr.7.gate"); v != "human" || updatedAt("pr.7.gate") != FormatTime(clk.Now()) {
		t.Fatalf("a changed value = %q at %s", v, updatedAt("pr.7.gate"))
	}
}

// SetKVIf and DeleteKVIf act only while the key still holds the value the
// caller read: a writer that lost the race (the key changed or went) learns
// it and changes nothing.
func TestSetKVIfAndDeleteKVIfCompareTheValue(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	if ok, err := st.SetKVIf(ctx, "pr.7.fix", "a", "b"); ok || err != nil {
		t.Fatalf("SetKVIf on a missing key = %v, %v", ok, err)
	}
	if err := st.SetKV(ctx, "pr.7.fix", "a"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SetKVIf(ctx, "pr.7.fix", "x", "b"); ok || err != nil {
		t.Fatalf("SetKVIf from a stale value = %v, %v", ok, err)
	}
	if ok, err := st.SetKVIf(ctx, "pr.7.fix", "a", "b"); !ok || err != nil {
		t.Fatalf("SetKVIf from the current value = %v, %v", ok, err)
	}
	if v, _, _ := st.GetKV(ctx, "pr.7.fix"); v != "b" {
		t.Fatalf("value = %q, want b", v)
	}
	if ok, err := st.DeleteKVIf(ctx, "pr.7.fix", "a"); ok || err != nil {
		t.Fatalf("DeleteKVIf of a stale value = %v, %v", ok, err)
	}
	if _, found, _ := st.GetKV(ctx, "pr.7.fix"); !found {
		t.Fatal("a stale DeleteKVIf removed the key")
	}
	if ok, err := st.DeleteKVIf(ctx, "pr.7.fix", "b"); !ok || err != nil {
		t.Fatalf("DeleteKVIf of the current value = %v, %v", ok, err)
	}
	if _, found, _ := st.GetKV(ctx, "pr.7.fix"); found {
		t.Fatal("the key outlived DeleteKVIf")
	}
}

// AddKV writes only a key that is absent: a writer that read no row and
// lost the race to another (a value written since) changes nothing.
func TestAddKVWritesOnlyAnAbsentKey(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	if ok, err := st.AddKV(ctx, "pr.7.fix_owner", "a"); !ok || err != nil {
		t.Fatalf("AddKV of an absent key = %v, %v", ok, err)
	}
	if ok, err := st.AddKV(ctx, "pr.7.fix_owner", "b"); ok || err != nil {
		t.Fatalf("AddKV of a key that holds a value = %v, %v", ok, err)
	}
	if v, _, _ := st.GetKV(ctx, "pr.7.fix_owner"); v != "a" {
		t.Fatalf("value = %q, want the first writer's a", v)
	}
}

// KVValues reads the keys a glob matches with their values in one query
// (the board's pr.*.star): a key the glob does not match, a near miss
// included, stays out, and a glob that matches nothing reads an empty map.
func TestKVValuesReadsTheMatchingKeysWithTheirValues(t *testing.T) {
	st, _ := newStore(t)
	ctx := context.Background()
	for k, v := range map[string]string{
		KVPRStar(7): `{"at":"2026-10-16T12:00:00Z","by":"the board"}`, KVPRStar(12): `{"by":"magnum star"}`,
		"pr.7.star_x": "1", "pr.7.fix": "a", "board.hide_skipped": "1",
	} {
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.KVValues(ctx, "pr.*.star")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"pr.7.star": `{"at":"2026-10-16T12:00:00Z","by":"the board"}`, "pr.12.star": `{"by":"magnum star"}`}
	if !maps.Equal(got, want) {
		t.Fatalf("KVValues = %v, want %v", got, want)
	}
	if none, err := st.KVValues(ctx, "pr.*.nothing"); err != nil || len(none) != 0 {
		t.Fatalf("a glob that matches nothing = %v, %v", none, err)
	}
}

// KVSince says since when a key holds its value: a pause set again every
// tick with the same reason keeps its start, and one with a new reason
// starts anew. A key the glob does not match is left out.
func TestKVSinceSaysSinceWhenAKeyHoldsItsValue(t *testing.T) {
	st, clk := newStore(t)
	ctx := context.Background()
	set := func(key, value string) {
		t.Helper()
		if err := st.SetKV(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	start := clk.Now()
	set("tool_paused.a", "login_required")
	set("tool_paused.b", "usage_limit")
	set("other.a", "x")
	clk.Add(time.Hour)
	set("tool_paused.a", "login_required")
	set("tool_paused.b", "login_required")
	got, err := st.KVSince(ctx, "tool_paused.*")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v, want the two pauses alone", got)
	}
	if e := got["tool_paused.a"]; e.Value != "login_required" || FormatTime(e.At) != FormatTime(start) {
		t.Errorf("a = %+v, want its value since %s", e, start)
	}
	if e := got["tool_paused.b"]; e.Value != "login_required" || FormatTime(e.At) != FormatTime(clk.Now()) {
		t.Errorf("b = %+v, want its new value since %s", e, clk.Now())
	}
}

// ChangeKVWhile changes all or nothing, and only for the value that it was
// asked about since the time that KVSince told: a pause that began anew with
// the same reason is another one.
func TestChangeKVWhileComparesTheValueAndItsTime(t *testing.T) {
	st, clk := newStore(t)
	ctx := t.Context()
	set := func(key, value string) {
		t.Helper()
		if err := st.SetKV(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	set("p.reason", "usage_limit")
	set("p.until", "x")
	since, err := st.KVSince(ctx, "p.reason")
	if err != nil {
		t.Fatal(err)
	}
	old := since["p.reason"]
	change := func(e KVEntry) bool {
		t.Helper()
		did, err := st.ChangeKVWhile(ctx, "p.reason", e, map[string]string{"claim": "c"}, "p.reason", "p.until")
		if err != nil {
			t.Fatal(err)
		}
		return did
	}
	if change(KVEntry{Value: "login_required", At: old.At}) {
		t.Error("it changed for another value")
	}
	clk.Add(time.Hour)
	if err := st.DeleteKV(ctx, "p.reason"); err != nil {
		t.Fatal(err)
	}
	set("p.reason", "usage_limit")
	if change(old) {
		t.Error("it changed for an earlier time of the same value")
	}
	if _, ok, _ := st.GetKV(ctx, "claim"); ok {
		t.Error("a refused change left a row")
	}
	if !change(KVEntry{Value: "usage_limit", At: clk.Now()}) {
		t.Fatal("it did not change")
	}
	if v, _, _ := st.GetKV(ctx, "claim"); v != "c" {
		t.Errorf("claim = %q", v)
	}
	for _, key := range []string{"p.reason", "p.until"} {
		if _, ok, _ := st.GetKV(ctx, key); ok {
			t.Errorf("%s stayed", key)
		}
	}
}

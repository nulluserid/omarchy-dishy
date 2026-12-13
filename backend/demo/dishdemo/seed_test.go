package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readSeed(t *testing.T, path string, dst any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatal(err)
	}
}

func TestCorrectedSeedMatchesWire(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Yesterday had 25 hours. All of today, including a measured outage,
	// fits in the ring, so we can independently sum the wire rates.
	now := time.Date(2026, 11, 2, 0, 10, 17, 0, loc)
	dir := t.TempDir()
	if err := runSeed(dir, "busy", "127.0.0.1:9210", now, false); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, "dishes", dishID)
	var daily dailyFile
	readSeed(t, filepath.Join(part, "daily.json"), &daily)
	if daily.Version != 2 || daily.Since != time.Date(2026, 11, 1, 0, 0, 0, 0, loc).Unix() ||
		daily.Cutoff != daily.Since-1 || daily.AllTime.ObservedS != 25*3600 ||
		daily.AllTime.DownBytes <= 0 || daily.AllTime.UpBytes <= 0 {
		t.Fatalf("bad prior day: %+v", daily)
	}
	d, err := newFakeDish("busy", now)
	if err != nil {
		t.Fatal(err)
	}
	h := d.history(now)
	cp := daily.Checkpoint
	if cp == nil || cp.Counter != h.Current || cp.Ts != now.Unix() ||
		cp.Boot != bootcount || !cp.HaveUptime || cp.Uptime != d.status(now).DeviceState.UptimeS {
		t.Fatalf("checkpoint mismatch: %+v", cp)
	}
	const seconds = 10*60 + 18
	var down, up float64
	for seq := h.Current - seconds; seq < h.Current; seq++ {
		down += float64(h.DownlinkThroughputBps[seq%ringSize]) / 8
		up += float64(h.UplinkThroughputBps[seq%ringSize]) / 8
	}
	if daily.ObservedS != seconds || float64(daily.DownBytes)+daily.Carry.Down != down ||
		float64(daily.UpBytes)+daily.Carry.Up != up {
		t.Fatalf("seed %+v disagrees with %d samples: %f down, %f up", daily.usage, seconds, down, up)
	}
	if daily.Outages != 1 || daily.TotalS-daily.OnlineS != 7 {
		t.Fatalf("only the seven-second obstruction was today: %+v", daily)
	}
	var recent recentOutages
	readSeed(t, filepath.Join(part, "outages.json"), &recent)
	if recent.DishID != dishID || len(recent.Dish) != len(h.Outages) || len(recent.Local) != 1 ||
		recent.Local[0].Cause != "UNREACHABLE" || recent.Local[0].EndNS-recent.Local[0].StartNS != int64(25*time.Second) {
		t.Fatalf("bad scoped events: %+v", recent)
	}
	for i, o := range recent.Dish {
		wire := h.Outages[i]
		start := wire.StartTimestampNs + 315964782_000000000
		if o.StartNS != start || o.EndNS != start+int64(wire.DurationNs) || o.Cause != wire.Cause.String() ||
			(i > 0 && recent.Dish[i-1].StartNS >= o.StartNS) {
			t.Fatalf("bad stored incident %d: %+v, wire %v", i, o, wire)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "events.jsonl")); !os.IsNotExist(err) {
		t.Fatal("corrected seed should have only scoped events")
	}
}

func TestLegacySeed(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if err := runSeed(dir, "clean", "127.0.0.1:9210", now, true); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(dir, "dishes", dishID)
	var daily dailyFile
	readSeed(t, filepath.Join(part, "daily.json"), &daily)
	if daily.DownBytes <= 0 || daily.UpBytes <= 0 || daily.AllTime.DownBytes <= 0 || daily.AllTime.UpBytes <= 0 ||
		daily.Version != 0 || daily.Checkpoint != nil || daily.ObservedS != 0 || daily.AllTime.ObservedS != 0 {
		t.Fatalf("bad legacy daily: %+v", daily)
	}
	if log, err := os.Stat(filepath.Join(dir, "events.jsonl")); err != nil || log.Size() == 0 {
		t.Fatalf("expected an unscoped event log: %v", err)
	}
	if _, err := os.Stat(filepath.Join(part, "outages.json")); !os.IsNotExist(err) {
		t.Fatal("legacy seed should have no scoped events")
	}
}

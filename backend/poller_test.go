package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	dish "starlinkd/gen/spacex_api/device/dish"
)

// t0 is a fixed reference "now" for ingest tests (usage gating compares
// sample wall times against the daemon's startWall).
var t0 = time.Unix(1790000000, 0)

// mkHist builds a full 900-sample history response whose slot values cycle
// through the given latencies/drop rates; throughput is a constant 8000 B/s
// per sample (1000 bytes/s).
func mkHist(cur uint64, lat []float32, drop []float32) *dish.DishGetHistoryResponse {
	h := &dish.DishGetHistoryResponse{Current: cur}
	h.PopPingLatencyMs = make([]float32, ringSize)
	h.PopPingDropRate = make([]float32, ringSize)
	h.DownlinkThroughputBps = make([]float32, ringSize)
	h.UplinkThroughputBps = make([]float32, ringSize)
	h.PowerIn = make([]float32, ringSize)
	for i := 0; i < ringSize; i++ {
		h.PopPingLatencyMs[i] = lat[i%len(lat)]
		h.PopPingDropRate[i] = drop[i%len(drop)]
		h.DownlinkThroughputBps[i] = 8000
		h.UplinkThroughputBps[i] = 800
		h.PowerIn[i] = 13.5
	}
	return h
}

func TestIngestFirstTick(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	h := mkHist(5, []float32{20}, []float32{0})
	res := d.ingest(h, 100, true, t0)
	if res.samples != ringSize {
		t.Fatalf("first ingest samples = %d, want %d", res.samples, ringSize)
	}
	for _, slot := range []int{0, 5, 899} {
		if d.arrays[aLat][slot] == nil || *d.arrays[aLat][slot] != 20 {
			t.Errorf("latency slot %d = %v, want 20", slot, d.arrays[aLat][slot])
		}
	}
	// 900 samples * 8000 B/s / 8 = 900000 bytes.
	if res.downBytes != 900000 || res.upBytes != 90000 {
		t.Errorf("bytes = %d/%d, want 900000/90000", res.downBytes, res.upBytes)
	}
	if d.prevCur != 5 || !d.sampled {
		t.Errorf("cursor state = %d, %v", d.prevCur, d.sampled)
	}
	// Same cursor again: no new samples.
	if res := d.ingest(h, 101, true, t0); res.samples != 0 {
		t.Errorf("re-ingest samples = %d, want 0", res.samples)
	}
}

func TestIngestWrap(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	d.ingest(mkHist(ringSize-1, []float32{20}, []float32{0}), 100, true, t0)
	// Cursor wraps 899 -> 0: exactly one new sample in slot 0.
	res := d.ingest(mkHist(0, []float32{30}, []float32{0}), 110, true, t0)
	if res.samples != 1 {
		t.Fatalf("wrap samples = %d, want 1", res.samples)
	}
	if v := d.arrays[aLat][0]; v == nil || *v != 30 {
		t.Errorf("slot 0 latency = %v, want 30", v)
	}
	if v := d.arrays[aLat][1]; v == nil || *v != 20 {
		t.Errorf("slot 1 latency = %v, want untouched 20", v)
	}
}

func TestIngestForwardDelta(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	d.ingest(mkHist(1, []float32{20}, []float32{0}), 100, true, t0)
	res := d.ingest(mkHist(3, []float32{40}, []float32{0}), 102, true, t0)
	if res.samples != 2 {
		t.Fatalf("delta samples = %d, want 2", res.samples)
	}
	for _, slot := range []int{2, 3} {
		if v := d.arrays[aLat][slot]; v == nil || *v != 40 {
			t.Errorf("slot %d latency = %v, want 40", slot, v)
		}
	}
	if v := d.arrays[aLat][1]; v == nil || *v != 20 {
		t.Errorf("slot 1 latency = %v, want untouched 20", v)
	}
}

func TestIngestRebootReset(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	d.ingest(mkHist(850, []float32{20}, []float32{0}), 1000, true, t0)
	// Cursor goes backwards AND dish uptime regressed: reboot.
	res := d.ingest(mkHist(100, []float32{50}, []float32{0}), 500, true, t0)
	if res.samples != ringSize {
		t.Fatalf("reboot samples = %d, want %d", res.samples, ringSize)
	}
	if d.prevCur != 100 {
		t.Errorf("prevCur = %d, want 100", d.prevCur)
	}
	// The old ring contents must be gone: slot 850 now holds new data.
	if v := d.arrays[aLat][850]; v == nil || *v != 50 {
		t.Errorf("slot 850 after reboot = %v, want 50 (ring was reset)", v)
	}
	if v := d.arrays[aLat][100]; v == nil || *v != 50 {
		t.Errorf("slot 100 after reboot = %v, want 50", v)
	}
}

func TestIngestBackwardsWithoutUptimeRegression(t *testing.T) {
	// cur < prev but uptime increased: normal ring wrap, not a reboot.
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	d.ingest(mkHist(850, []float32{20}, []float32{0}), 1000, true, t0)
	res := d.ingest(mkHist(100, []float32{50}, []float32{0}), 2000, true, t0)
	if res.samples != ringSize-850+100 {
		t.Errorf("wrap-after-850 samples = %d, want %d", res.samples, ringSize-850+100)
	}
}

func TestIngestClamp(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	d.ingest(mkHist(0, []float32{20}, []float32{0}), 100, true, t0)
	// Jumped 950 samples ahead: clamp to a full ring re-read.
	res := d.ingest(mkHist(950, []float32{60}, []float32{0}), 1200, true, t0)
	if res.samples != ringSize {
		t.Fatalf("clamped samples = %d, want %d", res.samples, ringSize)
	}
	if v := d.arrays[aLat][50]; v == nil || *v != 60 { // 950 % 900
		t.Errorf("slot 50 = %v, want 60", v)
	}
}

func TestDroppedPingLatencyNil(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	drop := make([]float32, ringSize)
	drop[7] = 1
	d.ingest(mkHist(899, []float32{20}, drop), 100, true, t0)
	if d.arrays[aLat][7] != nil {
		t.Errorf("dropped sample latency = %v, want nil", d.arrays[aLat][7])
	}
	if d.arrays[aLat][8] == nil {
		t.Error("non-dropped sample latency = nil")
	}
	if d.arrays[aDown][7] == nil {
		t.Error("throughput of dropped-ping slot should still exist")
	}
}

func TestIngestWithoutPowerIn(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	h := mkHist(10, []float32{20}, []float32{0})
	h.PowerIn = nil // hardware without power telemetry
	d.ingest(h, 100, true, t0)
	for _, slot := range []int{0, 10, 899} {
		if d.arrays[aPow][slot] != nil {
			t.Errorf("power slot %d = %v, want nil", slot, d.arrays[aPow][slot])
		}
	}
}

func TestToOutages(t *testing.T) {
	// Values from testdata/history.real.json; durS rounds per hist.sample.json.
	got := toOutages([]*dish.DishOutage{{
		Cause:            dish.DishOutage_BOOTING,
		StartTimestampNs: 1476462774083980407,
		DurationNs:       112576137083,
	}})
	if len(got) != 1 {
		t.Fatalf("toOutages len = %d", len(got))
	}
	o := got[0]
	if o.Cause != "BOOTING" || o.Start != 1476462774 || o.DurS != 113 {
		t.Errorf("outage = %+v, want {BOOTING 1476462774 113}", o)
	}
}

func TestObserveDishOutages(t *testing.T) {
	d := newDaemon(config{interval: 2 * time.Second, dir: t.TempDir()}, nil)
	d.warm = true // dish-reported outages only fire after warmup
	// Stub the notification side effect; the event file goes to a temp dir.
	orig := notifySend
	notifySend = func(string, string) error { return nil }
	defer func() { notifySend = orig }()
	now := time.Unix(1760000000, 0)
	// Historical outage: primes watermark, no event.
	old := []*dish.DishOutage{{
		Cause:            dish.DishOutage_BOOTING,
		StartTimestampNs: (now.Unix() - 3600) * 1e9,
		DurationNs:       60 * 1e9,
	}}
	d.observeDishOutages(old, now, 4*time.Second)
	if d.openOutage != nil {
		t.Fatal("historical outage opened a track")
	}
	if d.maxDishOutageStart != now.Unix()-3600 {
		t.Fatalf("watermark = %d", d.maxDishOutageStart)
	}
	// Fresh outage begins now: opens a track.
	fresh := []*dish.DishOutage{{
		Cause:            dish.DishOutage_BOOTING,
		StartTimestampNs: (now.Unix() - 1) * 1e9,
		DurationNs:       1 * 1e9,
	}}
	d.observeDishOutages(fresh, now, 4*time.Second)
	if d.openOutage == nil || d.openOutage.cause != "BOOTING" {
		t.Fatalf("openOutage = %+v, want BOOTING track", d.openOutage)
	}
	if d.daily.Outages != 1 {
		t.Errorf("daily.Outages = %d, want 1", d.daily.Outages)
	}
}

func TestUsageGateRestart(t *testing.T) {
	// Daemon B "restarted" 1.5s ago: the full ring is consumed for graphs,
	// but only samples newer than startWall count toward usage.
	b := newDaemon(config{}, nil)
	b.startWall = t0.Add(-time.Hour)
	b.startWall = t0.Add(-1500 * time.Millisecond)
	res := b.ingest(mkHist(899, []float32{20}, []float32{0}), 5000, true, t0)
	if res.samples != ringSize {
		t.Fatalf("restart ingest samples = %d, want %d", res.samples, ringSize)
	}
	// Samples at global 898 (t0-1s) and 899 (t0) postdate startWall: 2 × 1000
	// bytes down, 2 × 100 up. Everything older is the pre-restart overlap.
	if res.downBytes != 2000 || res.upBytes != 200 {
		t.Errorf("gated bytes = %d/%d, want 2000/200", res.downBytes, res.upBytes)
	}
}

func TestHistTimeOrder(t *testing.T) {
	// buildHist must emit oldest→newest regardless of where the cursor sits
	// in the ring (slots are ring-indexed; output is time-rotated).
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	h := &dish.DishGetHistoryResponse{Current: 5}
	h.PopPingLatencyMs = make([]float32, ringSize)
	h.PopPingDropRate = make([]float32, ringSize)
	h.DownlinkThroughputBps = make([]float32, ringSize)
	h.UplinkThroughputBps = make([]float32, ringSize)
	h.PowerIn = make([]float32, ringSize)
	for i := 0; i < ringSize; i++ {
		h.PopPingLatencyMs[i] = float32(2000 - i) // slot value encodes slot index
		h.DownlinkThroughputBps[i] = 8000
		h.UplinkThroughputBps[i] = 800
	}
	d.ingest(h, 5000, true, t0)
	hf := d.buildHist(t0)
	// Newest sample is slot 5 (value 1995) → last emitted; oldest is slot 6
	// (value 1994) → first emitted.
	if hf.LatencyMs[899] == nil || *hf.LatencyMs[899] != 1995 {
		t.Errorf("newest emitted = %v, want 1995", hf.LatencyMs[899])
	}
	if hf.LatencyMs[0] == nil || *hf.LatencyMs[0] != 1994 {
		t.Errorf("oldest emitted = %v, want 1994", hf.LatencyMs[0])
	}
	if hf.LatencyMs[898] == nil || *hf.LatencyMs[898] != 1996 {
		t.Errorf("second-newest emitted = %v, want 1996", hf.LatencyMs[898])
	}
}

func TestPhantomForwardFill(t *testing.T) {
	// Firmware 2026.09.24+ alternates real samples with zeroed phantoms
	// (dropRate 0, latency 0). Phantoms must carry the previous real sample
	// forward and contribute no usage bytes.
	d := newDaemon(config{}, nil)
	d.startWall = t0.Add(-time.Hour)
	h := &dish.DishGetHistoryResponse{Current: 5}
	h.PopPingLatencyMs = make([]float32, ringSize)
	h.PopPingDropRate = make([]float32, ringSize)
	h.DownlinkThroughputBps = make([]float32, ringSize)
	h.UplinkThroughputBps = make([]float32, ringSize)
	h.PowerIn = make([]float32, ringSize)
	for i := 0; i < ringSize; i++ {
		real := i%2 == 0
		if real {
			h.PopPingLatencyMs[i] = 20
			h.DownlinkThroughputBps[i] = 8000
			h.UplinkThroughputBps[i] = 800
			h.PowerIn[i] = 30
		}
		// phantoms stay zeroed; dropRate stays 0
	}
	res := d.ingest(h, 5000, true, t0)
	if res.samples != ringSize {
		t.Fatalf("samples = %d, want %d", res.samples, ringSize)
	}
	// Only the real half contributes bytes: 450 × 1000 B down, 450 × 100 up.
	if res.downBytes != 450000 || res.upBytes != 45000 {
		t.Errorf("bytes = %d/%d, want 450000/45000", res.downBytes, res.upBytes)
	}
	for k, v := range d.arrays[aLat] {
		if v == nil || *v == 0 {
			t.Fatalf("latency slot %d = %v, want carried real value", k, v)
		}
	}
	for k, v := range d.arrays[aPow] {
		if v == nil || *v != 30 {
			t.Fatalf("power slot %d = %v, want carried 30", k, v)
		}
	}
	// Newest slot (5, odd → phantom) must not surface a fake 0 W.
	if d.lastPowerW != 30 {
		t.Errorf("lastPowerW = %v, want 30", d.lastPowerW)
	}
	// Emitted series stay time-ordered and gap-free.
	hf := d.buildHist(t0)
	for k, v := range hf.LatencyMs {
		if v == nil || *v != 20 {
			t.Fatalf("emitted latency[%d] = %v, want 20", k, v)
		}
	}
}

// jsonNum is one number of a parsed state file.
func jsonNum(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	v, ok := m[key].(float64)
	if !ok {
		t.Fatalf("%s = %v, want a number", key, m[key])
	}
	return v
}

func TestUsageAllTimeIncludesToday(t *testing.T) {
	// daily.json's allTime is the completed-days ledger: it takes today's
	// bytes only at the local-midnight roll. Published alone (v1.7.0),
	// All-time stood still all day and could read below Today, which grows
	// live (issue #16). Both status builders now publish the ledger plus
	// today through buildUsage — summed in bytes, rounded once — while
	// daily.json keeps its format and its roll.
	st := onlineStatus() // the local keeps the grpc status package unshadowed

	t.Run("fresh install", func(t *testing.T) {
		// No ledger yet, so All-time is exactly what today has booked. The
		// first tick adopts the dish and resets the usage epoch; only the
		// second tick's ring delta is today's (TestDishSwitchPartitionsKeepStats).
		dir := t.TempDir()
		c := mkStub()
		c.history = mkHist(0, []float32{20}, []float32{0})
		d := newDaemon(config{
			interval: 2 * time.Second, idleInterval: 10 * time.Second,
			idleHistInterval: time.Minute, mapInterval: time.Minute,
			geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
		}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		// The second tick, 101 s later, books its 100-sample ring delta: a
		// sample counts only once its wall time postdates the start, so the
		// tick has to be at least as far out as the delta. 80 Mbps down and
		// 8 Mbps up: 1.00 GB and 0.10 GB.
		c.history = mkHist(100, []float32{20}, []float32{0})
		for i := range c.history.DownlinkThroughputBps {
			c.history.DownlinkThroughputBps[i] = 80_000_000
			c.history.UplinkThroughputBps[i] = 8_000_000
		}
		d.goodTick(t0.Add(101*time.Second), c.status, false, true, 101*time.Second)

		usage, _ := readJSON(t, dir, "status.json")["usage"].(map[string]any)
		for _, k := range []string{"downGB", "allTimeDownGB"} {
			if got := jsonNum(t, usage, k); got != 1 {
				t.Errorf("usage.%s = %v, want 1", k, got)
			}
		}
		for _, k := range []string{"upGB", "allTimeUpGB"} {
			if got := jsonNum(t, usage, k); got != 0.1 {
				t.Errorf("usage.%s = %v, want 0.1", k, got)
			}
		}
		// The ledger on disk is not written early to match: it still holds
		// no completed day, and today's bytes stay today's until midnight.
		ledger, _ := readJSON(t, filepath.Join(dir, "dishes", "ut-test"), "daily.json")["allTime"].(map[string]any)
		if jsonNum(t, ledger, "downBytes") != 0 || jsonNum(t, ledger, "upBytes") != 0 {
			t.Errorf("daily.json allTime = %v on a fresh install, want the empty ledger", ledger)
		}
	})

	// A settled install partway through a day: the ledger holds the
	// completed days, today's counters have grown since midnight.
	midDay := dailyFile{Date: "2026-11-30", DownBytes: 1_340_000_000, UpBytes: 560_000_000,
		OnlineS: 86_000, TotalS: 86_400, Outages: 1,
		AllTime: dailyAllTime{DownBytes: 811_000_000_000, UpBytes: 41_000_000_000}}
	midDayWant := usageStats{DownGB: 1.34, UpGB: 0.56, AllTimeDownGB: 812.34, AllTimeUpGB: 41.56}
	d := newDaemon(config{dir: t.TempDir()}, mkStub())

	t.Run("mid-day", func(t *testing.T) {
		d.daily = midDay
		if got := d.buildStatus(t0, st, "ONLINE", "").Usage; got != midDayWant {
			t.Fatalf("usage = %+v, want %+v (completed days plus today)", got, midDayWant)
		}
	})

	t.Run("rounded once", func(t *testing.T) {
		// The lifetime is rounded once, as bytes. Neither the ledger alone
		// nor the two published figures added can stand in for it: with the
		// same bytes on each side, each reads 0.01 when it is 0.006 GB and
		// 0.00 when it is 0.004 GB, while the two together are 0.012 GB and
		// 0.008 GB — 0.01 both times.
		for _, tc := range []struct {
			eachSide int64   // bytes, on the ledger's side and on today's
			alone    float64 // what each side reads published on its own
		}{{6_000_000, 0.01}, {4_000_000, 0.00}} {
			both := dailyAllTime{DownBytes: tc.eachSide, UpBytes: tc.eachSide}
			d.daily = dailyFile{Date: "2026-11-30", DownBytes: tc.eachSide, UpBytes: tc.eachSide, AllTime: both}
			got := d.buildStatus(t0, st, "ONLINE", "").Usage
			if got.DownGB != tc.alone || got.UpGB != tc.alone {
				t.Fatalf("%d bytes on each side: today = %v/%v, want %v (what one side reads alone)",
					tc.eachSide, got.DownGB, got.UpGB, tc.alone)
			}
			if got.AllTimeDownGB != 0.01 || got.AllTimeUpGB != 0.01 {
				t.Fatalf("%d bytes on each side: all-time = %v/%v, want 0.01/0.01 (the bytes summed, rounded once — not %v + %v)",
					tc.eachSide, got.AllTimeDownGB, got.AllTimeUpGB, tc.alone, tc.alone)
			}
		}
	})

	t.Run("fail tick", func(t *testing.T) {
		d.daily = midDay
		if got := d.buildStatusFail(t0, "refused").Usage; got != midDayWant {
			t.Fatalf("a failed tick reports %+v, want the good tick's %+v", got, midDayWant)
		}
	})

	t.Run("local midnight roll", func(t *testing.T) {
		midnight := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
		d.daily = midDay
		d.daily.Date = midnight.AddDate(0, 0, -1).Format("2006-01-02")
		before := d.buildStatus(midnight.Add(-time.Second), st, "ONLINE", "").Usage
		d.rollDaily(midnight)
		after := d.buildStatus(midnight, st, "ONLINE", "").Usage
		if before != midDayWant {
			t.Fatalf("before the roll = %+v, want %+v", before, midDayWant)
		}
		// The roll moves today's bytes into the ledger; the published sum
		// is the same bytes before and after, while today starts at 0.
		if after.AllTimeDownGB != before.AllTimeDownGB || after.AllTimeUpGB != before.AllTimeUpGB {
			t.Fatalf("all-time across the roll = %v → %v, want identical", before, after)
		}
		if after.DownGB != 0 || after.UpGB != 0 {
			t.Fatalf("today after the roll = %+v, want 0", after)
		}
		if d.daily.AllTime.DownBytes != 812_340_000_000 || d.daily.AllTime.UpBytes != 41_560_000_000 {
			t.Fatalf("ledger after the roll = %+v, want today's bytes moved in", d.daily.AllTime)
		}
	})
}

func TestUnmeteredPowerOmitted(t *testing.T) {
	// Not every dish meters power: starlink-grpc-tools documents that
	// unsupported hardware answers 0.0 throughout, and an answer may carry
	// no power_in at all. The daemon published both as a reading — 0 W in
	// status.json, a flat line of 0 in hist.json — and the panel showed
	// "Power 0.0 W" (#10). A dish that answers draws power and never 0 W,
	// so power is published only when a sample says it is metered. hist.json's
	// powerW keeps its n entries either way: the consumer refuses a file
	// whose series differ in length.
	for _, tc := range []struct {
		name     string
		mutate   func(h *dish.DishGetHistoryResponse)
		wantLive float64 // live.powerW; 0 means the key must be absent
		nulls    int     // hist.powerW entries that are null
		zeros    int     // entries that are a real 0 W
		zeroAt   int     // where in the time-ordered series that zero sits
	}{
		{"power_in all zero", func(h *dish.DishGetHistoryResponse) {
			for i := range h.PowerIn {
				h.PowerIn[i] = 0
			}
		}, 0, ringSize, 0, -1},
		{"power_in absent", func(h *dish.DishGetHistoryResponse) { h.PowerIn = nil },
			0, ringSize, 0, -1},
		{"metered", func(*dish.DishGetHistoryResponse) {}, 13.5, 0, 0, -1},
		// A metered dish's own 0 W sample is a reading and stays in the
		// series, where its sample is in time order: slot 400 is entry
		// (400 + 899 - 5) mod 900 with the cursor at 5.
		{"metered, one real zero", func(h *dish.DishGetHistoryResponse) { h.PowerIn[400] = 0 },
			13.5, 0, 1, 394},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			c := mkStub()
			tc.mutate(c.history)
			d := newDaemon(config{
				interval: 2 * time.Second, idleInterval: 10 * time.Second,
				idleHistInterval: time.Minute, mapInterval: time.Minute,
				geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
			}, c)
			d.startWall = t0.Add(-time.Hour)
			d.goodTick(t0, c.status, true, true, 2*time.Second) // active: hist.json is written

			raw := readFile(t, filepath.Join(dir, "status.json"))
			live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
			got, has := live["powerW"]
			switch {
			case tc.wantLive == 0 && (has || strings.Contains(raw, "powerW")):
				t.Fatalf("a dish that does not meter power is published as %v: %s", got, raw)
			case tc.wantLive != 0 && (!has || got != tc.wantLive):
				t.Fatalf("live.powerW = %v, want %v", got, tc.wantLive)
			}

			series, _ := readJSON(t, dir, "hist.json")["powerW"].([]any)
			nulls, zeros := 0, []int{}
			for k, v := range series {
				w, isNum := v.(float64)
				switch {
				case !isNum:
					nulls++
				case w == 0:
					zeros = append(zeros, k)
				case w != 13.5:
					t.Errorf("hist.powerW[%d] = %v, want 13.5", k, w)
				}
			}
			if len(series) != ringSize || nulls != tc.nulls {
				t.Fatalf("hist.powerW = %d entries, %d null; want %d entries, %d null", len(series), nulls, ringSize, tc.nulls)
			}
			if len(zeros) != tc.zeros || (tc.zeros == 1 && zeros[0] != tc.zeroAt) {
				t.Fatalf("hist.powerW holds its 0 W entries at %v, want %d at %v", zeros, tc.zeros, tc.zeroAt)
			}
		})
	}

	t.Run("metered, then power_in stops", func(t *testing.T) {
		// The live figure is the newest reading, not the last one the dish
		// ever sent: once its answers stop carrying power_in there is none,
		// and the samples still in the ring do not keep one alive in
		// status.json. (hist.json shows them until the ring has turned over.)
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; !has || got != 13.5 {
			t.Fatalf("live.powerW = %v while the dish reports power, want 13.5", got)
		}
		c.history = mkHist(7, []float32{20}, []float32{0})
		c.history.PowerIn = nil
		d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
		live, _ = readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; has {
			t.Fatalf("live.powerW = %v after power_in stopped, want no key", got)
		}
	})

	t.Run("metered, then power_in stops at an unchanged cursor", func(t *testing.T) {
		// The dish can answer again before its ring has moved on — no new
		// sample, so ingest() has nothing to apply. That answer is still the
		// dish's latest word on power, and it carries none: the live figure
		// goes with it, not with the next sample. (The completion audit of
		// v1.8.0: the reading used to survive this tick.)
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; !has || got != 13.5 {
			t.Fatalf("live.powerW = %v while the dish reports power, want 13.5", got)
		}
		c.history.PowerIn = nil // the same history answer, cursor still 5
		d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
		if d.lastNewest != 5 {
			t.Fatalf("ring moved to %d, want the unchanged cursor 5 this case is about", d.lastNewest)
		}
		live, _ = readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; has {
			t.Fatalf("live.powerW = %v after power_in stopped at an unchanged cursor, want no key", got)
		}
	})

	t.Run("power_in returns", func(t *testing.T) {
		// Clearing the figure is not a latch: the next answer that carries
		// the ring publishes its newest sample again — the new one, not the
		// reading from before the gap.
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		c.history = mkHist(7, []float32{20}, []float32{0})
		c.history.PowerIn = nil
		d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
		live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; has {
			t.Fatalf("live.powerW = %v while power_in is absent, want no key", got)
		}
		c.history = mkHist(9, []float32{20}, []float32{0})
		for i := range c.history.PowerIn {
			c.history.PowerIn[i] = 20
		}
		d.goodTick(t0.Add(4*time.Second), c.status, false, true, 2*time.Second)
		live, _ = readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; !has || got != float64(20) {
			t.Fatalf("live.powerW = %v once power_in returns, want 20 (the new sample)", got)
		}
	})

	t.Run("power_in returns at an unchanged cursor", func(t *testing.T) {
		// The mirror of the case above: the ring comes back on an answer
		// whose cursor has not moved either, so there is no new sample to
		// apply. The ring's newest slot still holds the sample it measured,
		// and the live figure is taken from it on that tick, not the next.
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		c.history.PowerIn = nil
		d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
		live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; has {
			t.Fatalf("live.powerW = %v while power_in is absent, want no key", got)
		}
		c.history = mkHist(5, []float32{20}, []float32{0}) // the ring is back, cursor still 5
		d.goodTick(t0.Add(4*time.Second), c.status, false, true, 2*time.Second)
		if d.lastNewest != 5 {
			t.Fatalf("ring moved to %d, want the unchanged cursor 5 this case is about", d.lastNewest)
		}
		live, _ = readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; !has || got != 13.5 {
			t.Fatalf("live.powerW = %v once the ring returns at an unchanged cursor, want 13.5", got)
		}
	})

	t.Run("dropped at an advanced cursor, returning at an unchanged one", func(t *testing.T) {
		// Here the answer without the ring did move the ring, so its newest
		// slot is null, and stays null when the ring returns on an answer
		// that does not move it: there is no sample to read until a new one
		// arrives. What is published as live must then be what hist.json
		// shows at its newest slot — nothing — on every tick of the sequence.
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		// agree checks one tick: live.powerW is published exactly when
		// hist.json's newest powerW slot holds a sample, and with its value.
		agree := func(step string, want any) {
			t.Helper()
			live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
			series, _ := readJSON(t, dir, "hist.json")["powerW"].([]any)
			got, has := live["powerW"]
			newest := series[ringSize-1] // oldest→newest: the newest sample is last
			if has != (newest != nil) || has && got != newest {
				t.Fatalf("%s: live.powerW = %v (published %v), hist.json's newest powerW = %v; want them to agree",
					step, got, has, newest)
			}
			if has != (want != nil) || has && got != want {
				t.Fatalf("%s: live.powerW = %v, want %v", step, got, want)
			}
		}
		// Dashboard ticks: hist.json is written on each, as the panel reads it.
		d.goodTick(t0, c.status, true, true, 2*time.Second)
		agree("metered", 13.5)
		c.history = mkHist(7, []float32{20}, []float32{0})
		c.history.PowerIn = nil
		d.goodTick(t0.Add(2*time.Second), c.status, true, true, 2*time.Second)
		agree("power_in dropped, cursor 5 → 7", nil)
		c.history = mkHist(7, []float32{20}, []float32{0})
		d.goodTick(t0.Add(4*time.Second), c.status, true, true, 2*time.Second)
		agree("power_in returns, cursor still 7", nil)
		c.history = mkHist(9, []float32{20}, []float32{0})
		for i := range c.history.PowerIn {
			c.history.PowerIn[i] = 20
		}
		d.goodTick(t0.Add(6*time.Second), c.status, true, true, 2*time.Second)
		agree("a new sample, cursor 7 → 9", float64(20))
	})

	t.Run("before the first history sample", func(t *testing.T) {
		// live.powerW is the ring's newest sample, and there is none yet.
		// status.json is written from the very first good tick all the same.
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, false, 2*time.Second) // idle: no history fetched
		if d.sampled {
			t.Fatal("history was ingested")
		}
		if raw := readFile(t, filepath.Join(dir, "status.json")); strings.Contains(raw, "powerW") {
			t.Fatalf("power is published before the first history sample: %s", raw)
		}
	})

	t.Run("failed tick", func(t *testing.T) {
		// A failed tick measures nothing and publishes the zero live block;
		// that block carries no power either, metered dish or not.
		dir := t.TempDir()
		c := mkStub()
		d := newDaemon(config{dir: dir}, c)
		d.startWall = t0.Add(-time.Hour)
		d.goodTick(t0, c.status, false, true, 2*time.Second)
		d.failTick(t0.Add(2*time.Second), "refused", 2*time.Second, false)
		live, _ := readJSON(t, dir, "status.json")["live"].(map[string]any)
		if got, has := live["powerW"]; has {
			t.Fatalf("a failed tick publishes live.powerW = %v, want no key", got)
		}
	})
}

func TestHostileHistoryShortArrays(t *testing.T) {
	// Marketplace security review: goodTick used to validate only the
	// latency array, so a hostile LAN endpoint answering as the dish could
	// send 900 latencies with an empty/short drop array → index panic in
	// consume → daemon crash loop. Every required array is now validated
	// and a short response is rejected whole, never ingested.
	cases := map[string]func(h *dish.DishGetHistoryResponse){
		"nil drop":   func(h *dish.DishGetHistoryResponse) { h.PopPingDropRate = nil },
		"short drop": func(h *dish.DishGetHistoryResponse) { h.PopPingDropRate = h.PopPingDropRate[:10] },
		"short down": func(h *dish.DishGetHistoryResponse) { h.DownlinkThroughputBps = h.DownlinkThroughputBps[:899] },
		"nil up":     func(h *dish.DishGetHistoryResponse) { h.UplinkThroughputBps = nil },
		"only latencies": func(h *dish.DishGetHistoryResponse) {
			h.PopPingDropRate = nil
			h.DownlinkThroughputBps = nil
			h.UplinkThroughputBps = nil
			h.PowerIn = nil
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := mkStub()
			c.history = mkHist(899, []float32{20}, []float32{0})
			mutate(c.history)
			d := newDaemon(config{
				interval: 2 * time.Second, idleInterval: 10 * time.Second,
				idleHistInterval: time.Minute, mapInterval: time.Minute,
				geoInterval: time.Hour, geoTransitionInterval: time.Hour,
				dir: t.TempDir(),
			}, c)
			d.startWall = t0.Add(-time.Hour)

			d.goodTick(t0, c.status, false, true, 2*time.Second) // must not panic

			if d.sampled {
				t.Fatalf("%s: hostile history was ingested", name)
			}
			// The tick still publishes a healthy status (hist rejected, not
			// the dish): ok true, ONLINE, no crash.
			sf := readJSON(t, d.cfg.dir, "status.json")
			if sf["ok"] != true || sf["state"] != "ONLINE" {
				t.Fatalf("status degraded by rejected history: %v/%v", sf["ok"], sf["state"])
			}
		})
	}
}

func TestConsumeRefusesShortArraysDirectly(t *testing.T) {
	// Defense in depth: consume itself refuses arrays that are not the
	// full ring, even if a future caller skips goodTick's validation.
	c := mkStub()
	c.history = mkHist(899, []float32{20}, []float32{0})
	c.history.PopPingDropRate = c.history.PopPingDropRate[:1]
	d := newDaemon(config{dir: t.TempDir()}, nil)
	d.startWall = t0.Add(-time.Hour)
	res := d.consume(c.history, 5, 899, t0)
	if res.samples != 0 || res.downBytes != 0 {
		t.Fatalf("short-array consume advanced: %+v", res)
	}
	if d.hasHist {
		t.Error("hasHist set by refused consume")
	}
}

func TestHostileNonFiniteFloats(t *testing.T) {
	// Marketplace security review: a hostile endpoint answering as the dish
	// can set any proto float32 to NaN/Inf. encoding/json refuses whole
	// documents containing them, and marshalCompact used to degrade that
	// into "{}" overwriting status.json/hist.json/day-*.json every tick.
	// Three layers now: round() neutralizes, consume skips non-finite
	// samples, and a marshal failure keeps the last good file.
	dir := t.TempDir()
	sent := 0
	realSend := notifySend
	notifySend = func(string, string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	c := mkStub()
	c.status = onlineStatus()
	c.status.PopPingLatencyMs = float32(math.Float32frombits(0x7FC00000)) // NaN
	c.history = mkHist(899, []float32{20}, []float32{0})
	c.history.PopPingLatencyMs[12] = float32(math.Float32frombits(0x7FC00000))
	c.history.PowerIn[12] = float32(math.Float32frombits(0x7F800000)) // +Inf
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)
	d.startWall = t0.Add(-time.Hour)

	d.goodTick(t0, c.status, true, true, 2*time.Second) // active: hist.json is written

	for _, name := range []string{"status.json", "hist.json"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if string(b) == "{}" {
			t.Fatalf("%s collapsed to {}: marshal failure replaced good state", name)
		}
		var probe map[string]any
		if json.Unmarshal(b, &probe) != nil || len(probe) == 0 {
			t.Fatalf("%s is not a full document: %s", name, b)
		}
	}
	// The day file must be a full document too (NaN sample skipped, not fed).
	dayB, err := os.ReadFile(filepath.Join(dir, "dishes", "ut-test", "day-"+t0.Format("20060102")+".json"))
	if err != nil {
		t.Fatalf("read day file: %v", err)
	}
	if strings.Contains(string(dayB), "NaN") {
		t.Error("day file contains NaN")
	}
	_ = sent
}

func TestOutageAnnounceCooldown(t *testing.T) {
	// A hostile endpoint rotating outage start_timestamp_ns per tick must
	// not fork notify-send per tick: the reannounce cooldown bounds it.
	dir := t.TempDir()
	sent := 0
	realSend := notifySend
	notifySend = func(string, string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	c := mkStub()
	c.status = onlineStatus()
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)
	d.startWall = t0.Add(-time.Hour)

	rotating := func(i int) {
		c.history = mkHist(uint64(500+i), []float32{20}, []float32{0})
		c.history.Outages = []*dish.DishOutage{{
			Cause:            dish.DishOutage_BOOTING,
			StartTimestampNs: int64(t0.Add(time.Duration(i)*time.Second).Unix()) * 1e9,
			DurationNs:       1e9,
		}}
	}
	for i := 0; i < 6; i++ {
		rotating(i)
		d.goodTick(t0.Add(time.Duration(i)*2*time.Second), c.status, false, true, 2*time.Second)
	}
	if sent > 4 {
		t.Fatalf("rotating outage starts sent %d notifications in 12s, cooldown not enforced", sent)
	}
	// The same endpoint can also pad the list. Ingestion keeps only the
	// newest maxOutageEntries by start time, whatever order they arrive in,
	// so what is retained and re-sorted per active tick stays bounded.
	padded := func(order string) []*dish.DishOutage {
		list := make([]*dish.DishOutage, 5000)
		for i := range list {
			start := i + 1
			switch order {
			case "descending":
				start = 5000 - i
			case "shuffled": // 7919 is coprime to 5000: a permutation
				start = (i*7919)%5000 + 1
			}
			list[i] = &dish.DishOutage{Cause: dish.DishOutage_BOOTING, StartTimestampNs: int64(start) * 1e9, DurationNs: 1e9}
		}
		return list
	}
	for _, order := range []string{"ascending", "descending", "shuffled"} {
		c.history = mkHist(uint64(600), []float32{20}, []float32{0})
		c.history.Outages = padded(order)
		d.goodTick(t0.Add(time.Minute), c.status, true, true, 2*time.Second)
		if len(d.lastOutages) != maxOutageEntries {
			t.Fatalf("%s: retained %d outages, want %d", order, len(d.lastOutages), maxOutageEntries)
		}
		if first, last := d.lastOutages[0].Start, d.lastOutages[len(d.lastOutages)-1].Start; first != 5000-maxOutageEntries+1 || last != 5000 {
			t.Fatalf("%s: kept starts %d..%d, want %d..5000 (the newest)", order, first, last, 5000-maxOutageEntries+1)
		}
	}
	// Notifications come out of one bucket whatever fires them (a fresh
	// daemon starts with it full): a burst is capped at notifyBurst and then
	// trickles back at one per notifyRefill. A suppressed notification still
	// leaves its event.
	d3 := newDaemon(config{dir: t.TempDir()}, nil)
	sent = 0
	for i := 0; i < 30; i++ {
		d3.emit(event{Type: "alert_set", ID: fmt.Sprintf("a%d", i)}, "Starlink alert", "x")
	}
	if sent != notifyBurst {
		t.Fatalf("a burst of 30 notifications sent %d, want %d", sent, notifyBurst)
	}
	if n := strings.Count(readFile(t, filepath.Join(d3.cfg.dir, "events.jsonl")), `"type":"alert_set"`); n != 30 {
		t.Fatalf("events.jsonl holds %d of 30 alert_set events: suppression must not drop events", n)
	}
	// Tokens return with the clock: 25 s later two more fit, the third waits.
	d3.notifyAt = time.Now().Add(-25 * time.Second)
	for i := 0; i < 3; i++ {
		d3.emit(event{Type: "alert_set", ID: "later"}, "Starlink alert", "x")
	}
	if sent != notifyBurst+2 {
		t.Fatalf("after a 25 s pause %d more were sent, want 2 (one token per %s)", sent-notifyBurst, notifyRefill)
	}
	// A real dish's static start still announces exactly once.
	d2 := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: t.TempDir(),
	}, mkStub())
	d2.warm = true
	sent = 0
	fixed := []*dish.DishOutage{{
		Cause:            dish.DishOutage_BOOTING,
		StartTimestampNs: (t0.Unix() - 5) * 1e9,
		DurationNs:       3e9,
	}}
	d2.observeDishOutages(fixed, t0, 4*time.Second)
	d2.observeDishOutages(fixed, t0.Add(time.Second), 4*time.Second)
	if sent != 1 {
		t.Fatalf("fixed start announced %d times, want 1 (watermark)", sent)
	}
}

func TestRotatingIDDebounce(t *testing.T) {
	// A hostile endpoint rotating device ids per tick must not create a
	// partition per tick: the debounce means a strictly rotating attacker
	// creates none, and the LRU cap bounds slow churn.
	dir := t.TempDir()
	c := mkStub()
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)
	d.startWall = t0.Add(-time.Hour)

	for i := 0; i < 50; i++ {
		c.status = statusWithID(fmt.Sprintf("fake-%02d", i))
		c.history = mkHist(uint64(500+i), []float32{20}, []float32{0})
		d.goodTick(t0.Add(time.Duration(i)*time.Second), c.status, false, true, 2*time.Second)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "dishes"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 2 {
		t.Fatalf("rotating ids created %d partitions, want <= 2 (initial adopt only)", len(entries))
	}

	// The same endpoint can also send hostile-sized identity strings. They
	// are clipped once at the boundary and THAT id is the dish everywhere:
	// an answer differing only past the cap is the same dish, and no state
	// file ever carries more than the cap.
	want := strings.Repeat("u", maxDishStrRunes)
	// Control and format characters (newline, ESC, a bidi override) are
	// dropped before the cap counts.
	c.status = statusWithID(strings.Repeat("u", 40) + "\n\x1b\u202e" + strings.Repeat("u", 260))
	c.status.DeviceInfo.HardwareVersion = "\u202e" + strings.Repeat("h", 300)
	c.status.DeviceInfo.SoftwareVersion = strings.Repeat("s", 300)
	c.history = mkHist(uint64(600), []float32{20}, []float32{0})
	d.goodTick(t0.Add(time.Minute), c.status, false, true, 2*time.Second) // a new id: first answer only pends
	// A new id: the first answer only pends, and the pending tick publishes
	// that id beside the partition STILL being written — the adopted dish's,
	// never the pending one's.
	if dish, _ := readJSON(t, dir, "status.json")["dish"].(map[string]any); dish["id"] != want || dish["dir"] != "fake-00" {
		t.Fatalf("pending tick: dish = %v, want the pending id beside dir %q", dish, "fake-00")
	}
	c.status.DeviceInfo.Id += "tail-beyond-the-cap"                                     // same clipped id
	d.goodTick(t0.Add(time.Minute+2*time.Second), c.status, false, true, 2*time.Second) // second: switches
	if d.dishID != want {
		t.Fatalf("dishID = %q (%d bytes), want the clipped %d-rune id", d.dishID, len(d.dishID), maxDishStrRunes)
	}
	if _, err := os.Stat(d.partitionDir(want)); err != nil {
		t.Fatalf("partition for the clipped id missing: %v", err)
	}
	// Fail ticks republish the identity of the last good answer.
	d.failTick(t0.Add(time.Minute+4*time.Second), "refused", 2*time.Second, false)
	if dish, _ := readJSON(t, dir, "status.json")["dish"].(map[string]any); dish["id"] != want || dish["dir"] != want ||
		dish["hw"] != strings.Repeat("h", maxDishStrRunes) || dish["sw"] != strings.Repeat("s", maxDishStrRunes) {
		t.Fatalf("status.json dish = %v, want every field clipped to %d runes and dir naming the partition", dish, maxDishStrRunes)
	}
	if cfg := readJSON(t, dir, "config.json"); cfg["lastDish"] != want {
		t.Fatalf("config lastDish = %q, want the clipped id", cfg["lastDish"])
	}
	if ev := readFile(t, filepath.Join(dir, "events.jsonl")); !strings.Contains(ev, `"type":"dish_switch","from":"fake-00","to":"`+want+`"`) {
		t.Fatalf("events.jsonl dish_switch does not carry the clipped id: %s", ev)
	}
	for _, name := range []string{"status.json", "config.json", "events.jsonl"} {
		for _, letter := range []string{"u", "h", "s"} {
			if strings.Contains(readFile(t, filepath.Join(dir, name)), strings.Repeat(letter, maxDishStrRunes+1)) {
				t.Fatalf("%s carries a %s-run longer than the cap", name, letter)
			}
		}
	}
}

func TestControlLineTruncation(t *testing.T) {
	// The control socket must reject oversize or unterminated lines instead
	// of acting on a truncated prefix that normalizes to a different target,
	// must assemble a command that arrives in several writes before it acts,
	// and must never acknowledge a command it dropped.
	type scase struct {
		name      string
		writes    []string // sent in order, with a pause between them
		busy      bool     // the daemon's command channel is already full
		wantReply string
		wantFwd   string // what the tick loop is left holding
	}
	one := func(s string) []string { return []string{s} }
	for _, tc := range []scase{
		{"normal length", one("set host 192.168.100.1:9200\n"), false, "ok", "set host 192.168.100.1:9200"},
		{"long but legal target forwards whole", one("set host " + strings.Repeat("a", 245) + ":9200\n"), false, "ok", "set host " + strings.Repeat("a", 245) + ":9200"},
		{"max legal target still fits", one("set host " + strings.Repeat("a", 253) + "\n"), false, "ok", "set host " + strings.Repeat("a", 253)},
		{"oversize line rejected", one("set host " + strings.Repeat("a", 600) + "\n"), false, "bad", ""},
		{"split write is assembled before acting", []string{"set host 1.", "2.3.4:9200\n"}, false, "ok", "set host 1.2.3.4:9200"},
		{"bytes after the newline are ignored", one("close\njunk"), false, "ok", "close"},
		{"dropped command is not acknowledged", one("close\n"), true, "busy", "occupied"},
		{"alive heartbeat is forwarded like open and close", one("alive\n"), false, "ok", "alive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			ch := make(chan string, 1)
			if tc.busy {
				ch <- "occupied"
			}
			go serveControlConn(server, ch)
			client.SetDeadline(time.Now().Add(2 * time.Second))
			go func() {
				for _, w := range tc.writes {
					io.WriteString(client, w)
					time.Sleep(20 * time.Millisecond)
				}
			}()
			// Single reader on the client end: the daemon's reply.
			buf := make([]byte, 16)
			var reply string
			for {
				n, err := client.Read(buf)
				reply += string(buf[:n])
				if err != nil || strings.Contains(reply, "\n") {
					break
				}
			}
			<-time.After(50 * time.Millisecond)
			got := ""
			select {
			case got = <-ch:
			default:
			}
			if !strings.HasPrefix(reply, tc.wantReply) {
				t.Fatalf("reply = %q, want %q", reply, tc.wantReply)
			}
			if got != tc.wantFwd {
				t.Fatalf("forwarded = %q, want %q", got, tc.wantFwd)
			}
		})
	}
	// A line that never gets its newline is not a command, even when the
	// peer closes cleanly: "set host 1." must not be applied as a target.
	// A pipe cannot half-close, so this one runs over a real Unix socket.
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "ctl"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan string, 1)
	go serveControlConn(server, ch)
	if _, err := io.WriteString(client, "set host 1."); err != nil {
		t.Fatal(err)
	}
	if err := client.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	client.SetReadDeadline(time.Now().Add(2 * time.Second))
	reply, err := io.ReadAll(client) // the daemon replies, then closes
	if err != nil || strings.TrimSpace(string(reply)) != "bad" {
		t.Fatalf("unterminated line: reply=%q err=%v, want bad", reply, err)
	}
	select {
	case got := <-ch:
		t.Fatalf("unterminated line was forwarded: %q", got)
	default:
	}
	// Every forwarded command is a liveness signal. Under -idle-exit the
	// deadline starts one period out, moves a full period past each command,
	// and the main loop's wait never sleeps past it.
	cfg := config{interval: 2 * time.Second, idleInterval: 10 * time.Second, idleExit: time.Minute}
	d := newDaemon(cfg, nil)
	if until := time.Until(d.idleExitAt); until > time.Minute || until < 55*time.Second {
		t.Fatalf("idle deadline starts %v after start, want one full period", until)
	}
	now := time.Now()
	d.idleExitAt = now.Add(4 * time.Second)
	if got, want := d.nextWake(), 4*time.Second; got > want || want-got > time.Second {
		t.Fatalf("nextWake = %v, want the idle deadline at %v rather than the 10 s tick", got, want)
	}
	if d.idleExpired(now.Add(3 * time.Second)) {
		t.Fatal("idle expired before the deadline")
	}
	d.applyControl("alive", now.Add(2*time.Second))
	if want := now.Add(2 * time.Second).Add(time.Minute); !d.idleExitAt.Equal(want) {
		t.Fatalf("idle deadline = %v after a heartbeat, want %v", d.idleExitAt, want)
	}
	if got, want := d.nextWake(), 10*time.Second; got > want || want-got > time.Second {
		t.Fatalf("nextWake = %v after a heartbeat, want the 10 s tick (the deadline is further out)", got)
	}
	d.idleExitAt = now // the deadline passed with nothing heard since
	if !d.idleExpired(now.Add(time.Second)) {
		t.Fatal("idle deadline passed without a command: want expired")
	}
	// Without the flag none of this exists: never expired, plain tick delay.
	cfg.idleExit = 0
	off := newDaemon(cfg, nil)
	if off.idleExpired(now.Add(time.Hour)) {
		t.Fatal("idle exit armed without -idle-exit")
	}
	if got, want := off.nextWake(), 10*time.Second; got > want || want-got > time.Second {
		t.Fatalf("nextWake = %v without -idle-exit, want the 10 s tick", got)
	}
}

func TestToObsMapRejectsIncoherentGrid(t *testing.T) {
	// The dish endpoint is unauthenticated and the QML consumer loops
	// rows*cols on the GUI thread, re-parsing hist.json every 2 s: a map
	// that is not a coherent, bounded grid is rejected whole — never
	// silently, the reason is what the daemon logs.
	grid := func(n int, v float32) []float32 {
		s := make([]float32, n)
		for i := range s {
			s[i] = v
		}
		return s
	}
	for _, tc := range []struct {
		name       string
		rows, cols uint32
		snr        []float32
		why        string // what the logged reason must say
	}{
		{"hostile 1e6 dims", 1000000, 1000000, []float32{1}, fmt.Sprintf("rows 1000000 > %d", maxObsMapDim)},
		{"uint32-max dims", math.MaxUint32, math.MaxUint32, []float32{1}, fmt.Sprintf("rows %d > %d", uint64(math.MaxUint32), maxObsMapDim)},
		{"zero rows", 0, 4, nil, "rows 0 < 1"},
		{"zero cols", 4, 0, nil, "cols 0 < 1"},
		{"dim above the bound", maxObsMapDim + 1, 1, grid(maxObsMapDim+1, 0), fmt.Sprintf("rows %d > %d", maxObsMapDim+1, maxObsMapDim)},
		{"fewer cells than declared", 4, 4, []float32{1, 2, 3}, "3 cells, want rows*cols = 16"},
		{"trailing cells", 4, 4, grid(17, 0), "17 cells, want rows*cols = 16"},
		{"cell above the range", 4, 4, append(grid(15, 0), 1.01), "cell 1.01 outside [-1, 1]"},
		{"cell below the range", 4, 4, append(grid(15, 0), -1.01), "cell -1.01 outside [-1, 1]"},
		// Finiteness is judged on the raw cell: round() would turn NaN/Inf
		// into 0 and pass a hostile cell off as a clear one.
		{"NaN cell", 1, 2, []float32{float32(math.NaN()), 0}, "non-finite cell NaN"},
		{"+Inf cell", 1, 2, []float32{float32(math.Inf(1)), 0}, "non-finite cell +Inf"},
		{"-Inf cell", 1, 2, []float32{float32(math.Inf(-1)), 0}, "non-finite cell -Inf"},
	} {
		m, why := toObsMap(&dish.DishGetObstructionMapResponse{NumRows: tc.rows, NumCols: tc.cols, Snr: tc.snr})
		if m != nil {
			t.Errorf("%s: accepted %dx%d", tc.name, m.Rows, m.Cols)
		} else if !strings.Contains(why, tc.why) {
			t.Errorf("%s: reason = %q, want it to say %q", tc.name, why, tc.why)
		}
	}
	// A missing map is refused with a reason too: no refusal is silent.
	if m, why := toObsMap(nil); m != nil || why == "" {
		t.Fatalf("nil map: %v, %q; want refused with a reason", m, why)
	}
	// The real dish shape (CONTRACT.md: 123x123) and a grid at the bound
	// are accepted with exactly rows*cols rounded cells, and no reason.
	for _, tc := range []struct {
		name       string
		rows, cols int
		cell       float32
		want       float64
	}{
		{"real dish 123x123", 123, 123, -1, -1},
		{"bound 256x256", maxObsMapDim, maxObsMapDim, 0.1, 0.1},
	} {
		m, why := toObsMap(&dish.DishGetObstructionMapResponse{
			NumRows: uint32(tc.rows), NumCols: uint32(tc.cols), MaxThetaDeg: 90, Snr: grid(tc.rows*tc.cols, tc.cell)})
		if m == nil {
			t.Fatalf("%s: coherent map rejected: %s", tc.name, why)
		}
		if why != "" {
			t.Fatalf("%s: accepted, yet a reason came back: %q", tc.name, why)
		}
		if m.Rows != tc.rows || m.Cols != tc.cols || len(m.Snr) != tc.rows*tc.cols {
			t.Fatalf("%s: got %dx%d with %d cells", tc.name, m.Rows, m.Cols, len(m.Snr))
		}
		for _, v := range m.Snr {
			if v != tc.want {
				t.Fatalf("%s: cell = %v, want %v", tc.name, v, tc.want)
			}
		}
	}
	// 1 (a valid cell) is accepted like any other, beside the -1 sentinel.
	if m, why := toObsMap(&dish.DishGetObstructionMapResponse{NumRows: 1, NumCols: 2, Snr: []float32{1, -1}}); m == nil || why != "" || m.Snr[0] != 1 || m.Snr[1] != -1 {
		t.Fatalf("edge cells: %+v (%q)", m, why)
	}
}

func TestMapRefusalLoggedOncePerReason(t *testing.T) {
	// The reason has to reach the journal of a default install: the shipped
	// unit passes no -v, and behind warn the line was verbose-only — and
	// since every good status tick reset warn's key, with -v a continuing
	// refusal repeated on every attempt. It is printed unconditionally now,
	// bounded: once per distinct reason, until the reason changes or a map
	// is accepted again.
	log := filepath.Join(t.TempDir(), "stderr")
	f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	realStderr := osStderr
	osStderr = f
	t.Cleanup(func() { osStderr = realStderr; f.Close() })

	// verbose stays false: the default, and what the shipped unit runs with.
	c := mkStub()
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: t.TempDir(),
	}, c)
	d.startWall = t0.Add(-time.Hour)
	at := t0
	attempt := func(res *dish.DishGetObstructionMapResponse) string { // one dashboard tick with the map due
		c.mapRes = res
		d.goodTick(at, c.status, true, false, 2*time.Second)
		at = d.lastMap.Add(d.cfg.mapInterval).Add(time.Second)
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	zeroRows := &dish.DishGetObstructionMapResponse{}
	shortGrid := &dish.DishGetObstructionMapResponse{NumRows: 4, NumCols: 4, Snr: []float32{1, 2, 3}}
	grid := &dish.DishGetObstructionMapResponse{NumRows: 4, NumCols: 4, Snr: make([]float32, 16)}
	const whyRows = "starlinkd: obstruction_map: rejected (rows 0 < 1)\n"
	const whyCells = "starlinkd: obstruction_map: rejected (3 cells, want rows*cols = 16)\n"
	for _, tc := range []struct {
		name string
		res  *dish.DishGetObstructionMapResponse
		want string // the whole of stderr so far: nothing but refusal lines
	}{
		{"first refusal", zeroRows, whyRows},
		{"the same refusal again", zeroRows, whyRows},
		{"another reason", shortGrid, whyRows + whyCells},
		{"that reason again", shortGrid, whyRows + whyCells},
		{"a map is accepted", grid, whyRows + whyCells},
		{"re-armed: the first reason again", zeroRows, whyRows + whyCells + whyRows},
	} {
		if got := attempt(tc.res); got != tc.want {
			t.Errorf("%s: stderr = %q, want %q", tc.name, got, tc.want)
		}
	}
	if d.mapData == nil || d.mapData.Rows != 4 {
		t.Fatalf("accepted map not kept across the refusals: %+v", d.mapData)
	}
}

func TestFailTickNotifyWarmGate(t *testing.T) {
	// Cold start against an unreachable dish: no notification spam. After the
	// first good tick (warm), a fresh outage notifies.
	sent := 0
	realSend := notifySend
	notifySend = func(summary, body string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	d := newDaemon(config{}, nil)
	d.cfg.dir = t.TempDir() // failTick persists; keep writes out of CWD
	d.startWall = t0.Add(-time.Hour)
	// The canonical at-home dark-dish case with no LAN signal: fresh egress
	// says Starlink, which keeps the link CONFIRMED while the RPC is down.
	// No route change ever happened (lastRouteChangedUnix = 0), so the geo
	// trivially postdates it and the outage gate stays open.
	d.geo = geoInfo{Ts: t0.Unix() - 5, IsStarlink: true, ASN: starlinkASN, Org: "SpaceX"}
	d.link = linkInfo{OnStarlink: true, Reason: "egress", Since: t0.Unix()}
	d.lastPositive = t0.Unix()
	for i := 0; i < 3; i++ {
		d.failTick(t0.Add(time.Duration(i)*2*time.Second), "refused", 2*time.Second, false)
	}
	if sent != 0 {
		t.Fatalf("cold-start failures sent %d notifications, want 0", sent)
	}

	d.warm = true // first good tick happened
	d.failed = 0
	d.failTick(t0.Add(10*time.Second), "refused", 2*time.Second, false)
	d.failTick(t0.Add(12*time.Second), "refused", 2*time.Second, false)
	if sent != 1 {
		t.Fatalf("post-warm outage sent %d notifications, want 1", sent)
	}
}

func TestEgressOutageRouteGate(t *testing.T) {
	// An egress-confirmed outage must not fire from a geo answer that
	// predates the current default route: "left home, the new network is
	// dead" is leaving, not dish downtime — even though the stale home geo
	// still says AS14593.
	sent := 0
	realSend := notifySend
	notifySend = func(summary, body string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	d := newDaemon(config{}, nil)
	d.cfg.dir = t.TempDir()
	d.startWall = t0.Add(-time.Hour)
	d.warm = true
	d.lastRouteChangedUnix = t0.Unix() // route changed now: just left home
	// Stale home answer, captured before the route change.
	d.geo = geoInfo{Ts: t0.Unix() - 60, IsStarlink: true, ASN: starlinkASN, Org: "SpaceX"}
	d.link = linkInfo{OnStarlink: true, Reason: "egress", Since: t0.Unix() - 3600}
	d.lastPositive = t0.Unix() - 60

	for i := 0; i < 3; i++ {
		d.failTick(t0.Add(time.Duration(i)*10*time.Second), "refused", 10*time.Second, false)
	}
	if sent != 0 || d.openOutage != nil {
		t.Fatalf("stale pre-change geo raised an outage: sent=%d track=%v", sent, d.openOutage)
	}

	// The next egress answer is captured after the route change and still
	// says Starlink: the machine genuinely sits on the dish's network, so
	// the persisting RPC failure is real downtime and fires.
	d.geo = geoInfo{Ts: t0.Unix() + 35, IsStarlink: true, ASN: starlinkASN, Org: "SpaceX"}
	d.failTick(t0.Add(40*time.Second), "refused", 10*time.Second, false)
	d.failTick(t0.Add(50*time.Second), "refused", 10*time.Second, false)
	if sent != 1 || d.openOutage == nil {
		t.Fatalf("post-change egress outage did not fire: sent=%d track=%v", sent, d.openOutage)
	}
}

func TestEgressOutageDishOKGate(t *testing.T) {
	// Mirror of TestEgressOutageRouteGate: the gate also opens when an
	// identity-verified dish answer postdates the route change — a real
	// at-home dish outage behind a transient route change still notifies,
	// even when egress lookups keep failing (dish deaths normally take the
	// internet down with them).
	sent := 0
	realSend := notifySend
	notifySend = func(summary, body string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	d := newDaemon(config{}, nil)
	d.cfg.dir = t.TempDir()
	d.startWall = t0.Add(-time.Hour)
	d.warm = true
	d.lastRouteChangedUnix = t0.Unix() // route changed now (transient, at home)
	// Stale home geo from before the change; post-change lookups keep
	// failing, so it stays the freshest answer.
	d.geo = geoInfo{Ts: t0.Unix() - 60, IsStarlink: true, ASN: starlinkASN, Org: "SpaceX"}
	d.link = linkInfo{OnStarlink: true, Reason: "egress", Since: t0.Unix() - 3600, LastDishOK: t0.Unix() - 120}
	d.lastPositive = t0.Unix() - 60

	for i := 0; i < 3; i++ {
		d.failTick(t0.Add(time.Duration(i)*10*time.Second), "refused", 10*time.Second, false)
	}
	if sent != 0 || d.openOutage != nil {
		t.Fatalf("pre-change dish answer did not suppress: sent=%d track=%v", sent, d.openOutage)
	}

	// One identity-verified answer at +20 (dish blipped back once): the
	// machine is provably on the dish's network now, so a persisting
	// RPC failure is real downtime and fires.
	d.link.LastDishOK = t0.Unix() + 20
	d.failTick(t0.Add(40*time.Second), "refused", 10*time.Second, false)
	d.failTick(t0.Add(50*time.Second), "refused", 10*time.Second, false)
	if sent != 1 || d.openOutage == nil {
		t.Fatalf("post-change dish answer did not re-arm the gate: sent=%d track=%v", sent, d.openOutage)
	}
}

func TestNotADishAnswer(t *testing.T) {
	// A device that answers the RPC without dish identity — e.g. a cable
	// modem or router holding 192.168.100.1 — must NOT count as dish
	// evidence: the tick fails with an explicit error, the link never reports
	// reason "dish", and no outage machinery runs.
	sent := 0
	realSend := notifySend
	notifySend = func(string, string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	now := time.Now()
	for name, status := range map[string]*dish.DishGetStatusResponse{
		"nil answer":     nil,
		"no device info": {},
	} {
		t.Run(name, func(t *testing.T) {
			c := mkStub()
			c.status = status
			d := newDaemon(config{
				interval: 2 * time.Second, idleInterval: 10 * time.Second,
				idleHistInterval: time.Minute, mapInterval: time.Minute,
				geoInterval: time.Hour, geoTransitionInterval: time.Hour,
			}, c)
			d.cfg.dir = t.TempDir()
			d.warm = true
			// Fresh non-Starlink egress (a cable ISP): classification there
			// rests entirely on dish identity, which the stub mocks out.
			d.geo = geoInfo{Ts: now.Unix(), IsStarlink: false, ASN: "AS11404", Org: "Qwest"}
			d.link = linkInfo{OnStarlink: false, Reason: "egress-other", Since: now.Unix()}
			d.lastDishOK = true
			d.link.LastDishOK = now.Unix() - 10 // must NOT be renewed without identity

			d.tick(false)

			if sent != 0 {
				t.Fatalf("identity failure sent %d notifications, want 0", sent)
			}
			sf := readJSON(t, d.cfg.dir, "status.json")
			if sf["ok"] != false || sf["state"] != "OFFLINE" {
				t.Fatalf("tick did not fail: ok=%v state=%v", sf["ok"], sf["state"])
			}
			// No identity yet: the state root is written, no partition, so
			// dish.dir is absent rather than empty or a guess.
			if dish, _ := sf["dish"].(map[string]any); dish["dir"] != nil {
				t.Fatalf("dish.dir = %v before any identity, want the field absent", dish["dir"])
			}
			if err, _ := sf["error"].(string); !strings.Contains(err, "not answering as a Starlink dish") {
				t.Fatalf("error = %q", err)
			}
			link, _ := sf["link"].(map[string]any)
			if link["reason"] == "dish" {
				t.Fatalf("reason = %v, no dish identity means no dish evidence", link["reason"])
			}
			if link["lastDishOK"].(float64) != float64(now.Unix()-10) {
				t.Fatalf("lastDishOK = %v, want untouched %d", link["lastDishOK"], now.Unix()-10)
			}
		})
	}
	// The other way this field gets text is an RPC failure, and that text is
	// the peer's own: the whole "code: message" is clipped on the way in.
	code := "Unknown: "
	if got, want := rpcErr(status.Error(codes.Unknown, strings.Repeat("e", 1000))), code+strings.Repeat("e", maxRPCErrorRunes-len(code)); got != want {
		t.Fatalf("rpcErr = %d runes, want %d (code + message, clipped as a whole)", len(got), len(want))
	}
}

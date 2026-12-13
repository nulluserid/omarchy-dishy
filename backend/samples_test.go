package main

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	api "starlinkd/gen/spacex_api/device/device"
	dish "starlinkd/gen/spacex_api/device/dish"
)

// Replay the paired capture through the RPC stub and read the published
// files, so the cursor convention is checked independently of the decoder.
func TestHistoryCapture(t *testing.T) {
	load := func(name string) *api.Response {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", name+".real.json"))
		if err != nil {
			t.Fatal(err)
		}
		r := &api.Response{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	c := mkStub()
	c.mapRes = &dish.DishGetObstructionMapResponse{NumRows: 1, NumCols: 1, Snr: []float32{1}}
	c.status = load("status").GetDishGetStatus()
	c.history = load("history").GetDishGetHistory()
	var matched []int
	for i, down := range c.history.DownlinkThroughputBps {
		if down == c.status.DownlinkThroughputBps && c.history.UplinkThroughputBps[i] == c.status.UplinkThroughputBps {
			matched = append(matched, i)
		}
	}
	if len(matched) != 1 || matched[0] != 592 || c.history.Current != 3293 {
		t.Fatalf("cursor %d: paired rates match slots %v", c.history.Current, matched)
	}
	dir := t.TempDir()
	d := newDaemon(config{dir: dir}, c)
	d.goodTick(t0, c.status, true, true, 0)
	status := readJSON(t, dir, "status.json")
	hist := readJSON(t, dir, "hist.json")
	live := status["live"].(map[string]any)
	lat := status["lat5m"].(map[string]any)
	if hist["ts"] != float64(t0.Unix()) || status["sampleTs"] != hist["ts"] {
		t.Fatalf("end times: status %v, hist %v", status["sampleTs"], hist["ts"])
	}
	for _, key := range []string{"downMbps", "upMbps"} {
		if got := hist[key].([]any)[899]; got != live[key] {
			t.Errorf("newest %s = %v, want live %v", key, got, live[key])
		}
	}
	if lat["p95"] != 25.2 || jsonNum(t, lat, "samples") == 0 {
		t.Fatalf("lat5m = %v, want p95 25.2", lat)
	}
	t.Logf("current=3293, only slot 592 matches both rates; chart tail %.2f/%.2f Mbps; p95 %.1f ms (%v replies)", live["downMbps"], live["upMbps"], lat["p95"], lat["samples"])
}

func TestChangingSamples(t *testing.T) {
	d := newDaemon(config{}, nil)
	h := mkHist(899, []float32{20}, []float32{0})
	d.ingest(h, 1000, true, t0)
	h.Current = 902
	for k, slot := range []int{899, 0, 1} {
		h.DownlinkThroughputBps[slot] = float32(k+1)*1e6 + 3.5
		h.UplinkThroughputBps[slot] = float32(k+1)*1e5 + 1
		h.PowerIn[slot] = float32(11 + k)
	}
	h.DownlinkThroughputBps[2] = 99e6 // beyond the exclusive end
	end := t0.Add(3 * time.Second)
	r := d.ingest(h, 1003, true, end.Add(600*time.Millisecond))
	if r.samples != 3 || len(r.usage) != 3 {
		t.Fatalf("new samples = %+v", r)
	}
	// The reader supplies every valid sample; only the ledger applies its cutoff.
	status := onlineStatus()
	d.dishID, d.link.OnStarlink = status.DeviceInfo.Id, true
	d.daily = dailyFile{Version: dailyVersion, Date: end.Format(time.DateOnly), Cutoff: end.Unix()}
	d.bookHistory(end, status, h.Current, r.usage)
	if d.daily.Checkpoint.Counter != 902 || d.daily.DownBytes != 0 || d.daily.UpBytes != 0 || d.daily.ObservedS != 0 {
		t.Fatalf("pre-cutoff samples advanced usage: %+v", d.daily)
	}
	chart := d.buildHist(end)
	for k, s := range r.usage {
		if s.counter != uint64(900+k) || !s.wall.Equal(t0.Add(time.Duration(k+1)*time.Second)) ||
			s.downBps != float64(k+1)*1e6+3.5 || s.upBps != float64(k+1)*1e5+1 {
			t.Fatalf("sample %d = %+v", k, s)
		}
		if v := chart.DownMbps[897+k]; v == nil || *v != float64(k+1) {
			t.Fatalf("chart tail[%d] = %v", k, v)
		}
	}
	if d.lastPowerW != 13 || chart.Ts != end.Unix() {
		t.Fatalf("end power %v, ts %v", d.lastPowerW, chart.Ts)
	}
	if replay := d.ingest(h, 1005, true, end.Add(2*time.Second)); len(replay.usage) != 0 {
		t.Fatal("replay counted twice")
	}
	t.Log("899 → 902: counters 900–902, slots 899/0/1, chart 1/2/3 Mbps, newest 13 W, replay 0")
}

func TestIngestZeroAndMaxCounter(t *testing.T) {
	d := newDaemon(config{}, nil)
	h := mkHist(0, []float32{20}, []float32{0})
	r := d.ingest(h, 0, false, t0)
	if len(r.usage) != 0 || d.lastPowerW != 0 || d.buildHist(t0).Ts != 0 || d.hasHist {
		t.Fatal("counter 0 invented samples")
	}
	h.Current = math.MaxUint64
	h.PowerIn[(h.Current-1)%ringSize] = 19
	r = d.ingest(h, 0, false, t0.Add(time.Hour))
	if len(r.usage) != ringSize || r.usage[0].counter != math.MaxUint64-899 ||
		r.usage[899].counter != math.MaxUint64 || d.lastPowerW != 19 {
		t.Fatal("unsigned counter truncated before bounding")
	}
}

func TestIngestBootCountChange(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.lastStatus = onlineStatus()
	h := mkHist(900, []float32{20}, []float32{0})
	d.ingest(h, 1000, true, t0)
	d.lastStatus.DeviceInfo.Bootcount++
	h.Current++
	r := d.ingest(h, 1001, true, t0.Add(time.Second))
	if len(r.usage) != 0 || d.hasHist || d.sampleTs() != 0 || d.lastPowerW != 0 {
		t.Fatal("ambiguous boot change accepted as a continuous stream")
	}
}

func TestIngestTransientRegression(t *testing.T) {
	d := newDaemon(config{}, nil)
	h := mkHist(10000, []float32{20}, []float32{0})
	d.ingest(h, 12000, true, t0)
	for i, cur := range []uint64{50, 10000, 10001} {
		h.Current = cur
		r := d.ingest(h, 12001+uint64(i), true, t0.Add(time.Duration(i+1)*time.Second))
		if i < 2 && len(r.usage) != 0 {
			t.Fatalf("counter %d replayed %d seconds", cur, len(r.usage))
		}
		if i == 2 && (len(r.usage) != 1 || r.usage[0].counter != 10001) {
			t.Fatalf("new sample after regression: %+v", r)
		}
	}
}

func TestInvalidReusedSlots(t *testing.T) {
	d := newDaemon(config{}, nil)
	h := mkHist(900, []float32{20}, []float32{0})
	d.ingest(h, 1000, true, t0)
	h.Current += 8
	h.DownlinkThroughputBps[0] = 0
	h.UplinkThroughputBps[0] = 0
	h.UplinkThroughputBps[1] = -1
	h.DownlinkThroughputBps[2] = math.MaxFloat32
	h.PopPingLatencyMs[3] = float32(math.NaN())
	h.PopPingDropRate[4] = 1.1
	h.DownlinkThroughputBps[5] = float32(math.Inf(1))
	h.PopPingLatencyMs[6] = 0 // phantom
	h.PopPingLatencyMs[7] = -1
	r := d.ingest(h, 1008, true, t0.Add(8*time.Second))
	if len(r.usage) != 1 || r.usage[0].counter != 901 || r.usage[0].downBps != 0 || r.usage[0].upBps != 0 {
		t.Fatalf("wanted only the measured zero, got %+v", r.usage)
	}
	for i, series := range d.arrays {
		for slot := 1; slot < 8; slot++ {
			if series[slot] != nil {
				t.Fatalf("series %d retained old slot %d", i, slot)
			}
		}
	}
	if d.lastPowerW != 0 {
		t.Fatal("stale power published")
	}
}

func TestSampleWindowsAndFrozenCursor(t *testing.T) {
	d := newDaemon(config{}, nil)
	h := mkHist(917, []float32{100}, []float32{0})
	for k := range 300 {
		slot := (916 - k) % ringSize
		h.PopPingLatencyMs[slot] = 20
		if k < 60 {
			h.PopPingDropRate[slot] = 1
			h.PopPingLatencyMs[slot] = 0
		}
	}
	d.ingest(h, 1000, true, t0)
	lat, drop := d.historyStats(t0)
	if lat.Samples != 240 || lat.P95 != 20 || drop.Samples != 900 || drop.Ratio != 0.0667 {
		t.Fatalf("last minute dropped: latency %+v drop %+v", lat, drop)
	}
	now := t0.Add(240 * time.Second)
	d.ingest(h, 1240, true, now)
	s := d.buildStatus(now, onlineStatus(), "ONLINE", "")
	if s.Lat5m.Samples != 0 || s.Drop15m.Samples != 660 || s.Drop15m.Ratio != 0.0909 || s.Live.PowerW != nil {
		t.Fatalf("frozen: latency %+v drop %+v power %v", s.Lat5m, s.Drop15m, s.Live.PowerW)
	}
	if s.SampleTs != t0.Unix() || d.buildHist(now).Ts != s.SampleTs {
		t.Fatal("repeated history moved the chart")
	}
	s = d.buildStatusFail(t0.Add(15*time.Minute), "test")
	if s.Drop15m.Samples != 0 || s.SampleTs != t0.Unix() {
		t.Fatal("expired samples still in the window or failed tick moved the chart")
	}
	h.Current++
	d.ingest(h, 1901, true, t0.Add(901*time.Second))
	if _, drop := d.historyStats(t0.Add(901 * time.Second)); drop.Samples != 1 {
		t.Fatalf("old slots slid across a stall: %+v", drop)
	}
}

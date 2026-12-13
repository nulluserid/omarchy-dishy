package main

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dish "starlinkd/gen/spacex_api/device/dish"
)

func watchFixture(t *testing.T) (*daemon, *stubClient, *[]string) {
	t.Helper()
	var sent []string
	old := notifySend
	notifySend = func(summary, body string) error {
		sent = append(sent, summary)
		return nil
	}
	t.Cleanup(func() { notifySend = old })
	c := mkStub()
	d := newDaemon(config{dir: t.TempDir(), target: "127.0.0.1:9200"}, c)
	d.geo = geoInfo{Ts: t0.Unix(), IsStarlink: true}
	return d, c, &sent
}

func report(start time.Time, dur time.Duration) *dish.DishOutage {
	return &dish.DishOutage{Cause: dish.DishOutage_BOOTING, StartTimestampNs: start.UnixNano(), DurationNs: uint64(dur)}
}

func TestDishOutageEpochFeedsWindow(t *testing.T) {
	d, c, sent := watchFixture(t)
	const unix = 1792427556083980407
	now := time.Unix(0, unix).Add(time.Minute)
	c.history.Outages = []*dish.DishOutage{
		{Cause: dish.DishOutage_BOOTING, StartTimestampNs: 1476462774083980407, DurationNs: 112576137083},
		{Cause: dish.DishOutage_BOOTING, StartTimestampNs: unix, DurationNs: 112576137083},
		{StartTimestampNs: unix, DurationNs: math.MaxUint64},
		{StartTimestampNs: math.MaxInt64, DurationNs: 1e9},
		report(now.Add(time.Second), time.Second), report(now.Add(-time.Second), 0), nil,
	}
	d.goodTick(now, c.status, true, true, 0)
	sf := d.lastFile
	if sf.Drop15m.Count15m != 1 || sf.Drop15m.TotalOutageS != 60 || len(sf.Outages) != 1 ||
		sf.Outages[0].DurS != 60 || sf.Outages[0].Cause != "BOOTING" || sf.Outages[0].Start != float64(unix)/1e9 {
		t.Fatalf("converted outage: %+v, rows %+v", sf.Drop15m, sf.Outages)
	}
	d.goodTick(now.Add(time.Minute), c.status, false, false, time.Minute)
	if len(*sent) != 0 || d.lastFile.Drop15m.TotalOutageS != 60 || d.lastFile.Outages[0].Ongoing {
		t.Fatalf("stale history gained time or notified: %+v, %v", d.lastFile.Outages, *sent)
	}
}

func TestOutageListWindow24h(t *testing.T) {
	d, c, _ := watchFixture(t)
	edge := t0.Add(-24 * time.Hour)
	c.history.Outages = []*dish.DishOutage{report(edge.Add(-time.Second), time.Second), report(edge.Add(-2*time.Second), 3*time.Second)}
	d.goodTick(t0, c.status, false, true, 0)
	if got := d.lastFile.Outages; len(got) != 1 || got[0].Start != float64(edge.Unix()) || got[0].DurS != 1 {
		t.Fatalf("24h edge: %+v", got)
	}
	c.history.Outages = nil
	for i := 1; i <= 30; i++ {
		c.history.Outages = append(c.history.Outages, report(t0.Add(-time.Duration(i)*time.Second), 400*time.Millisecond))
	}
	for i := 0; i < 2; i++ {
		d.goodTick(t0.Add(time.Second), c.status, true, true, time.Second)
	}
	sf := d.lastFile
	if len(sf.Outages) != 24 || sf.Drop15m.Count15m != 30 || sf.Drop15m.TotalOutageS != 12 ||
		sf.Outages[0].Start != float64(t0.Unix()-1) || sf.Outages[23].Start != float64(t0.Unix()-24) {
		t.Fatalf("footer or display cap: %+v rows %+v", sf.Drop15m, sf.Outages)
	}
	if b := readFile(t, filepath.Join(d.cfg.dir, "status.json")); len(b) >= 65536 {
		t.Fatalf("status exceeds reader budget: %d", len(b))
	}
	d.failTick(t0.Add(25*time.Hour), "timeout", 2*time.Second, false)
	if len(d.lastFile.Outages) != 0 || len(d.recent.Dish) != 0 {
		t.Fatal("old dish reports survived expiry")
	}
}

func TestAvailabilityAcrossMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []time.Time{
		time.Date(2026, 3, 9, 0, 0, 0, 0, loc), time.Date(2026, 11, 2, 0, 0, 0, 0, loc),
	} {
		d, c, _ := watchFixture(t)
		d.goodTick(day.Add(-1500*time.Millisecond), c.status, false, false, 0)
		if av := d.lastFile.Avail; av.TodayPct != nil || av.SessionPct != nil {
			t.Fatalf("no observation: %+v", av)
		}
		d.goodTick(day.Add(750*time.Millisecond), c.status, false, false, 2250*time.Millisecond)
		c.status.PopPingLatencyMs = 0
		d.goodTick(day.Add(time.Second), c.status, false, false, 250*time.Millisecond)
		av := d.lastFile.Avail
		if av.TodayS != 1 || av.SessionS != 2.5 || *av.TodayPct != 75 || *av.SessionPct != 90 {
			t.Fatalf("availability at %v: %+v", day, av)
		}
	}
}

func TestOutageDurationIsObservedTime(t *testing.T) {
	d, c, sent := watchFixture(t)
	d.goodTick(t0, c.status, false, false, 0)
	for i := 1; i <= 3; i++ {
		d.failTick(t0.Add(time.Duration(i)*2250*time.Millisecond), "refused", 2250*time.Millisecond, false)
	}
	if av := d.lastFile.Avail; av.TodayS != 4.5 || av.SessionS != 4.5 || *av.TodayPct != 0 {
		t.Fatalf("observed seconds: %+v", av)
	}
	if rows := d.lastFile.Outages; len(rows) != 1 || !rows[0].Ongoing || rows[0].DurS != 4.5 || rows[0].Source != "daemon" {
		t.Fatalf("local interval: %+v", rows)
	}
	wake := t0.Add(5 * time.Hour)
	d.goodTick(wake, c.status, false, false, 2*time.Second)
	d.geo = geoInfo{Ts: wake.Unix(), IsStarlink: true}
	d.failTick(wake.Add(2*time.Second), "refused", 2*time.Second, false)
	if rows := d.lastFile.Outages; len(rows) != 1 || rows[0].Ongoing || rows[0].DurS != 4.5 ||
		d.sessionS != 4.5 || d.lastFile.Drop15m.Count15m != 0 || len(*sent) != 1 || (*sent)[0] != "Starlink unreachable" {
		t.Fatalf("sleep or one new miss revived an outage: %+v, session %v, notifications %v", rows, d.sessionS, *sent)
	}
}

func TestOutageListMerge(t *testing.T) {
	d, c, _ := watchFixture(t)
	c.status.Alerts = &dish.DishAlerts{InstallPending: true}
	d.goodTick(t0, c.status, false, false, 0)
	d.failTick(t0.Add(2*time.Second), "refused", 2*time.Second, false)
	d.failTick(t0.Add(4*time.Second), "refused", 2*time.Second, false)
	c.status = onlineStatus()
	c.status.PopPingLatencyMs = 0
	c.status.DeviceState.UptimeS = 2
	c.history.Outages = []*dish.DishOutage{report(t0.Add(3*time.Second), 2*time.Second), report(t0.Add(-time.Second), time.Second)}
	d.goodTick(t0.Add(6*time.Second), c.status, true, true, 2*time.Second)
	rows := d.lastFile.Outages
	if len(rows) != 2 || rows[0].Source != "dish" || rows[0].Cause != "BOOTING" || rows[0].DurS != 2 ||
		!rows[0].SoftwareUpdate || !rows[0].Reboot || rows[1].SoftwareUpdate || rows[1].Reboot {
		t.Fatalf("corroboration or nearby unrelated incident: %+v", rows)
	}
	d.failTick(t0.Add(8*time.Second), "refused", 2*time.Second, false)
	d.failTick(t0.Add(10*time.Second), "refused", 2*time.Second, false)
	d.geo = geoInfo{Ts: t0.Unix() + 11}
	d.failTick(t0.Add(12*time.Second), "away", 2*time.Second, false)
	c.history.Outages = []*dish.DishOutage{report(t0.Add(8*time.Second), 2*time.Second)}
	d.goodTick(t0.Add(14*time.Second), c.status, true, true, 2*time.Second)
	if rows := d.lastFile.Outages; len(rows) != 4 || !rows[1].LeftNetwork || rows[1].Source != "daemon" || rows[1].Ongoing {
		t.Fatalf("network departure hidden by dish report: %+v", rows)
	}
}

func TestOutageListSurvivesRestart(t *testing.T) {
	d, c, sent := watchFixture(t)
	c.history.Outages = []*dish.DishOutage{report(t0.Add(-time.Minute), 2*time.Second)}
	d.goodTick(t0, c.status, true, true, 0)
	d.failTick(t0.Add(2*time.Second), "refused", 2*time.Second, false)
	d.failTick(t0.Add(4*time.Second), "refused", 2*time.Second, false)
	assertMode(t, filepath.Join(d.dishDir, outagesName), 0o600)
	restart := newDaemon(d.cfg, c)
	restart.adoptLastDish(t0.Add(time.Minute))
	restart.goodTick(t0.Add(time.Minute), c.status, false, false, 0)
	rows := restart.lastFile.Outages
	if restart.watchID == d.watchID || restart.sessionS != 0 || len(rows) != 2 ||
		rows[0].Ongoing || rows[0].DurS != 2 || rows[1].Source != "dish" || len(*sent) != 1 {
		t.Fatalf("restore mid-event: %+v, notifications %v", rows, *sent)
	}
	// A switch closes the outgoing observation at the last failed tick.
	restart.geo = geoInfo{Ts: t0.Unix() + 60, IsStarlink: true}
	restart.failTick(t0.Add(62*time.Second), "refused", 2*time.Second, false)
	restart.failTick(t0.Add(64*time.Second), "refused", 2*time.Second, false)
	c.history.Outages = nil
	for i, id := range []string{"ut-b", "ut-b", "ut-test", "ut-test"} {
		restart.goodTick(t0.Add(time.Duration(66+2*i)*time.Second), statusWithID(id), false, false, 2*time.Second)
		if i < 3 && len(restart.lastFile.Outages) != 0 {
			t.Fatalf("outgoing incidents leaked to %s: %+v", id, restart.lastFile.Outages)
		}
	}
	rows = restart.lastFile.Outages
	if len(rows) != 3 || !rows[0].DishSwitched || rows[0].Ongoing || rows[0].DurS != 2 || len(*sent) != 2 {
		t.Fatalf("return after switch: %+v, notifications %v", rows, *sent)
	}
}

func TestWatchPublication(t *testing.T) {
	d, c, _ := watchFixture(t)
	c.history.Outages = []*dish.DishOutage{report(t0.Add(-time.Minute), 2*time.Second)}
	c.mapRes = &dish.DishGetObstructionMapResponse{NumRows: 1, NumCols: 1, Snr: []float32{1}}
	oldWrite := writeTemp
	t.Cleanup(func() { writeTemp = oldWrite })
	failHistory := false
	writeTemp = func(f *os.File, b []byte) error {
		name := filepath.Base(f.Name())
		if strings.HasPrefix(name, "hist.json.tmp-") && failHistory {
			return errors.New("injected history failure")
		}
		if strings.HasPrefix(name, "status.json.tmp-") {
			var s statusFile
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			if s.HistRevision > 0 {
				h := readJSON(t, d.cfg.dir, "hist.json")
				if h["watchId"] != s.WatchID || h["histRevision"] != float64(s.HistRevision) {
					t.Fatalf("status referenced unpublished history: %s / %d", s.WatchID, s.HistRevision)
				}
			}
		}
		return oldWrite(f, b)
	}
	d.goodTick(t0, c.status, true, true, 0)
	a := d.watchID
	if a == "" || d.lastFile.HistRevision != 1 {
		t.Fatalf("initial watch %q revision %d", a, d.lastFile.HistRevision)
	}
	failHistory = true
	d.goodTick(t0.Add(time.Second), c.status, true, true, time.Second)
	if d.histRevision != 1 {
		t.Fatal("failed write advanced revision")
	}
	failHistory = false
	d.goodTick(t0.Add(2*time.Second), c.status, true, true, time.Second)
	if d.histRevision != 2 {
		t.Fatal("new publication did not advance revision")
	}
	daily := filepath.Join(d.dishDir, "daily.json")
	before := readFile(t, daily)
	for i, id := range []string{"ut-b", "", "ut-b", "fail", "ut-b"} {
		at := t0.Add(time.Duration(i+3) * time.Second)
		if id == "fail" {
			d.failTick(at, "timeout", time.Second, true)
		} else {
			d.goodTick(at, statusWithID(id), true, true, time.Second)
		}
		s := d.lastFile
		if d.watchID != a || !s.Pending || s.Ok || s.Live != nil || s.Dish.ID != "" || s.Dish.Dir != "" ||
			s.WatchID != "" || s.HistRevision != 0 || len(s.Outages) != 0 || readFile(t, daily) != before {
			t.Fatalf("mixed or booked pending tick %q: %+v", id, s)
		}
	}
	c.history.Outages = nil
	c.mapRes = nil
	d.goodTick(t0.Add(8*time.Second), statusWithID("ut-b"), false, false, time.Second)
	if d.watchID == a || d.lastFile.Pending || d.lastFile.HistRevision != 0 || d.lastFile.Dish.ID != "ut-b" ||
		d.mapData != nil || d.sessionS != 0 || !d.lastHist.Equal(t0.Add(8*time.Second)) {
		t.Fatalf("incoming watch: %+v", d.lastFile)
	}
}

func TestNetworkChangeInvalidatesInFlightGeo(t *testing.T) {
	for _, route := range []bool{false, true} {
		d, c, sent := watchFixture(t)
		d.goodTick(t0, c.status, false, false, 0)
		d.geoFetching = true
		old := d.geo
		if route {
			d.invalidateNetwork(networkLeft)
		} else {
			d.cfg.target = "127.0.0.1:9201"
		}
		d.failTick(t0.Add(time.Second), "timeout", time.Second, false)
		d.applyGeo(old)
		if d.geo.Ts != 0 || d.geoFetching {
			t.Fatal("accepted lookup from previous route or target")
		}
		d.geo = geoInfo{Ts: t0.Unix() + 2, IsStarlink: true}
		for i := 2; i < 5; i++ {
			d.failTick(t0.Add(time.Duration(i)*time.Second), "timeout", time.Second, false)
		}
		if len(*sent) != 0 || d.sessionS != 0 || d.openOutage != nil {
			t.Fatal("egress-only evidence attributed to previous identity")
		}
	}
}

// Per-dish state partitions (CONTRACT.md v4): accumulated state switches
// with the dish's verified identity, never blends across dishes.

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	api "starlinkd/gen/spacex_api/device/device"
	dish "starlinkd/gen/spacex_api/device/dish"
)

// mapFailClient is a stub whose obstruction-map RPC always fails — like an
// endpoint answering oversize (the per-call cap turns that into a failed
// RPC) or one that times out. asks counts the attempts, so a test can see how
// often the daemon asked.
type mapFailClient struct {
	*stubClient
	asks int
}

func (c *mapFailClient) Handle(ctx context.Context, in *api.Request, opts ...grpc.CallOption) (*api.Response, error) {
	if _, isMap := in.GetRequest().(*api.Request_DishGetObstructionMap); isMap {
		c.asks++
		return nil, errors.New("ResourceExhausted: received message larger than max")
	}
	return c.stubClient.Handle(ctx, in, opts...)
}

func TestDishDirName(t *testing.T) {
	cases := map[string]string{
		"ut4118910a-4432740c-1ab9659e": "ut4118910a-4432740c-1ab9659e", // real shape, unchanged
		"Ut31_ABC.def":                 "ut31_abc.def",
		"a/b\\c:d e":                   "a-b-c-d-e",
		"":                             "unknown",
		".":                            "unknown",
		"..":                           "unknown",
		strings.Repeat("x", 100):       strings.Repeat("x", 64),
	}
	for in, want := range cases {
		if got := dishDirName(in); got != want {
			t.Errorf("dishDirName(%q) = %q, want %q", in, got, want)
		}
	}
}

// statusWithID returns an ONLINE status carrying the given device id.
func statusWithID(id string) *dish.DishGetStatusResponse {
	s := onlineStatus()
	s.DeviceInfo.Id = id
	return s
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestDishSwitchPartitionsKeepStats(t *testing.T) {
	dir := t.TempDir()
	c := mkStub()
	c.status = statusWithID("ut-aaa")
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)

	// Two ticks on dish A. The first adopts A and resets the usage epoch
	// (its pre-adoption ring is not this machine's "today"); the second's
	// ring delta books normally.
	c.history = mkHist(10, []float32{20}, []float32{0})
	d.goodTick(t0, c.status, false, true, 2*time.Second)
	c.history = mkHist(12, []float32{20}, []float32{0})
	d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
	partA := filepath.Join(dir, "dishes", "ut-aaa")
	dfa := readJSON(t, partA, "daily.json")
	if dfa["totalS"].(float64) != 2 || dfa["downBytes"].(float64) != 2000 {
		t.Fatalf("dish A daily = %v, want totalS 2 and the 2-sample delta's 2000 bytes", dfa)
	}
	if _, err := os.Stat(filepath.Join(dir, "daily.json")); !os.IsNotExist(err) {
		t.Fatal("good ticks wrote daily.json outside the dish partition")
	}

	// Switch to dish B: first sighting only pends (status published, no
	// partition, nothing booked); the second consecutive sighting switches.
	c.status = statusWithID("ut-bbb")
	c.history = mkHist(500, []float32{30}, []float32{0})
	d.goodTick(t0.Add(4*time.Second), c.status, false, true, 2*time.Second)
	if _, err := os.Stat(filepath.Join(dir, "dishes", "ut-bbb")); !os.IsNotExist(err) {
		t.Fatal("pending sighting created the partition early")
	}
	if dfa = readJSON(t, partA, "daily.json"); dfa["totalS"].(float64) != 2 {
		t.Fatalf("pending tick booked into dish A: %v", dfa)
	}
	d.goodTick(t0.Add(6*time.Second), c.status, false, true, 2*time.Second)
	partB := filepath.Join(dir, "dishes", "ut-bbb")
	dfb := readJSON(t, partB, "daily.json")
	if dfb["totalS"].(float64) != 0 {
		t.Fatalf("dish B totalS = %v, want 0 (fresh session)", dfb)
	}
	if dfb["downBytes"].(float64) != 0 {
		t.Fatalf("dish B downBytes = %v, want 0 (pre-switch ring not backfilled)", dfb)
	}
	// Dish A's counters are untouched on disk.
	dfa2 := readJSON(t, partA, "daily.json")
	if dfa2["totalS"].(float64) != 2 {
		t.Fatalf("dish A daily mutated by the switch: %v", dfa2)
	}
	// A switch creates the partition with 0700, like the dishes/ root above it.
	assertMode(t, partB, 0o700)
	assertMode(t, filepath.Join(dir, "dishes"), 0o700)
	// The switch is logged and remembered for the next start.
	ev := readFile(t, filepath.Join(dir, "events.jsonl"))
	if !strings.Contains(ev, `"type":"dish_switch","from":"ut-aaa","to":"ut-bbb"`) {
		t.Fatalf("events.jsonl missing dish_switch: %s", ev)
	}
	cfg := readJSON(t, dir, "config.json")
	if cfg["lastDish"] != "ut-bbb" {
		t.Fatalf("config lastDish = %v, want ut-bbb", cfg["lastDish"])
	}

	// Switch back to dish A: pending tick, then the switch tick — its
	// counters resume, not restart. The switch tick itself books no bytes
	// (the ring it reads predates the new usage epoch); the next delta
	// books normally on top of A's kept counters.
	c.status = statusWithID("ut-aaa")
	c.history = mkHist(14, []float32{20}, []float32{0})
	d.goodTick(t0.Add(8*time.Second), c.status, false, true, 2*time.Second)
	c.history = mkHist(16, []float32{20}, []float32{0})
	d.goodTick(t0.Add(10*time.Second), c.status, false, true, 2*time.Second)
	c.history = mkHist(18, []float32{20}, []float32{0})
	d.goodTick(t0.Add(12*time.Second), c.status, false, true, 2*time.Second)
	dfa3 := readJSON(t, partA, "daily.json")
	if dfa3["totalS"].(float64) != 4 || dfa3["downBytes"].(float64) != 4000 {
		t.Fatalf("dish A daily after return = %v, want totalS 4 (2 kept + 2 new) and 4000 bytes (2000 kept + 2000 new)", dfa3)
	}
	if d.sessionS != 2 {
		t.Fatalf("sessionS = %v, want 2 (session is per dish, resets on switch)", d.sessionS)
	}
	if d.dishID != "ut-aaa" {
		t.Fatalf("dishID = %q", d.dishID)
	}
}

func TestDishSwitchResetsHistory(t *testing.T) {
	c := mkStub()
	c.status.DeviceInfo.Bootcount = 7
	d := testLedger(t.TempDir(), c)
	usageTick(d, usageNoon, 1000, true)
	d.baselineAt = usageNoon
	if !d.switchDish(usageNoon.Add(time.Second), "ut-other", "") {
		t.Fatal("switch failed")
	}
	if d.sampled || d.hasHist || d.haveUptime || d.prevCur != 0 || d.lastUptime != 0 ||
		d.lastHistBoot != 0 || d.lastNewest != 0 || d.lastPowerW != 0 ||
		!d.baselineAt.IsZero() || !d.lastSampleWall.IsZero() || !d.lastHist.IsZero() {
		t.Fatal("previous dish's history state survived the switch")
	}
	for _, series := range d.arrays {
		for _, v := range series {
			if v != nil {
				t.Fatal("previous dish's samples survived the switch")
			}
		}
	}
}

func TestDishSwitchResetsWatchState(t *testing.T) {
	dir := t.TempDir()
	sent := 0
	realSend := notifySend
	notifySend = func(s, b string) error { sent++; return nil }
	defer func() { notifySend = realSend }()

	c := mkStub()
	c.status = statusWithID("ut-bbb")
	c.status.DeviceInfo.HardwareVersion = "mini1_panda_prod1"
	c.status.Alerts = &dish.DishAlerts{MotorsStuck: true}
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)
	// State left over from watching a previous dish.
	d.warm = true
	d.prevAlerts = map[string]bool{"old_alert": true}
	d.openOutage = &outageTrack{cause: "OFFLINE", start: t0.Add(-95 * time.Second).Unix()}
	d.maxDishOutageStart = t0.Unix() - 60
	d.hyst.fired = true
	d.mapData = &obsMap{Rows: 1, Cols: 1}
	d.lastPowerW = 99

	// The switch tick: B answers with its own pre-existing alert.
	d.goodTick(t0, c.status, false, true, 2*time.Second)

	if d.maxDishOutageStart != 0 {
		t.Errorf("outage watermark = %d, want reset", d.maxDishOutageStart)
	}
	if d.openOutage != nil {
		t.Error("openOutage survived the switch")
	}
	if d.hyst.fired {
		t.Error("obstruction alarm carried across the switch")
	}
	if d.mapData != nil {
		t.Error("old dish's obstruction map carried across the switch")
	}
	if d.prevAlerts["motors_stuck"] != true || len(d.prevAlerts) != 1 {
		t.Errorf("prevAlerts = %v, want silently re-primed to the new dish's alerts", d.prevAlerts)
	}
	if sent != 0 {
		t.Errorf("switch notifications = %d, a switch isn't recovery", sent)
	}
	ev := readFile(t, filepath.Join(dir, "events.jsonl"))
	if !strings.Contains(ev, `"cause":"OFFLINE (dish switched)"`) {
		t.Fatalf("open outage not closed with a (dish switched) event: %s", ev)
	}
	if !strings.Contains(ev, `"type":"dish_switch","to":"ut-bbb"`) {
		t.Fatalf("events.jsonl missing dish_switch: %s", ev)
	}
	if strings.Contains(ev, `"type":"alert_set"`) {
		t.Fatal("switch fired alert_set for the new dish's pre-existing alert")
	}

	// A switch with no outage open stays silent: healthy dishes trading
	// places (two good networks, machine moved between them) is not a
	// recovery, so it must not re-announce. Debounce: first differing
	// answer only pends, the second switches.
	c.status = statusWithID("ut-ccc")
	d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
	d.goodTick(t0.Add(4*time.Second), c.status, false, true, 2*time.Second)
	if d.dishID != "ut-ccc" {
		t.Fatalf("dishID = %q after debounced answers, want ut-ccc", d.dishID)
	}
	if sent != 0 {
		t.Errorf("healthy switch sent %d notifications, want 0", sent)
	}

	// The map that replaces the last one has to be acceptable itself: a
	// delivered but rejected answer advances the refresh clock (the dish is
	// asked again only every mapInterval) and leaves the last accepted map
	// in place — last-good-wins, as for the state files.
	c.mapRes = &dish.DishGetObstructionMapResponse{NumRows: 2, NumCols: 2, Snr: []float32{0, 0.5, 1, -1}}
	d.goodTick(t0.Add(6*time.Second), c.status, true, false, 2*time.Second)
	kept, asked := d.mapData, d.lastMap
	if kept == nil || len(kept.Snr) != 4 || !asked.Equal(t0.Add(6*time.Second)) {
		t.Fatalf("accepted map not published: %+v at %v", kept, asked)
	}
	// Incoherent answer, delivered before the interval elapsed: not asked.
	c.mapRes = &dish.DishGetObstructionMapResponse{NumRows: 4, NumCols: 4, Snr: []float32{9}}
	d.goodTick(t0.Add(8*time.Second), c.status, true, false, 2*time.Second)
	if !d.lastMap.Equal(asked) {
		t.Fatalf("map fetched before mapInterval: lastMap = %v, want %v", d.lastMap, asked)
	}
	// Due again: delivered and rejected — the clock moves, the map stays.
	d.goodTick(asked.Add(d.cfg.mapInterval).Add(time.Second), c.status, true, false, 2*time.Second)
	if d.mapData != kept || !d.lastMap.After(asked) {
		t.Fatalf("rejected refresh: map %p (want the accepted %p), lastMap %v (want advanced past %v)", d.mapData, kept, d.lastMap, asked)
	}
	// A failed attempt waits out the interval just the same — there is no
	// retry on the next tick. An oversize answer fails the RPC through the
	// per-call cap, which is what was measured being re-asked on every
	// active tick.
	asking := &mapFailClient{stubClient: c}
	d.client = asking
	due := d.lastMap.Add(d.cfg.mapInterval).Add(time.Second)
	d.goodTick(due, c.status, true, false, 2*time.Second)
	d.goodTick(due.Add(2*time.Second), c.status, true, false, 2*time.Second)
	if asking.asks != 1 || !d.lastMap.Equal(due) || d.mapData != kept {
		t.Fatalf("failed map attempt: %d asks over two ticks (want 1, once per mapInterval), lastMap %v (want the attempt at %v), map %p (want %p)",
			asking.asks, d.lastMap, due, d.mapData, kept)
	}
	d.client = c
}

func TestDishSwitchNoByteBackfill(t *testing.T) {
	dir := t.TempDir()
	c := mkStub()
	c.status = statusWithID("ut-aaa")
	d := newDaemon(config{
		interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute,
		geoInterval: time.Hour, geoTransitionInterval: time.Hour, dir: dir,
	}, c)
	d.goodTick(t0, c.status, false, true, 2*time.Second) // adopt dish A

	// Dish B has a full ring of throughput from before the switch: none of
	// it is this machine's "today" (same rule as a daemon restart). First
	// sighting pends; the second consecutive sighting switches.
	c.status = statusWithID("ut-bbb")
	c.history = mkHist(899, []float32{20}, []float32{0})
	d.goodTick(t0.Add(2*time.Second), c.status, false, true, 2*time.Second)
	d.goodTick(t0.Add(4*time.Second), c.status, false, true, 2*time.Second)
	dfb := readJSON(t, filepath.Join(dir, "dishes", "ut-bbb"), "daily.json")
	if dfb["downBytes"].(float64) != 0 || dfb["upBytes"].(float64) != 0 {
		t.Fatalf("switch backfilled pre-switch bytes: %v", dfb)
	}

	// The next ring delta books normally.
	c.history = mkHist(901, []float32{20}, []float32{0})
	d.goodTick(t0.Add(6*time.Second), c.status, false, true, 2*time.Second)
	dfb = readJSON(t, filepath.Join(dir, "dishes", "ut-bbb"), "daily.json")
	if dfb["downBytes"].(float64) != 2000 || dfb["upBytes"].(float64) != 200 {
		t.Fatalf("post-switch bytes = %v, want 2000/200", dfb)
	}
}

func TestPruneDaysPartition(t *testing.T) {
	// Retention runs inside the dish partition: a stale day file there is
	// pruned, and the state root's files are never touched.
	dir := t.TempDir()
	d := newDaemon(config{dir: dir}, nil)
	d.dishID = "ut-aaa"
	d.dishDir = d.partitionDir("ut-aaa")
	if err := os.MkdirAll(d.dishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := t0.AddDate(0, 0, -40).Format("20060102")
	fresh := t0.Format("20060102")
	for _, n := range []string{"day-" + old + ".json", "day-" + fresh + ".json"} {
		for _, base := range []string{d.dishDir, dir} {
			if err := os.WriteFile(filepath.Join(base, n), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	d.pruneDays(t0)
	if _, err := os.Stat(filepath.Join(d.dishDir, "day-"+old+".json")); !os.IsNotExist(err) {
		t.Error("stale partition day file not pruned")
	}
	if _, err := os.Stat(filepath.Join(d.dishDir, "day-"+fresh+".json")); err != nil {
		t.Error("fresh partition day file pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "day-"+old+".json")); err != nil {
		t.Error("prune reached outside the partition")
	}
}

func TestTidyDishes(t *testing.T) {
	dir := t.TempDir()
	d := newDaemon(config{dir: dir}, nil)
	old := t0.AddDate(0, 0, -40)
	oldDay := old.Format("20060102")

	// mk builds a partition with a backdated daily.json and an optional
	// day file dated `dayDate`.
	mk := func(id string, mod time.Time, dayDate string) string {
		p := filepath.Join(dir, "dishes", id)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "daily.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if dayDate != "" {
			if err := os.WriteFile(filepath.Join(p, "day-"+dayDate+".json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(filepath.Join(p, "daily.json"), mod, mod); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk("ut-stale", old, oldDay) // idle 40d, last day file 40d old → removed
	mk("ut-mtdonly", old, "")   // drive-by: only an idle daily.json → removed
	mk("ut-kept", t0, oldDay)   // fresh activity, stale day file → kept, day file pruned

	// A fresh mtime does not keep a dish alive: fail ticks rewrite
	// daily.json constantly, so mtime is not connection evidence — the
	// lastSeen stamp is. 40d-old stamp → swept despite the fresh mtime.
	staleFreshMtime := mk("ut-freshmtime", t0, oldDay)
	if err := atomicWrite(filepath.Join(staleFreshMtime, "daily.json"),
		[]byte(`{"lastSeen":`+strconv.FormatInt(old.Unix(), 10)+`}`)); err != nil {
		t.Fatal(err)
	}
	// Mirror: an old mtime with a fresh lastSeen stays (connected recently).
	// The stamp write comes FIRST, then the mtime is backdated — the pin is
	// genuinely "old mtime, fresh stamp" (the loadDaily-seed state).
	keptOldMtime := mk("ut-lastseen", old, "")
	if err := atomicWrite(filepath.Join(keptOldMtime, "daily.json"),
		[]byte(`{"lastSeen":`+strconv.FormatInt(t0.Unix(), 10)+`}`)); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(keptOldMtime, "daily.json"), old, old)

	// The sweep reads daily.json capped, like loadDaily (CONTRACT.md: 16
	// KiB). A larger file was not written by this daemon, so a fresh stamp
	// inside it counts for nothing and its mtime decides, as for any
	// unreadable file: here idle 40 days, so swept. Read whole, the stamp
	// would have kept the partition. The valid JSON comes first and the
	// padding after it, so only the size can refuse it.
	oversize := mk("ut-oversize", old, "")
	oversizeJSON := `{"lastSeen":` + strconv.FormatInt(t0.Unix(), 10) + `}` + strings.Repeat(" ", int(maxDailyBytes))
	if err := os.WriteFile(filepath.Join(oversize, "daily.json"), []byte(oversizeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(oversize, "daily.json"), old, old)

	// Legacy root day files share the retention.
	legacy := filepath.Join(dir, "day-"+oldDay+".json")
	if err := os.WriteFile(legacy, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	freshRoot := filepath.Join(dir, "day-"+t0.Format("20060102")+".json")
	if err := os.WriteFile(freshRoot, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	d.tidyDishes(t0)

	for _, id := range []string{"ut-stale", "ut-mtdonly", "ut-freshmtime", "ut-oversize"} {
		if _, err := os.Stat(filepath.Join(dir, "dishes", id)); !os.IsNotExist(err) {
			t.Errorf("partition %s not swept", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "dishes", "ut-kept")); err != nil {
		t.Fatal("fresh partition removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "dishes", "ut-kept", "day-"+oldDay+".json")); !os.IsNotExist(err) {
		t.Error("kept partition's stale day file not pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "dishes", "ut-lastseen")); err != nil {
		t.Error("fresh-lastSeen partition removed despite old mtime")
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Error("legacy root day file not removed")
	}
	if _, err := os.Stat(freshRoot); err != nil {
		t.Error("fresh root day file removed")
	}
}

func TestTidySweepSelfHealsActivePartition(t *testing.T) {
	// Sweeping the ADOPTED partition (idle past retention) must not break
	// persistence: the next write recreates the directory and the
	// reconnected dish resumes cleanly (CONTRACT.md v4 retention).
	dir := t.TempDir()
	d := newDaemon(config{dir: dir}, nil)
	d.dishID = "ut-x"
	d.dishDir = d.partitionDir("ut-x")
	old := t0.AddDate(0, 0, -40)
	if err := os.MkdirAll(d.dishDir, 0o755); err != nil {
		t.Fatal(err)
	}
	d.daily = dailyFile{Version: dailyVersion, DownBytes: 5, LastSeen: old.Unix()}
	if err := d.saveDaily(d.daily, false); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(d.dishDir, "daily.json"), old, old)

	d.tidyDishes(t0)
	if _, err := os.Stat(d.dishDir); !os.IsNotExist(err) {
		t.Fatal("idle adopted partition not swept")
	}

	// The dish reconnects: the next good tick stamps and writes — the
	// partition must come back (no ENOENT silently dropping writes).
	d.daily.LastSeen = t0.Unix()
	if err := d.saveDaily(d.daily, false); err != nil {
		t.Fatal(err)
	}
	got := readJSON(t, d.dishDir, "daily.json")
	if got["lastSeen"].(float64) != float64(t0.Unix()) || got["downBytes"].(float64) != 5 {
		t.Fatalf("resurrected daily.json = %v", got)
	}
}

func TestAdoptLastDish(t *testing.T) {
	dir := t.TempDir()
	// A previous run left config.json naming dish B, whose partition holds
	// counters; the daemon must preload it before B ever answers.
	partB := filepath.Join(dir, "dishes", "ut-bbb")
	if err := os.MkdirAll(partB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeDaemonConfig(dir, daemonConfig{Target: "192.168.100.1:9200", LastDish: "ut-bbb"}); err != nil {
		t.Fatal(err)
	}
	d := newDaemon(config{dir: dir}, nil)
	d.dishID = "ut-bbb"
	d.dishDir = partB
	d.daily = dailyFile{Version: dailyVersion, Date: t0.Format(time.DateOnly), Since: t0.Unix(), Cutoff: t0.Unix(), DownBytes: 4242}
	b, err := marshalCompact(d.daily)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(partB, "daily.json"), b); err != nil {
		t.Fatal(err)
	}

	d2 := newDaemon(config{dir: dir}, nil)
	d2.adoptLastDish(t0)
	if d2.dishID != "ut-bbb" || d2.statDir() != partB {
		t.Fatalf("adopt: id=%q dir=%q", d2.dishID, d2.statDir())
	}
	// Adopting tightens the dishes/ root and the partition to 0700, once.
	assertMode(t, filepath.Join(dir, "dishes"), 0o700)
	assertMode(t, partB, 0o700)
	if d2.daily.DownBytes != 4242 {
		t.Fatalf("adopted daily = %+v, want the partition's counters", d2.daily)
	}

	// No config / missing partition: nothing adopted, statDir stays the root.
	d3 := newDaemon(config{dir: t.TempDir()}, nil)
	d3.adoptLastDish(t0)
	if d3.dishID != "" || d3.statDir() != d3.cfg.dir {
		t.Fatalf("empty adopt: id=%q dir=%q", d3.dishID, d3.statDir())
	}

	// config.json is the daemon's own file; still, the id adopted from it is
	// clipped like a live one, so d.dishID never holds anything else.
	want := strings.Repeat("u", maxDishStrRunes)
	d4 := newDaemon(config{dir: t.TempDir()}, nil)
	if err := os.MkdirAll(d4.partitionDir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeDaemonConfig(d4.cfg.dir, daemonConfig{LastDish: strings.Repeat("u", 40) + "\n" + strings.Repeat("u", 260)}); err != nil {
		t.Fatal(err)
	}
	d4.adoptLastDish(t0)
	if d4.dishID != want || d4.statDir() != d4.partitionDir(want) {
		t.Fatalf("adopt of an oversize id: id=%q (len %d) dir=%q", d4.dishID, len(d4.dishID), d4.statDir())
	}
}

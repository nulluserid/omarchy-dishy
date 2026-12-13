package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var usageNoon = time.Date(2026, 10, 19, 12, 0, 0, 0, time.Local)

func testLedger(dir string, c *stubClient) *daemon {
	return newDaemon(config{dir: dir, interval: 2 * time.Second, idleInterval: 10 * time.Second,
		idleHistInterval: time.Minute, mapInterval: time.Minute}, c)
}

func usageTick(d *daemon, at time.Time, counter uint64, fetch bool) {
	c := d.client.(*stubClient)
	c.status.DeviceState.UptimeS = counter + 1000
	c.history.Current = counter
	d.goodTick(at, c.status, false, fetch, 2*time.Second)
}

func checkUsage(t *testing.T, d *daemon, down, up, seconds int64) {
	t.Helper()
	df := d.daily
	u := d.lastFile.Usage
	if !u.Valid || df.DownBytes != down || df.UpBytes != up || df.ObservedS != seconds ||
		u.ObservedS != seconds || u.AllTimeObservedS != seconds+df.AllTime.ObservedS {
		t.Fatalf("want %d/%d bytes over %ds, got %+v (%+v)", down, up, seconds, df, u)
	}
}

func TestUsageIdleCadenceCountsEachSecondOnce(t *testing.T) {
	d := testLedger(t.TempDir(), mkStub())
	c := d.client.(*stubClient)
	c.status.DownlinkThroughputBps, c.status.UplinkThroughputBps = 8000, 800
	for i := 0; i <= 600; i += 10 {
		usageTick(d, usageNoon.Add(time.Duration(i)*time.Second), uint64(1000+i), i%60 == 0)
		covered := int64(i / 60 * 60)
		checkUsage(t, d, covered*1000, covered*100, covered)
		if got := d.lastFile.Usage.Through; got != usageNoon.Unix()+covered {
			t.Fatalf("non-history tick advanced usage through %d", got)
		}
	}
}

func TestUsageActiveCadenceMatchesLink(t *testing.T) {
	c := mkStub()
	d := testLedger(t.TempDir(), c)
	for i := 0; i <= 600; i += 2 {
		c.history.Current = uint64(i + 1000)
		c.status.DeviceState.UptimeS = uint64(i + 2000)
		d.goodTick(usageNoon.Add(time.Duration(i)*time.Second), c.status, true, true, 2*time.Second)
	}
	checkUsage(t, d, 600000, 60000, 600)
}

func TestUsageMatchesRawSamples(t *testing.T) {
	dir, c := t.TempDir(), mkStub()
	d := testLedger(dir, c)
	usageTick(d, usageNoon, 900, true)
	var downBits, upBits int64
	previous := 0
	for i, end := range []int{2, 5, 60, 62, 64, 125, 128, 190} {
		for n := previous; n < end; n++ {
			down, up := int64((n*19)%37), int64((n*3)%11)
			if n%7 == 1 {
				down += 8_000_000
			}
			if n == previous {
				down, up = 0, 0 // a real measured zero at every batch boundary
			}
			downBits += down
			upBits += up
			c.history.DownlinkThroughputBps[n] = float32(down)
			c.history.UplinkThroughputBps[n] = float32(up)
		}
		c.history.DownlinkThroughputBps[end], c.history.UplinkThroughputBps[end] = 0, 0
		now := usageNoon.Add(time.Duration(end)*time.Second + time.Duration(i%3)*650*time.Millisecond)
		if end == 62 {
			d = testLedger(dir, c)
			d.adoptLastDish(now)
		}
		usageTick(d, now, uint64(900+end), true)
		checkUsage(t, d, downBits/8, upBits/8, int64(end))
		previous = end
	}
}

func TestUsageRestoredOverlap(t *testing.T) {
	for _, gap := range []time.Duration{90 * time.Second, 5 * time.Hour} {
		t.Run(gap.String(), func(t *testing.T) {
			dir, c := t.TempDir(), mkStub()
			d := testLedger(dir, c)
			usageTick(d, usageNoon, 1000, true)
			now := usageNoon.Add(gap)
			d = testLedger(dir, c)
			d.adoptLastDish(now)
			elapsed := int64(gap / time.Second)
			covered := min(elapsed, ringSize)
			for i := range 2 {
				usageTick(d, now.Add(time.Duration(i)*time.Second), uint64(1000+elapsed), true)
				checkUsage(t, d, covered*1000, covered*100, covered)
				u := d.lastFile.Usage
				if u.Through-u.Since-u.AllTimeObservedS != elapsed-covered {
					t.Fatalf("gap not represented: %+v", u)
				}
			}
		})
	}
}

func TestUsageStalledAcrossMidnight(t *testing.T) {
	midnight := usageNoon.Add(-12 * time.Hour)
	before, wake := midnight.Add(-30*time.Minute), midnight.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		delta uint64
	}{
		{"longer than ring", 1200},
		{"short advance", 20},
		{"unchanged", 0},
	} {
		for _, mode := range []string{"live", "restored"} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				dir, c := t.TempDir(), mkStub()
				d := testLedger(dir, c)
				restart := func(at time.Time) {
					d = testLedger(dir, c)
					d.adoptLastDish(at)
				}
				tick := func(at time.Time, counter uint64) {
					c.history.Current = counter
					c.status.DeviceState.UptimeS = 5000 + uint64(at.Sub(before.Add(-time.Second))/time.Second)
					d.cfg.once = true // force the day snapshot as well as the ledger
					d.goodTick(at, c.status, true, true, 0)
				}
				check := func(seconds int64, sampleTs int64) {
					t.Helper()
					checkUsage(t, d, seconds*1000, seconds*100, seconds)
					if got := d.daily.AllTime; got.ObservedS != 1 || got.DownBytes != 1000 || got.UpBytes != 100 {
						t.Fatalf("ambiguous bytes booked to yesterday: %+v", got)
					}
					h := readJSON(t, dir, "hist.json")
					if d.lastFile.SampleTs != sampleTs || int64(jsonNum(t, h, "ts")) != sampleTs ||
						d.lastFile.Lat5m.Samples != int(seconds) || d.lastFile.Drop15m.Samples != int(seconds) {
						t.Fatalf("sampleTs=%d hist.ts=%v latency=%d drop=%d, want %d and %d seconds",
							d.lastFile.SampleTs, h["ts"], d.lastFile.Lat5m.Samples, d.lastFile.Drop15m.Samples, sampleTs, seconds)
					}
					if sampleTs != before.Unix() {
						for i, v := range h["downMbps"].([]any) {
							if (v != nil) != (i >= ringSize-int(seconds)) {
								t.Fatalf("unexpected history slot %d: %v", i, v)
							}
						}
					}
					n := 0
					if d.day.file.Date == wake.Format(time.DateOnly) {
						for _, m := range d.day.file.Minutes {
							n += m.N
						}
					}
					if int64(n) != seconds {
						t.Fatalf("day chart has %d seconds, want %d", n, seconds)
					}
				}
				tick(before.Add(-time.Second), 1999)
				tick(before, 2000)
				if mode == "restored" {
					restart(wake)
				}
				// Uptime advances all 5400 seconds; which side of midnight
				// received the writes cannot be inferred from the counter.
				cur := 2000 + tc.delta
				tick(wake, cur)
				var stamp int64
				if tc.delta == 0 {
					stamp = before.Unix() // a frozen ring still has its original end
					u := readJSON(t, dir, "status.json")["usage"].(map[string]any)
					if int64(jsonNum(t, u, "frozenAt")) != wake.Unix() || int64(jsonNum(t, u, "through")) != stamp {
						t.Fatalf("unchanged cursor at wake: %+v", u)
					}
				}
				check(0, stamp)
				if mode == "restored" {
					restart(wake.Add(time.Second))
				}
				tick(wake.Add(time.Second), cur)
				check(0, stamp)
				end := wake.Add(3 * time.Second)
				tick(end, cur+2)
				check(2, end.Unix())
				if _, frozen := readJSON(t, dir, "status.json")["usage"].(map[string]any)["frozenAt"]; frozen {
					t.Fatal("advancing cursor still published frozenAt")
				}
				// The chart must not fill its empty prefix with the uncertain
				// batch, even after the cursor has moved and we restart again.
				restart(end.Add(time.Second))
				tick(end.Add(time.Second), cur+2)
				check(2, end.Unix())
				tick(end.Add(2*time.Second), cur+4)
				check(4, end.Unix()+2)
			})
		}
	}
}

func TestUsageMidnightAndClockChanges(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2026-03-09", "2026-11-02"} {
		t.Run(date, func(t *testing.T) {
			midnight, err := time.ParseInLocation(time.DateOnly, date, loc)
			if err != nil {
				t.Fatal(err)
			}
			d := testLedger(t.TempDir(), mkStub())
			usageTick(d, midnight.Add(-31*time.Second), 1200, true)
			usageTick(d, midnight.Add(time.Second), 1232, false)
			if d.daily.Date != date {
				t.Fatal("skipped history delayed roll")
			}
			usageTick(d, midnight.Add(29*time.Second), 1260, true)
			checkUsage(t, d, 30000, 3000, 30)
			a := d.daily.AllTime
			if a.DownBytes != 30000 || a.UpBytes != 3000 || a.ObservedS != 30 {
				t.Fatalf("pre-midnight samples: %+v", a)
			}
			d.rollDaily(midnight.Add(-time.Hour))
			d.rollDaily(midnight)
			if d.daily.AllTime != a || d.daily.Date != date {
				t.Fatal("backwards roll")
			}
			d.rollDaily(midnight.AddDate(0, 0, 4))
			if d.daily.AllTime.DownBytes != 60000 || d.daily.AllTime.ObservedS != 60 || d.daily.ObservedS != 0 {
				t.Fatalf("missed days: %+v", d.daily)
			}
			// The local day ending here was 23 or 25 hours long.
			start := midnight.AddDate(0, 0, -1)
			at := start.Add(4 * time.Hour)
			d = testLedger(t.TempDir(), mkStub())
			usageTick(d, start.Add(90*time.Minute), 1000, true)
			usageTick(d, at, 10000, true)
			checkUsage(t, d, 900000, 90000, 900)
			if !d.resetUsage(resetAt(d, at), at) || d.daily.Since != start.Unix() {
				t.Fatalf("reset used wrong local midnight: %+v", d.daily)
			}
		})
	}
}

func TestUsageInvalidAndDiscontinuousHistory(t *testing.T) {
	c := mkStub()
	d := testLedger(t.TempDir(), c)
	usageTick(d, usageNoon, 900, true)
	c.history.PopPingLatencyMs[1] = 0
	c.history.UplinkThroughputBps[2] = float32(math.Inf(1))
	c.history.DownlinkThroughputBps[3] = -1
	c.history.DownlinkThroughputBps[4] = math.MaxFloat32
	usageTick(d, usageNoon.Add(5*time.Second), 905, true)
	checkUsage(t, d, 1000, 100, 1)
	c.status.DeviceInfo.Bootcount++
	usageTick(d, usageNoon.Add(10*time.Second), 910, true)
	usageTick(d, usageNoon.Add(15*time.Second), 20, true)
	checkUsage(t, d, 1000, 100, 1)
	usageTick(d, usageNoon.Add(17*time.Second), 22, true)
	checkUsage(t, d, 3000, 300, 3)
	// Delayed older history on the same boot must not lower the usage
	// watermark and make an identical response look new.
	c.history.Current = 21
	d.goodTick(usageNoon.Add(18*time.Second), c.status, false, true, time.Second)
	usageTick(d, usageNoon.Add(19*time.Second), 22, true)
	checkUsage(t, d, 3000, 300, 3)
}

func seedUsage(t *testing.T, dir, id, data string) string {
	t.Helper()
	part := filepath.Join(dir, "dishes", id)
	if err := os.MkdirAll(part, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(part, "daily.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const legacyDaily = `{"date":"2026-10-19","downBytes":99,"upBytes":33,"onlineS":41,"totalS":42,"outages":1,"allTime":{"downBytes":777,"upBytes":222}}`

func TestLedgerResetOnFirstStart(t *testing.T) {
	dir := t.TempDir()
	path := seedUsage(t, dir, "ut-test", legacyDaily)
	other := seedUsage(t, dir, "ut-other", legacyDaily)
	if err := writeDaemonConfig(dir, daemonConfig{LastDish: "ut-test"}); err != nil {
		t.Fatal(err)
	}
	d := testLedger(dir, mkStub())
	d.adoptLastDish(usageNoon)
	want := legacyUsage{Date: "2026-10-19", DownBytes: 99, UpBytes: 33, AllTime: dailyAllTime{DownBytes: 777, UpBytes: 222}}
	if d.daily.Uncorrected == nil || *d.daily.Uncorrected != want || d.daily.TotalS != 42 || d.daily.Outages != 1 ||
		d.daily.DownBytes != 0 || d.daily.UpBytes != 0 || d.daily.AllTime != (dailyAllTime{}) {
		t.Fatalf("migration: %+v", d.daily)
	}
	if readFile(t, other) != legacyDaily || readFile(t, path) == legacyDaily {
		t.Fatal("migration not scoped to first load")
	}
	usageTick(d, usageNoon, 900, true)
	usageTick(d, usageNoon.Add(10*time.Second), 910, true)
	checkUsage(t, d, 10000, 1000, 10)
	d = testLedger(dir, mkStub())
	d.adoptLastDish(usageNoon.AddDate(0, 0, 1))
	if d.daily.Uncorrected == nil || *d.daily.Uncorrected != want || d.daily.AllTime.DownBytes != 10000 ||
		d.daily.AllTime.UpBytes != 1000 || d.daily.DownBytes != 0 || d.daily.Since != usageNoon.Unix() {
		t.Fatalf("restart/roll: %+v", d.daily)
	}
	if !d.switchDish(usageNoon.AddDate(0, 0, 1), "ut-other", "") || d.daily.Uncorrected == nil ||
		*d.daily.Uncorrected != want || d.daily.AllTime != (dailyAllTime{}) {
		t.Fatal("second dish migration")
	}
}

func failDailyWrites(t *testing.T) func() {
	t.Helper()
	save := writeTemp
	writeTemp = func(f *os.File, data []byte) error {
		if strings.HasPrefix(filepath.Base(f.Name()), "daily.json.tmp-") {
			return errors.New("write failed")
		}
		return save(f, data)
	}
	restore := func() { writeTemp = save }
	t.Cleanup(restore)
	return restore
}

func TestUsageProtectUnreadable(t *testing.T) {
	for name, original := range map[string]string{
		"corrupt": "{", "empty": "{}", "oversize": legacyDaily + strings.Repeat(" ", maxDailyBytes),
		"future": `{"version":999,` + legacyDaily[1:], "failed migration": legacyDaily, "read-only": legacyDaily,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := seedUsage(t, dir, "ut-test", original)
			restore := func() {}
			if name == "failed migration" {
				restore = failDailyWrites(t)
			}
			if name == "read-only" {
				if err := os.Chmod(path, 0o400); err != nil {
					t.Fatal(err)
				}
			}
			d := testLedger(dir, mkStub())
			usageTick(d, usageNoon, 1000, true)
			restore()
			usageTick(d, usageNoon.Add(time.Minute), 1060, true)
			if d.lastFile.Usage.Valid || d.lastFile.Usage.ResetGuard != "" || readFile(t, path) != original {
				t.Fatal("unsafe ledger displayed or overwritten")
			}
		})
	}
}

func TestUsageOnlyRetainedPartitions(t *testing.T) {
	dir := t.TempDir()
	d := testLedger(dir, mkStub())
	old := usageNoon.AddDate(0, 0, -40)
	stale := seedUsage(t, dir, "ut-test", legacyDaily)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := writeDaemonConfig(dir, daemonConfig{LastDish: "ut-test"}); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "daily.json")
	if err := os.WriteFile(root, []byte(legacyDaily), 0o600); err != nil {
		t.Fatal(err)
	}
	d.tidyDishes(usageNoon)
	d.adoptLastDish(usageNoon)
	if d.dishID != "" {
		t.Fatal("restored a swept partition")
	}
	usageTick(d, usageNoon, 900, true)
	if d.daily.Uncorrected != nil || readFile(t, root) != legacyDaily {
		t.Fatal("imported mixed root totals")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, d.partitionDir("ut-link")); err != nil {
		t.Fatal(err)
	}
	if d.switchDish(usageNoon, "ut-link", "") || d.dishID != "ut-test" {
		t.Fatal("followed partition link")
	}
}

func TestUsageRetryBeforeSwitch(t *testing.T) {
	dir, c := t.TempDir(), mkStub()
	d := testLedger(dir, c)
	usageTick(d, usageNoon, 1000, true)
	path := filepath.Join(d.dishDir, "daily.json")
	before := readFile(t, path)
	restore := failDailyWrites(t)
	usageTick(d, usageNoon.Add(10*time.Second), 1010, true)
	usageTick(d, usageNoon.Add(11*time.Second), 1010, true)
	if d.lastFile.Usage.Valid || readFile(t, path) != before {
		t.Fatal("unsaved usage published")
	}
	c.status = statusWithID("ut-other")
	usageTick(d, usageNoon.Add(12*time.Second), 555, true)
	usageTick(d, usageNoon.Add(14*time.Second), 557, true)
	if d.dishID != "ut-test" {
		t.Fatal("unsaved partition discarded")
	}
	restore()
	usageTick(d, usageNoon.Add(16*time.Second), 559, false)
	var saved dailyFile
	if err := json.Unmarshal([]byte(readFile(t, path)), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.DownBytes != 10000 || saved.ObservedS != 10 || d.dishID != "ut-other" || d.daily.Checkpoint.Counter != 559 {
		t.Fatalf("switch lost retry or skipped new history: %+v, %+v", saved, d.daily)
	}
}

func resetAt(d *daemon, now time.Time) resetRequest {
	return resetRequest{guard: d.lastFile.Usage.ResetGuard, expires: now.Add(resetTTL)}
}

func TestUsageResetBoundaries(t *testing.T) {
	dir := t.TempDir()
	c := mkStub()
	d := testLedger(dir, c)
	seedUsage(t, dir, "ut-test", legacyDaily)
	other := seedUsage(t, dir, "ut-other", legacyDaily)
	usageTick(d, usageNoon, 900, true)
	usageTick(d, usageNoon.Add(30*time.Second), 930, true)
	now := usageNoon.AddDate(0, 0, 1)
	usageTick(d, now, 87300, true)
	req, before := resetAt(d, now), d.daily
	if before.AllTime.ObservedS != 30 || before.ObservedS != 900 {
		t.Fatalf("fixture: %+v", before)
	}
	restore := failDailyWrites(t)
	if d.resetUsage(req, now) || d.daily != before {
		t.Fatal("failed reset mutated memory")
	}
	restore()
	if !d.resetUsage(req, now) || d.resetUsage(req, now) {
		t.Fatal("reset was not single use")
	}
	want := before
	want.AllTime = dailyAllTime{}
	want.Since = now.Add(-12 * time.Hour).Unix()
	if d.daily != want || readFile(t, other) != legacyDaily || d.lastFile.Usage.AllTimeObservedS != d.lastFile.Usage.ObservedS {
		t.Fatalf("reset lost retained state: %+v", d.daily)
	}
	d = testLedger(dir, c)
	d.adoptLastDish(now)
	usageTick(d, now, 87300, true)
	checkUsage(t, d, 900000, 90000, 900)
	if d.daily.AllTime != (dailyAllTime{}) || d.daily.Uncorrected == nil || *d.daily.Uncorrected != *before.Uncorrected ||
		d.daily.Since != want.Since {
		t.Fatal("reset lost on restart")
	}
	d.rollDaily(now.AddDate(0, 0, 1))
	if d.daily.AllTime.ObservedS != 900 {
		t.Fatal("old coverage revived")
	}
}

func TestUsageResetWithPendingHistory(t *testing.T) {
	midnight := usageNoon.Add(-12 * time.Hour)
	d := testLedger(t.TempDir(), mkStub())
	usageTick(d, midnight.Add(-31*time.Second), 900, true)
	usageTick(d, midnight.Add(time.Second), 932, false)
	if !d.resetUsage(resetAt(d, midnight.Add(time.Second)), midnight.Add(time.Second)) {
		t.Fatal("reset failed")
	}
	usageTick(d, midnight.Add(29*time.Second), 960, true)
	checkUsage(t, d, 30000, 3000, 30)
	if d.daily.AllTime != (dailyAllTime{}) {
		t.Fatal("late history restored cleared bytes")
	}

	// Resetting the same day we migrated must not move the import cutoff
	// back to midnight, even if no history has been received yet.
	dir := t.TempDir()
	seedUsage(t, dir, "ut-test", legacyDaily)
	d = testLedger(dir, mkStub())
	usageTick(d, usageNoon, 1000, false)
	if !d.resetUsage(resetAt(d, usageNoon), usageNoon) {
		t.Fatal("first day reset failed")
	}
	usageTick(d, usageNoon.Add(10*time.Second), 1010, true)
	checkUsage(t, d, 10000, 1000, 10)
}

func TestUsageResetRejectsStaleRequests(t *testing.T) {
	c := mkStub()
	d := testLedger(t.TempDir(), c)
	now := time.Date(2026, 10, 19, 23, 59, 59, 0, time.Local)
	usageTick(d, now, 1000, true)
	req := resetAt(d, now)
	if d.resetUsage(req, now.Add(time.Second)) {
		t.Fatal("day changed")
	}
	now = now.Add(2 * time.Second)
	usageTick(d, now, 1002, false)
	req = resetAt(d, now)
	if d.resetUsage(req, req.expires) {
		t.Fatal("expired request")
	}
	d.ctrlCh <- "set host 127.0.0.1:9300"
	if d.resetUsage(req, now) {
		t.Fatal("queued target")
	}
	d.applyControl(<-d.ctrlCh, now)
	if d.conn != nil {
		defer d.conn.Close()
	}
	if d.resetUsage(req, now) {
		t.Fatal("changed target")
	}
	d.client = c
	usageTick(d, now, 1002, false)
	req = resetAt(d, now)
	c.status = statusWithID("ut-other")
	usageTick(d, now, 100, true)
	if d.resetUsage(req, now) {
		t.Fatal("pending B")
	}
	usageTick(d, now, 100, true)
	c.status = statusWithID("ut-test")
	usageTick(d, now, 1002, true)
	usageTick(d, now, 1002, true)
	if d.dishID != "ut-test" || d.resetUsage(req, now) || !d.resetUsage(resetAt(d, now), now) {
		t.Fatal("guard did not rotate across A/B/A")
	}
}

func TestUsageResetSocket(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	d := testLedger(dir, mkStub())
	usageTick(d, time.Now(), 900, true)
	if err := d.startControl(); err != nil {
		t.Fatal(err)
	}
	defer d.closeControl()
	args := []string{"reset-usage", d.lastFile.Usage.ResetGuard}
	done := make(chan int, 1)
	go func() { done <- runPanel(args) }()
	select {
	case req := <-d.resetCh:
		select {
		case <-done:
			t.Fatal("acknowledged before commit")
		default:
		}
		req.result <- d.resetUsage(req, time.Now())
	case <-time.After(2 * time.Second):
		t.Fatal("reset did not reach tick loop")
	}
	if code := <-done; code != 0 {
		t.Fatalf("committed reset: %d", code)
	}
	d.resetCh <- resetRequest{}
	if runPanel(args) == 0 {
		t.Fatal("busy was success")
	}
}

func TestUsageResetRequiresExactReply(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	ln, err := net.Listen("unix", controlSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, reply := range []string{"ok\n", "committed", "committed\nextra", ""} {
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			var buf [128]byte
			c.Read(buf[:])
			io.WriteString(c, reply)
		}()
		if runPanel([]string{"reset-usage", newResetGuard()}) == 0 {
			t.Fatalf("accepted %q", reply)
		}
	}
}

func TestUsageWriterExclusion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STARLINKD_STATE_DIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	lock, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, args := range [][]string{nil, {"-once"}} {
		if run(append(args, "-t", "127.0.0.1:1", "-geo-url", "http://127.0.0.1:1")) != 1 {
			t.Fatal("second writer started")
		}
	}
	if _, err := os.Lstat(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), stateLinkName)); !os.IsNotExist(err) {
		t.Fatal("losing writer published state")
	}
	if runReadEvents(nil) != 0 {
		t.Fatal("reader blocked")
	}
}

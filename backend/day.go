// Day history store: per-minute per-day aggregates over the dish's 1 Hz
// samples, one JSON file per local day (day-YYYYMMDD.json, CONTRACT.md v3).
//
// Design notes:
//   - Aggregation happens inside consume() as real samples are applied; every
//     sample's wall time is derived from the ingest cursor (newest - offset),
//     so a daemon restart backfills the ring idempotently: file.lastTs skips
//     anything already aggregated.
//   - "Typical" down/up follow the incumbent's published approach: samples
//     below the idle floor are not "using the link", and the fastest 10% of
//     the active ones are trimmed so a short spike cannot define a minute.
//   - Writes are atomic and throttled (>= dayWriteInterval apart, or forced
//     on minute roll / -once); at most dayWriteInterval of samples are lost
//     to a SIGKILL, and the watermark heals the overlap on restart.
//   - Files outside the retention window are pruned by name at load and roll.

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	dayKeep             = 30               // days retained, rolling (owner decision)
	dayIdleFloorMbps    = 1.0              // below this the link is idle, not "in use"
	dayMinActive        = 10               // active samples for a completed minute
	dayMinActivePartial = 4                // active samples for the in-progress minute
	dayWriteInterval    = 30 * time.Second // max write cadence for day-*.json
	dayMinutesPerDay    = 1440
)

// dayMinute is one minute-of-day bucket. Zero value = no data; omitempty
// keeps the sparse daytime-hours file small.
type dayMinute struct {
	Ts      int64   `json:"ts,omitempty"`      // Unix start; identifies the occurrence of a repeated local minute
	DownTyp float64 `json:"downTyp,omitempty"` // typical active downlink, Mbps
	Ping    float64 `json:"ping,omitempty"`    // median latency of answered pings, ms
	Up      float64 `json:"up,omitempty"`      // mean uplink over active samples, Mbps
	Drop    float64 `json:"drop,omitempty"`    // mean drop rate, 0..1
	PowerW  float64 `json:"powerW,omitempty"`  // mean input power, W
	N       int     `json:"n,omitempty"`       // real (non-phantom) samples in the minute
}

// The trimmed mean and median cannot be resumed from the aggregate alone.
// Retain only the open minute's inputs, at most one per second.
type minuteSample struct {
	Down  float64  `json:"down"`
	Up    float64  `json:"up"`
	Ping  *float64 `json:"ping,omitempty"`
	Drop  float64  `json:"drop"`
	Power *float64 `json:"power,omitempty"`
}

// dayFile is one local day, column-light and QML-friendly: index by
// minute-of-day (0 = local midnight). LastTs is the aggregation watermark.
type dayFile struct {
	Date    string         `json:"date"`    // 2006-01-02, local
	LastTs  int64          `json:"lastTs"`  // wall unix of the newest aggregated sample
	Minutes []dayMinute    `json:"minutes"` // len 1440, zero value = no data
	Open    []minuteSample `json:"open,omitempty"`
}

func newDayFile(date string) dayFile {
	return dayFile{Date: date, Minutes: make([]dayMinute, dayMinutesPerDay)}
}

// dayAccum carries the in-memory aggregation state. Touched only from the
// tick loop, like every other daemon field.
type dayAccum struct {
	file      dayFile
	minute    int  // minute-of-day of the in-progress bucket, -1 = none
	dirty     bool // new samples since the last write
	rolled    bool // a minute completed since the last write (force write)
	lastWrite time.Time
}

func (d *daemon) initDay(now time.Time) {
	date := now.Format("2006-01-02")
	d.day = dayAccum{file: newDayFile(date), minute: -1}
	d.loadDay(now)
	d.pruneDays(now)
}

// maxDayBytes caps the day file the daemon will load. A full day is at most
// 1440 buckets of a few numbers each, far below this; anything larger was
// not written by this daemon and starts fresh, exactly like a corrupt file.
const maxDayBytes = 256 << 10

// loadDay restores the current dish's aggregates; a file dated other than
// today is ignored for content (but still seen by pruneDays). Corrupt starts
// fresh — and so does one too large to be a file this daemon wrote.
func (d *daemon) loadDay(now time.Time) {
	date := now.Format("2006-01-02")
	b, err := readCapped(filepath.Join(d.statDir(), dayFileName(date)), maxDayBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			d.vlog("day %s: unreadable (starting fresh): %v", date, err)
		}
		return
	}
	var df dayFile
	if err := json.Unmarshal(b, &df); err != nil || df.Date != date || len(df.Minutes) != dayMinutesPerDay {
		d.vlog("day %s: unreadable (starting fresh)", date)
		return
	}
	last := time.Unix(df.LastTs, 0).In(now.Location())
	m := last.Hour()*60 + last.Minute()
	if n := len(df.Open); n > 0 && n <= last.Second()+1 && df.Minutes[m].N == n &&
		df.Minutes[m].Ts == last.Truncate(time.Minute).Unix() && last.Format("2006-01-02") == date {
		d.day.minute = m
	} else {
		df.Open = nil
	}
	d.day.file = df
}

func dayFileName(date string) string {
	return "day-" + strings.ReplaceAll(date, "-", "") + ".json"
}

// pruneDays removes the current dish's day files outside the retention
// window.
func (d *daemon) pruneDays(now time.Time) {
	d.pruneDaysIn(d.statDir(), now)
}

// pruneDaysIn rolls the day files of one directory through the retention
// window (the active partition via pruneDays; every kept partition and the
// legacy root via tidyDishes).
func (d *daemon) pruneDaysIn(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.AddDate(0, 0, -(dayKeep - 1)).Format("2006-01-02")
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "day-") || !strings.HasSuffix(name, ".json") || len(name) != len("day-20060102.json") {
			continue
		}
		raw := name[len("day-") : len(name)-len(".json")]
		date, err := time.Parse("20060102", raw)
		if err != nil {
			continue
		}
		if date.Format("2006-01-02") < cutoff {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				d.vlog("prune %s: %v", name, err)
			}
		}
	}
}

// A legacy partial snapshot has no inputs. Rebuild it only if the ring
// still contains at least all the recorded seconds. Otherwise keep the
// aggregate intact until the next minute instead of overwriting it with
// the post-restart tail.
func (d *daemon) feedHistory(samples []usageSample) {
	f := &d.day.file
	if d.day.minute < 0 && f.LastTs != 0 && len(samples) > 0 && len(f.Minutes) == dayMinutesPerDay {
		last := time.Unix(f.LastTs, 0).In(samples[0].wall.Location())
		m := last.Hour()*60 + last.Minute()
		start := last.Truncate(time.Minute).Unix()
		n := 0
		for _, s := range samples {
			if ts := s.wall.Unix(); ts >= start && ts <= f.LastTs {
				n++
			}
		}
		if n > 0 && n >= f.Minutes[m].N && last.Format("2006-01-02") == f.Date {
			f.Minutes[m] = dayMinute{}
			f.LastTs = start - 1
		}
	}
	for _, s := range samples {
		slot := (s.counter - 1) % ringSize
		d.feedSample(s.wall, s.downBps/1e6, s.upBps/1e6,
			d.arrays[aLat][slot], *d.arrays[aDrop][slot], d.arrays[aPow][slot])
	}
}

// feedSample aggregates one real (non-phantom) sample with wall time ts.
// Order is chronological (consume applies oldest first), which is what the
// minute-rollover logic relies on. ts may predate the daemon start: the dish
// kept measuring while we were off, and file.lastTs keeps restart backfill
// from double-counting.
func (d *daemon) feedSample(ts time.Time, downMbps, upMbps float64, pingMs *float64, dropRate float64, powerW *float64) {
	if len(d.day.file.Minutes) != dayMinutesPerDay {
		d.day.file = newDayFile(ts.Format("2006-01-02")) // self-heal (tests, corrupt state)
	}
	date := ts.Format("2006-01-02")
	if date < d.day.file.Date {
		return // stale sample across a clock step; never rewrite history
	}
	if date > d.day.file.Date {
		d.rollDay(ts)
	}
	unix := ts.Unix()
	if unix <= d.day.file.LastTs {
		return // already aggregated (restart backfill overlap)
	}
	m := ts.Hour()*60 + ts.Minute()
	start := ts.Truncate(time.Minute).Unix()
	if m != d.day.minute || d.day.file.LastTs < start {
		if d.day.minute >= 0 {
			d.finalizeMinute(false) // completes the previous bucket
		}
		// Local time may repeat during fall-back. A timestamped bucket can
		// be replaced by its later occurrence, but never combine both.
		old := d.day.file.Minutes[m]
		if old.N > 0 && (old.Ts == 0 || old.Ts == start) {
			return // saved aggregate without recoverable inputs
		}
		d.day.minute = m
		d.day.file.Open = d.day.file.Open[:0]
	}
	d.day.file.LastTs = unix
	d.day.file.Open = append(d.day.file.Open, minuteSample{Down: downMbps, Up: upMbps, Ping: pingMs, Drop: dropRate, Power: powerW})
	d.day.dirty = true
}

// finalizeMinute folds the open bucket into file.Minutes. partial marks the
// in-progress minute (lower active-sample bar, so the live chart keeps up).
func (d *daemon) finalizeMinute(partial bool) {
	m, acc := d.day.minute, &d.day
	if m < 0 || m >= dayMinutesPerDay {
		return
	}
	n := len(acc.file.Open)
	if n == 0 {
		return
	}
	need := dayMinActive
	if partial {
		need = dayMinActivePartial
	}

	out := dayMinute{N: n, Ts: time.Unix(acc.file.LastTs, 0).Truncate(time.Minute).Unix()}

	var actDowns, pings []float64
	var up, drop, power float64
	var metered int
	for _, s := range acc.file.Open {
		if s.Down >= dayIdleFloorMbps {
			actDowns = append(actDowns, s.Down)
			up += s.Up
		}
		if s.Ping != nil {
			pings = append(pings, *s.Ping)
		}
		drop += s.Drop
		if s.Power != nil {
			power += *s.Power
			metered++
		}
	}
	if len(actDowns) >= need {
		out.DownTyp = typicalActive(actDowns)
		out.Up = round(up/float64(len(actDowns)), 2)
	}
	if len(pings) > 0 {
		sort.Float64s(pings)
		out.Ping = round(percentile(pings, 50), 1)
	}
	out.Drop = round(drop/float64(n), 4)
	if metered > 0 {
		out.PowerW = round(power/float64(metered), 1)
	}

	d.day.file.Minutes[m] = out
	d.day.rolled = !partial // only a completed minute forces the next write
}

// rollDay closes out the previous local day and starts a new file.
func (d *daemon) rollDay(now time.Time) {
	if d.day.minute >= 0 {
		d.finalizeMinute(false)
		d.day.file.Open = nil
		d.day.minute = -1
		d.day.dirty = true
	}
	if d.day.dirty {
		d.writeDay(now, true)
	}
	d.day.file = newDayFile(now.Format("2006-01-02"))
	d.day.dirty = false
	d.pruneDays(now)
	d.tidyDishes(now) // day roll: also sweep unused dish partitions
}

// writeDay persists the aggregates (atomic, throttled). force skips the
// throttle: minute rolls and -once runs always write. A marshal failure
// keeps the data dirty so the next window retries it.
func (d *daemon) writeDay(now time.Time, force bool) {
	if !d.day.dirty {
		return
	}
	if !force && now.Sub(d.day.lastWrite) < dayWriteInterval {
		return
	}
	d.ensureStatDir()
	b, err := marshalCompact(d.day.file)
	if err != nil {
		d.vlog("marshal day %s: %v — keeping data for retry", d.day.file.Date, err)
		return
	}
	if err := atomicWrite(filepath.Join(d.statDir(), dayFileName(d.day.file.Date)), b); err != nil {
		d.vlog("write %s: %v", dayFileName(d.day.file.Date), err)
		return
	}
	d.day.lastWrite = now
	d.day.dirty = false
	d.day.rolled = false
}

// persistDay is called from persist(): snapshot the in-progress minute into
// the file (finalizeMinute recomputes the same bucket from the still-open
// accumulators until the minute completes) and write when due. A completed
// minute forces an immediate write — capture `rolled` BEFORE the partial
// finalize, which resets it.
func (d *daemon) persistDay(now time.Time, force bool) {
	rolled := d.day.rolled
	if d.day.minute >= 0 {
		d.finalizeMinute(true)
	}
	d.writeDay(now, force || rolled)
}

// typicalDownNow computes the last-minute typical active downlink straight
// from the ring: the same idle floor and fastest-10% trim as the day store,
// so the bar readout, the panel stat, and the day chart agree. Returns nil
// when fewer than dayMinActivePartial active samples exist in the window.
func typicalDownNow(arrays *[arrayCount][]*float64, newest int, lastSampleWall time.Time, now time.Time) *float64 {
	var actDowns []float64
	for v := range recentValues(arrays[aDown], newest, sampleWindow(lastSampleWall, now, 60)) {
		if v >= dayIdleFloorMbps {
			actDowns = append(actDowns, v)
		}
	}
	if len(actDowns) < dayMinActivePartial {
		return nil
	}
	v := typicalActive(actDowns)
	return &v
}

// Trim the fastest 10% of active downloads. The caller owns the slice.
func typicalActive(actDowns []float64) float64 {
	sort.Float64s(actDowns)
	trim := len(actDowns) / 10
	kept := actDowns[:len(actDowns)-trim]
	var sum float64
	for _, v := range kept {
		sum += v
	}
	return round(sum/float64(len(kept)), 2)
}

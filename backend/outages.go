package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	dish "starlinkd/gen/spacex_api/device/dish"
)

const (
	maxOutageEntries = 100 // per source, before the UI cap
	maxOutageRows    = 24
	outageWindow     = 24 * time.Hour
	outagesName      = "outages.json"
	maxOutageBytes   = 64 << 10
	unreachable      = "UNREACHABLE"
)

// Keep the two sources separately, oldest first. A local interval ends at
// the last observed miss, even if we crash. Only the live watch can mark
// it ongoing; neither a restart nor a later success extends its duration.
type recentOutages struct {
	DishID string     `json:"dishId"`
	Dish   []incident `json:"dish"`
	Local  []incident `json:"local"`
	dirty  bool
}

type incident struct {
	StartNS        int64  `json:"startNs"`
	EndNS          int64  `json:"endNs"`
	Cause          string `json:"cause"`
	LeftNetwork    bool   `json:"leftNetwork,omitempty"`
	DishSwitched   bool   `json:"dishSwitched,omitempty"`
	SoftwareUpdate bool   `json:"softwareUpdate,omitempty"`
	Reboot         bool   `json:"reboot,omitempty"`
}

func (d *daemon) loadOutages(now time.Time) {
	d.recent = recentOutages{DishID: d.dishID}
	path := filepath.Join(d.dishDir, outagesName)
	fi, err := os.Lstat(path)
	if err == nil && !fi.Mode().IsRegular() {
		d.vlog("load outages: not a regular file")
		return
	}
	b, err := readCapped(path, maxOutageBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			d.vlog("load outages: %v", err)
		}
		return
	}
	var saved recentOutages
	if json.Unmarshal(b, &saved) != nil || saved.DishID != d.dishID ||
		len(saved.Dish) > maxOutageEntries || len(saved.Local) > maxOutageEntries {
		d.vlog("load outages: invalid or mismatched partition")
		return
	}
	for _, list := range [][]incident{saved.Dish, saved.Local} {
		for i, o := range list {
			if o.StartNS <= 0 || o.EndNS <= o.StartNS || o.EndNS > now.UnixNano() || len(o.Cause) == 0 || len(o.Cause) > 64 ||
				(i > 0 && compareIncident(list[i-1], o) >= 0) {
				d.vlog("load outages: invalid interval")
				return
			}
		}
	}
	d.recent = saved
	d.expireOutages(now)
	if n := len(d.recent.Dish); n > 0 {
		d.maxDishOutageStart = d.recent.Dish[n-1].StartNS
	}
}

func (d *daemon) saveOutages() {
	if !d.recent.dirty || d.dishDir == "" || d.recent.DishID != d.dishID {
		return
	}
	b, err := marshalCompact(d.recent)
	if err == nil {
		err = atomicWrite(filepath.Join(d.dishDir, outagesName), b)
	}
	if err != nil {
		d.vlog("save outages: %v", err)
		return
	}
	d.recent.dirty = false
}

func (d *daemon) expireOutages(now time.Time) {
	cut := now.Add(-outageWindow).UnixNano()
	for _, list := range []*[]incident{&d.recent.Dish, &d.recent.Local} {
		n := len(*list)
		*list = slices.DeleteFunc(*list, func(o incident) bool {
			return o.EndNS <= cut || o.StartNS >= now.UnixNano()
		})
		if n != len(*list) {
			d.recent.dirty = true
		}
	}
}

// Firmware reports either Unix or GPS nanoseconds. Test against the
// relevant interval BEFORE sorting/capping. GPS at present is 18 leap
// seconds ahead of UTC. Reject impossible durations before any addition.
func dishOutageStartUnix(raw int64, duration uint64, now time.Time) (int64, bool) {
	const gpsOffset = 315964782 * int64(time.Second)
	if raw <= 0 || duration == 0 || duration > uint64(dayKeep*24*time.Hour) {
		return 0, false
	}
	end := now.UnixNano()
	lower := now.Add(-outageWindow).UnixNano() - int64(duration)
	if raw > lower && raw < end {
		return raw, true
	}
	if raw > lower-gpsOffset && raw < end-gpsOffset {
		return raw + gpsOffset, true
	}
	return 0, false
}

func compareIncident(a, b incident) int {
	if c := cmp.Compare(a.StartNS, b.StartNS); c != 0 {
		return c
	}
	return cmp.Compare(a.Cause, b.Cause)
}

// One bounded sorted set across history fetches. A repeated start and
// cause can gain observed duration, never another row. The wire order is
// unspecified and even the largest accepted RPC must not size this set.
func (r *recentOutages) addDish(o incident) {
	i, found := slices.BinarySearchFunc(r.Dish, o, compareIncident)
	if found {
		if o.EndNS > r.Dish[i].EndNS {
			r.Dish[i].EndNS = o.EndNS
			r.dirty = true
		}
		return
	}
	if len(r.Dish) == maxOutageEntries {
		if i == 0 {
			return
		}
		r.Dish = slices.Delete(r.Dish, 0, 1)
		i--
	}
	r.Dish = slices.Insert(r.Dish, i, o)
	r.dirty = true
}

func (d *daemon) observeDishOutages(list []*dish.DishOutage, now time.Time, gap time.Duration) {
	d.expireOutages(now)
	for _, raw := range list {
		start, ok := dishOutageStartUnix(raw.GetStartTimestampNs(), raw.GetDurationNs(), now)
		if !ok || (len(d.recent.Dish) == maxOutageEntries && start < d.recent.Dish[0].StartNS) {
			continue
		}
		end := start + min(int64(raw.GetDurationNs()), now.UnixNano()-start)
		d.recent.addDish(incident{StartNS: start, EndNS: end, Cause: raw.GetCause().String()})
	}
	if len(d.recent.Dish) == 0 {
		return
	}
	o := d.recent.Dish[len(d.recent.Dish)-1]
	if o.StartNS <= d.maxDishOutageStart {
		return
	}
	d.maxDishOutageStart = o.StartNS
	// Only a newly observed, still-current outage can notify. History
	// recovered after sleep or during an ONLINE tick is always silent.
	state, _ := deriveState(d.lastStatus)
	if !d.warm || state == "ONLINE" || d.openOutage != nil || o.EndNS != now.UnixNano() ||
		gap <= 0 || gap > maxOutageAnnounceWindow || now.UnixNano()-o.StartNS > int64(gap) ||
		now.Unix()-d.lastOutageAnnounce < outageReannounceS {
		return
	}
	d.lastOutageAnnounce = now.Unix()
	d.openOutage = &outageTrack{cause: o.Cause, start: o.StartNS / 1e9}
	d.daily.Outages++
	d.emit(event{Type: "outage_start", Cause: o.Cause}, "Starlink offline", humanizeCause(o.Cause))
}

func (d *daemon) observeUnreachable(now time.Time) {
	if !now.After(d.observedAt) {
		return
	}
	if n := len(d.recent.Local); n > 0 && d.openOutage != nil && d.openOutage.cause == unreachable {
		d.recent.Local[n-1].EndNS = now.UnixNano()
	} else {
		if d.openOutage != nil {
			d.closeOutage(observationLost)
		}
		if len(d.recent.Local) == maxOutageEntries {
			d.recent.Local = slices.Delete(d.recent.Local, 0, 1)
		}
		d.recent.Local = append(d.recent.Local, incident{
			StartNS: d.observedAt.UnixNano(), EndNS: now.UnixNano(), Cause: unreachable,
		})
		d.openOutage = &outageTrack{cause: unreachable, start: d.observedAt.Unix()}
		d.daily.Outages++
		d.emit(event{Type: "outage_start", Cause: unreachable},
			"Starlink unreachable", "This device lost contact with the dish")
	}
	d.recent.dirty = true
}

type observationEnd int

const (
	observationLost observationEnd = iota
	networkLeft
	dishSwitched
	contactRestored
)

func (d *daemon) endObservation(reason observationEnd) {
	d.closeOutage(reason)
	d.observedAt = time.Time{}
	d.failed = 0
}

func (d *daemon) closeOutage(reason observationEnd) {
	if d.openOutage == nil {
		return
	}
	cause := d.openOutage.cause
	start := d.openOutage.start
	d.openOutage = nil
	var dur int64
	if cause == unreachable {
		if n := len(d.recent.Local); n > 0 {
			o := &d.recent.Local[n-1]
			o.LeftNetwork, o.DishSwitched = reason == networkLeft, reason == dishSwitched
			dur = (o.EndNS - o.StartNS) / 1e9
			d.recent.dirty = true
		}
	} else {
		for _, o := range d.recent.Dish {
			if o.StartNS/1e9 == start && o.Cause == cause {
				dur = (o.EndNS - o.StartNS) / 1e9
			}
		}
	}
	var summary, body string
	switch reason {
	case networkLeft:
		cause += " (left network)"
	case dishSwitched:
		cause += " (dish switched)"
	case contactRestored:
		if cause == unreachable {
			summary = "Starlink contact restored"
			body = fmt.Sprintf("Unreachable for %dm %ds", dur/60, dur%60)
		} else {
			summary = "Starlink online"
			body = humanizeCause(cause)
		}
	}
	d.emit(event{Type: "outage_end", Cause: cause, DurS: dur}, summary, body)
}

func (d *daemon) annotateOutages(now time.Time, state string, s *dish.DishGetStatusResponse) {
	update := d.prevAlerts["install_pending"] && !s.GetAlerts().GetInstallPending()
	boot := state == "BOOTING" && d.prevState != state
	if !d.warm || (!update && !boot) {
		return
	}
	for _, list := range [][]incident{d.recent.Dish, d.recent.Local} {
		for i, o := range list {
			if o.LeftNetwork || o.DishSwitched || o.EndNS < now.Add(-5*time.Second).UnixNano() {
				continue
			}
			list[i].SoftwareUpdate = o.SoftwareUpdate || update
			list[i].Reboot = o.Reboot || boot
			d.recent.dirty = true
		}
	}
}

// Intersect distinct, sorted reports with the trailing window. Count
// reports separately but charge overlap only once, rounding the union.
func outagesInWindow(outs []incident, now time.Time, window time.Duration) (total, count int64) {
	cut := now.Add(-window).UnixNano()
	through := cut
	var ns int64
	for _, o := range outs {
		start, end := max(cut, o.StartNS), min(now.UnixNano(), o.EndNS)
		if end <= start {
			continue
		}
		count++
		ns += max(0, end-max(through, start))
		through = max(through, end)
	}
	return int64(math.Round(float64(ns) / 1e9)), count
}

func (o incident) row(now time.Time, source string, ongoing bool) outage {
	start, end := max(o.StartNS, now.Add(-outageWindow).UnixNano()), min(o.EndNS, now.UnixNano())
	return outage{
		Start: float64(start) / 1e9, End: float64(end) / 1e9, DurS: float64(end-start) / 1e9,
		Source: source, Cause: o.Cause, Ongoing: ongoing, LeftNetwork: o.LeftNetwork,
		DishSwitched: o.DishSwitched, SoftwareUpdate: o.SoftwareUpdate, Reboot: o.Reboot,
	}
}

func (d *daemon) dishRows(now time.Time, limit int) []outage {
	state, _ := deriveState(d.lastStatus)
	rows := make([]outage, 0, min(limit, len(d.recent.Dish)))
	for i := len(d.recent.Dish) - 1; i >= 0 && len(rows) < limit; i-- {
		o := d.recent.Dish[i]
		rows = append(rows, o.row(now, "dish", state != "ONLINE" && o.EndNS == now.UnixNano()))
	}
	return rows
}

func (d *daemon) outageSummary(now time.Time) ([]outage, int64, int64) {
	d.expireOutages(now)
	total, count := outagesInWindow(d.recent.Dish, now, 15*time.Minute)
	rows := d.dishRows(now, maxOutageEntries)
	for i, o := range d.recent.Local {
		// Only positive overlap corroborates a report. The dish's bounds
		// remain authoritative; never paint extra local uncertainty red.
		matched := false
		if !o.LeftNetwork && !o.DishSwitched {
			for j, report := range d.recent.Dish {
				if o.StartNS < report.EndNS && report.StartNS < o.EndNS {
					row := &rows[len(d.recent.Dish)-1-j]
					row.SoftwareUpdate = row.SoftwareUpdate || o.SoftwareUpdate
					row.Reboot = row.Reboot || o.Reboot
					matched = true
				}
			}
		}
		if !matched {
			ongoing := d.openOutage != nil && d.openOutage.cause == unreachable && i == len(d.recent.Local)-1
			rows = append(rows, o.row(now, "daemon", ongoing))
		}
	}
	slices.SortStableFunc(rows, func(a, b outage) int { return cmp.Compare(b.Start, a.Start) })
	return rows[:min(maxOutageRows, len(rows))], total, count
}

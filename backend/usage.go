package main

import (
	"math"
	"time"

	dish "starlinkd/gen/spacex_api/device/dish"
)

const dailyVersion = 2 // the original daily.json had no version

type legacyUsage struct {
	Date      string       `json:"date"`
	DownBytes int64        `json:"downBytes"`
	UpBytes   int64        `json:"upBytes"`
	AllTime   dailyAllTime `json:"allTime"`
}

// The checkpoint includes invalid slots. They are holes, not seconds to
// claim on the next replay. Counter is one-based; Ts also marks a known
// baseline when a newly booted dish has written zero slots.
type usageCheckpoint struct {
	Counter uint64 `json:"counter"`
	Ts      int64  `json:"ts"`
	// No chart or minute may be reconstructed through this counter, even
	// after a subsequent restart. Ts may be a baseline, not a sample time.
	SkipThrough uint64 `json:"skipThrough,omitempty"`
	FrozenAt    int64  `json:"frozenAt,omitempty"` // observed unchanged; never refreshes Ts
	Boot        int32  `json:"boot"`
	Uptime      uint64 `json:"uptime"`
	HaveUptime  bool   `json:"haveUptime"`
}

// placement gives the decoder and the ledger the same end time and exclusive
// lower bound. Compare the full counter delta, not just the retained 900 slots.
// A pause might have happened anywhere between replies. Unless a repeated
// observation brackets the new samples, there is no safe date for that batch.
func (p usageCheckpoint) placement(now time.Time, cur uint64) (time.Time, uint64) {
	if cur < p.Counter {
		return now, cur
	}
	if cur == p.Counter {
		return time.Unix(p.Ts, 0).In(now.Location()), p.SkipThrough
	}
	delta := cur - p.Counter
	elapsed := now.Unix() - p.Ts
	slack := int64(rpcTimeout / time.Second)
	if elapsed < -slack || delta > uint64(elapsed+slack) {
		return now, cur
	}
	if elapsed-int64(delta) > slack || (p.Counter == p.SkipThrough && p.FrozenAt > p.Ts) {
		if p.FrozenAt > p.Ts && p.FrozenAt <= now.Unix() {
			diff := now.Unix() - p.FrozenAt - int64(delta)
			if diff >= -slack && diff <= slack {
				return now, p.Counter // only the post-freeze tail has a known time
			}
		}
		return now, cur // rebase without publishing the uncertain ring
	}
	end := time.Unix(p.Ts+int64(delta), 0).In(now.Location())
	if end.Format(time.DateOnly) > now.Format(time.DateOnly) {
		end = now // jitter must not book a future day
	}
	return end, p.SkipThrough
}

// Keep sub-byte remainders with their own day. A reset must not change
// today's carry, even when a late batch straddles midnight.
type usageCarry struct {
	Down float64 `json:"down"`
	Up   float64 `json:"up"`
}

func (c usageCarry) valid() bool {
	return c.Down >= 0 && c.Down < 1 && c.Up >= 0 && c.Up < 1
}

func (df *dailyFile) book(s usageSample, completed bool) {
	down, up, carry, observed := &df.DownBytes, &df.UpBytes, &df.Carry, &df.ObservedS
	if completed {
		a := &df.AllTime
		down, up, carry, observed = &a.DownBytes, &a.UpBytes, &a.Carry, &a.ObservedS
	}
	d, fd := math.Modf(s.downBps/8 + carry.Down)
	u, fu := math.Modf(s.upBps/8 + carry.Up)
	if !(s.downBps >= 0 && s.upBps >= 0 && d < math.MaxInt64 && u < math.MaxInt64) ||
		int64(d) >= math.MaxInt64-df.DownBytes-df.AllTime.DownBytes ||
		int64(u) >= math.MaxInt64-df.UpBytes-df.AllTime.UpBytes ||
		df.ObservedS >= math.MaxInt64-df.AllTime.ObservedS-1 {
		return
	}
	*down += int64(d)
	*up += int64(u)
	*carry = usageCarry{fd, fu}
	*observed++
}

// rollDaily advances only. Never roll a day back into itself on a clock
// adjustment. History fetched later can still contribute to completed days.
func (d *daemon) rollDaily(now time.Time) {
	df := &d.daily
	today := now.Format(time.DateOnly)
	if df.Date >= today {
		return
	}
	if df.Date != "" {
		a := &df.AllTime
		a.DownBytes += df.DownBytes
		a.UpBytes += df.UpBytes
		a.ObservedS += df.ObservedS
		down, fd := math.Modf(a.Carry.Down + df.Carry.Down)
		up, fu := math.Modf(a.Carry.Up + df.Carry.Up)
		a.DownBytes += int64(down)
		a.UpBytes += int64(up)
		a.Carry = usageCarry{fd, fu}
	}
	df.Date = today
	df.DownBytes, df.UpBytes, df.ObservedS = 0, 0, 0
	df.Carry = usageCarry{}
	df.OnlineS, df.TotalS, df.Outages = 0, 0, 0
	d.resetGuard = ""
}

// bookHistory consumes only the decoder's raw, validated one-second rates.
// The chart cursor starts empty on restart; the usage cursor survives it.
func (d *daemon) bookHistory(now time.Time, s *dish.DishGetStatusResponse, cur uint64, samples []usageSample) {
	df := &d.daily
	if df.Version != dailyVersion || !d.link.OnStarlink || d.dishID == "" || identifyDish(s).ID != d.dishID {
		return
	}
	prev := df.Checkpoint
	next := usageCheckpoint{
		Counter: cur, Ts: now.Unix(), Boot: s.GetDeviceInfo().GetBootcount(),
		Uptime: s.GetDeviceState().GetUptimeS(), HaveUptime: s.GetDeviceState() != nil,
	}
	if prev.Ts != 0 {
		// Without continuity evidence do not import an ambiguous overlap.
		// Bound the unsigned delta before using it in timestamp arithmetic.
		if next.Boot != prev.Boot || (prev.HaveUptime && next.HaveUptime && next.Uptime < prev.Uptime) {
			df.Checkpoint = next
			return
		}
		// A delayed response can regress the counter without a reboot.
		// Lowering our high-water mark here would rebook the next replay.
		if cur == prev.Counter {
			// Record the observation separately: the same ring on restart
			// must retain its original time, not the latest poll time.
			df.Checkpoint.FrozenAt = now.Unix()
			return
		}
		if cur < prev.Counter {
			return
		}
		end, skip := prev.placement(now, cur)
		next.Ts, next.SkipThrough = end.Unix(), skip
		if next.Boot == 0 && !(prev.HaveUptime && next.HaveUptime) {
			df.Checkpoint = next
			return
		}
	}
	for _, sample := range samples {
		if sample.counter <= max(prev.Counter, next.SkipThrough) || sample.counter > cur || cur-sample.counter >= ringSize {
			continue
		}
		ts := next.Ts - int64(cur-sample.counter)
		if ts <= df.Cutoff || ts < df.Since {
			continue
		}
		date := time.Unix(ts, 0).In(now.Location()).Format(time.DateOnly)
		if date <= df.Date {
			df.book(sample, date < df.Date)
		}
	}
	df.Checkpoint = next
}

// All-time is the sum in bytes, rounded once, never the sum of rounded GB.
func (d *daemon) buildUsage() usageStats {
	df := &d.daily
	a := df.AllTime
	u := usageStats{
		DownGB:        round((float64(df.DownBytes)+df.Carry.Down)/1e9, 2),
		UpGB:          round((float64(df.UpBytes)+df.Carry.Up)/1e9, 2),
		AllTimeDownGB: round((float64(a.DownBytes+df.DownBytes)+a.Carry.Down+df.Carry.Down)/1e9, 2),
		AllTimeUpGB:   round((float64(a.UpBytes+df.UpBytes)+a.Carry.Up+df.Carry.Up)/1e9, 2),
	}
	if df.Version == dailyVersion {
		u.Valid = true
		u.Date, u.Since, u.Through = df.Date, df.Since, df.Checkpoint.Ts
		u.FrozenAt = df.Checkpoint.FrozenAt
		u.ObservedS, u.AllTimeObservedS = df.ObservedS, df.ObservedS+a.ObservedS
	}
	return u
}

package main

import (
	"testing"
	"time"
)

func TestWireCadence(t *testing.T) {
	type poll struct {
		at     int // seconds since adoption
		active bool
		fetch  bool
	}
	var idle, active, mixed []poll
	for s := 2; s <= 600; s += 2 {
		active = append(active, poll{s, true, true})
		if s%10 == 0 {
			idle = append(idle, poll{s, false, s%60 == 0})
		}
	}
	for s := 0; s < 600; s += 60 {
		mixed = append(mixed,
			poll{s + 9, false, false}, poll{s + 20, false, false},
			poll{s + 23, true, true}, poll{s + 25, true, true},
			poll{s + 36, false, false}, poll{s + 47, false, false},
			poll{s + 57, false, false}, poll{s + 60, true, true})
	}

	for _, tc := range []struct {
		name    string
		polls   []poll
		bursty  bool
		missing int // attempted fetch with no history response
	}{
		{"idle", idle, false, 0},
		{"active", active, false, 0},
		{"bursty-active", active, true, 0},
		{"bursty-mixed", mixed, true, 23},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mkStub()
			h := mkHist(2*ringSize-7, []float32{20}, []float32{0})
			c.history = h
			c.status.DeviceInfo.Bootcount = 3
			c.status.DeviceState.UptimeS = h.Current + 60
			c.status.DownlinkThroughputBps, c.status.UplinkThroughputBps = 8_000, 800
			d := newDaemon(config{
				dir: t.TempDir(), interval: 2 * time.Second, idleInterval: 10 * time.Second,
				idleHistInterval: time.Minute, mapInterval: time.Hour,
			}, c)
			start := time.Date(2026, 12, 13, 12, 0, 0, 0, time.Local)
			d.goodTick(start, c.status, tc.polls[0].active, true, 0)
			saved := func() [2]int64 {
				t.Helper()
				m := readJSON(t, d.partitionDir(c.status.DeviceInfo.Id), "daily.json")
				return [2]int64{int64(jsonNum(t, m, "downBytes")), int64(jsonNum(t, m, "upBytes"))}
			}
			if got := saved(); got != [2]int64{} {
				t.Fatalf("adoption booked pre-watch bytes: %v", got)
			}

			var downBits, upBits int64
			prev := 0
			for _, p := range tc.polls {
				for s := prev + 1; s <= p.at; s++ {
					down, up := 8_000, 800
					if tc.bursty {
						// Fractional bytes carry across fetches; bursts in each direction differ.
						down, up = 8_001+8*(s%31), 803+8*(s%11)
						if s%19 == 1 {
							down += 8_000_000
						}
						if s%7 == 0 {
							up += 400_000
						}
					}
					downBits += int64(down)
					upBits += int64(up)
					// Current is the next write, not the newest sample.
					slot := h.Current % ringSize
					h.DownlinkThroughputBps[slot], h.UplinkThroughputBps[slot] = float32(down), float32(up)
					h.Current++
					c.status.DeviceState.UptimeS++
					c.status.DownlinkThroughputBps, c.status.UplinkThroughputBps = float32(down), float32(up)
				}
				if p.at == tc.missing {
					c.history = nil
				}
				now := start.Add(time.Duration(p.at) * time.Second)
				d.goodTick(now, c.status, p.active, p.fetch, time.Duration(p.at-prev)*time.Second)
				if p.at == tc.missing {
					if got := saved(); got != [2]int64{} {
						t.Errorf("before first successful delta, booked %v bytes from status", got)
					}
					c.history = h
				}
				prev = p.at
			}
			want := [2]int64{downBits / 8, upBits / 8}
			got := saved()
			if got != want {
				t.Errorf("600s down/up bytes = %v, want %v", got, want)
			}
			d.goodTick(start.Add(602*time.Second), c.status, true, true, 2*time.Second)
			if replay := saved(); replay != got {
				t.Errorf("identical cursor replay changed down/up bytes from %v to %v", got, replay)
			}
		})
	}
}

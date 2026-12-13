package main

import (
	"testing"
	"time"
)

func TestExclusiveHistory(t *testing.T) {
	now := time.Date(2026, 12, 13, 17, 11, 37, 654321000, time.UTC)
	d, err := newFakeDish("clean", now)
	if err != nil {
		t.Fatal(err)
	}
	d.bootAt = now.Truncate(time.Second).Add(-901 * time.Second)
	for _, count := range []uint64{0, 1, 899, 900, 901, 2701} {
		at := d.bootAt.Add(time.Duration(count)*time.Second + 654*time.Millisecond)
		h, st := d.history(at), d.status(at)
		if h.Current != count || st.DeviceState.UptimeS != count {
			t.Fatalf("after %d s: current=%d uptime=%d", count, h.Current, st.DeviceState.UptimeS)
		}
		for i, power := range h.PowerIn {
			if (power > 0) != (uint64(i) < count) {
				t.Fatalf("current=%d: unexpected power at slot %d: %v", count, i, power)
			}
		}
		if count == 0 {
			continue
		}
		i := (count - 1) % ringSize
		if h.DownlinkThroughputBps[i] != st.DownlinkThroughputBps || h.UplinkThroughputBps[i] != st.UplinkThroughputBps ||
			h.PopPingLatencyMs[i] != st.PopPingLatencyMs || h.PopPingDropRate[i] != st.PopPingDropRate {
			t.Fatalf("current=%d: slot %d disagrees with status", count, i)
		}
	}
	// Advancing across the wrap replaces only slot zero.
	before, after := d.history(now.Add(-time.Second)), d.history(now)
	for i, down := range after.DownlinkThroughputBps {
		if (down != before.DownlinkThroughputBps[i]) != (i == 0) {
			t.Fatalf("unexpected change across 900→901 at slot %d", i)
		}
	}
}

func TestDishOutageGPS(t *testing.T) {
	now := time.Date(2026, 12, 13, 17, 11, 0, 0, time.UTC)
	d, err := newFakeDish("busy", now)
	if err != nil {
		t.Fatal(err)
	}
	h := d.history(now)
	o := h.Outages[len(h.Outages)-1]
	start := now.Add(-260 * time.Second)
	if o.StartTimestampNs+315964782_000000000 != start.UnixNano() || o.DurationNs != uint64(7*time.Second) {
		t.Fatalf("unexpected GPS outage: %v", o)
	}
	for offset := -1; offset <= 7; offset++ {
		at := start.Add(time.Duration(offset)*time.Second + 500*time.Millisecond)
		st := d.status(at)
		i := (st.DeviceState.UptimeS - 1) % ringSize
		down := offset >= 0 && offset < 7
		if (st.DownlinkThroughputBps == 0) != down || (st.UplinkThroughputBps == 0) != down ||
			(st.PopPingDropRate == 1) != down || st.DownlinkThroughputBps != h.DownlinkThroughputBps[i] {
			t.Fatalf("status/history disagree with outage at %+d s", offset)
		}
	}
}

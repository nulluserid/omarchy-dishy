package main

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	grpcstatus "google.golang.org/grpc/status"

	api "starlinkd/gen/spacex_api/device/device"
	dish "starlinkd/gen/spacex_api/device/dish"
)

// dial connects to the dish. The connection is lazy; failures surface per
// RPC. Client keepalive pings retest a transport that has been quiet longer
// than any healthy cadence gap, so a silently stalled HTTP/2 session is
// reaped and re-dialed instead of timing out every RPC forever.
func dial(target string) (*grpc.ClientConn, error) {
	var err error
	target, err = normalizeTarget(target)
	if err != nil {
		return nil, err
	}
	// Treat even resolver-named hosts ("unix:9200", "dns:9200") as TCP
	// host:port, not opaque gRPC resolver URIs.
	return grpc.NewClient("dns:///"+target,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                keepalivePingInterval,
			Timeout:             keepalivePongTimeout,
			PermitWithoutStream: true, // stalls happen between ticks, with no stream open
		}))
}

// rpcErr renders a failed Handle call as "code: message". The message is
// the peer's own text, hostile-sized on a hostile endpoint, and it is
// written into status.json on every fail tick — so the whole string is
// clipped, never trusted.
func rpcErr(err error) string {
	s := grpcstatus.Convert(err)
	return clip(s.Code().String()+": "+s.Message(), maxRPCErrorRunes)
}

func (d *daemon) vlog(format string, args ...any) {
	if d.cfg.verbose {
		fmt.Fprintf(osStderr, "starlinkd: "+format+"\n", args...)
	}
}

// warn logs an error only when its message changes (rate-limited).
// An empty message resets the rate-limit key without logging.
func (d *daemon) warn(msg string) {
	if msg == "" {
		d.lastErr = ""
		return
	}
	if msg != d.lastErr {
		d.vlog("%s", msg)
		d.lastErr = msg
	}
}

// tick runs one poll cycle. It never panics and never blocks longer than
// ~3 RPC timeouts; every error path still refreshes the state files.
// active means the dashboard is open (or the probe burst is running): fast
// cadence, hist.json writes, obstruction-map refreshes.
func (d *daemon) tick(active bool) {
	now := time.Now()
	d.checkTarget()
	d.checkObservationGap(now)
	d.updateRoute(now)
	d.drainGeo()
	d.maybeFetchGeo(now, active)

	// A suspend can advance only wall time. Neither a sleep nor a clock
	// step is evidence about availability.
	dt := now.Sub(d.lastTickAt)
	gap := observationGap(now, d.lastTickAt)
	if gap {
		dt = 0
	}
	d.lastTickAt = now

	// History ingest runs every active tick and every idleHistInterval in the
	// background (keeps dailies accurate and the ring current at 60s cost).
	// Go's monotonic clock can stop across suspend. Compare against wall
	// time as well so wake-up need not wait out the rest of an idle lease.
	fetchHist := active || gap || now.Sub(d.lastHist) >= d.cfg.idleHistInterval

	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	resp, err := d.client.Handle(ctx, &api.Request{Request: &api.Request_GetStatus{GetStatus: &api.GetStatusRequest{}}})
	cancel()
	if err != nil {
		d.failTick(now, rpcErr(err), dt, active)
		d.postTick(now, false)
		return
	}
	s := resp.GetDishGetStatus()
	// Identity check: an answer counts as dish evidence only when it comes
	// back AS a Starlink dish. Residential cable modems / routers can hold
	// the dish's address and respond, but never with dish device info.
	if s == nil || s.GetDeviceInfo() == nil {
		d.pendingID, d.pendingIDTicks = "", 0
		d.publishPendingTick(now, "not answering as a Starlink dish (no device info)")
		d.postTick(now, false)
		return
	}
	d.warn("") // success resets rate-limit key

	d.goodTick(now, s, active, fetchHist, dt)
	d.postTick(now, true)
}

// postTick books the one-shot probe: only the transition into failure starts
// a burst, so a machine parked away from the dish does not permanently poll
// at 2 s. The transition is not a free pass either: at most probeArmMax
// bursts in any rolling probeArmWindow. A dish alternating good/fail gets
// its first bursts and then the idle cadence, which still sees it recover —
// without the bound it kept the daemon at 2 s indefinitely (measured). The
// route-change re-arm is separate and stays as it is.
func (d *daemon) postTick(now time.Time, ok bool) {
	if !ok && d.lastTickOK {
		switch {
		case d.probeArmAllowed(now):
			if d.probeHeld {
				d.probeHeld = false
				d.vlog("failure probe: re-armed again")
			}
			d.probeUntil = now.Add(probeWindow)
			d.vlog("failure probe: %s window", probeWindow)
		case !d.probeHeld: // logged on the edge only, not on every held transition
			d.probeHeld = true
			d.vlog("failure probe: not re-armed, %d bursts in the last %s", probeArmMax, probeArmWindow)
		}
	}
	d.lastTickOK = ok
}

// probeArmAllowed records a failure-probe re-arm at now and reports whether
// it fits the budget: at most probeArmMax in any rolling probeArmWindow. The
// stamps live in one small slice, pruned in place, so nothing is allocated
// once it is full.
func (d *daemon) probeArmAllowed(now time.Time) bool {
	cutoff := now.Add(-probeArmWindow)
	kept := d.probeArms[:0]
	for _, t := range d.probeArms {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	d.probeArms = kept
	if len(kept) >= probeArmMax {
		return false
	}
	d.probeArms = append(kept, now)
	return true
}

// publishPendingTick writes status.json (no hist/day writes) for a debounced
// identity-switch candidate: nothing is booked, ingested, or transitioned
// until the same id persists, so a hostile rotating id never touches
// accumulated state.
func (d *daemon) publishPendingTick(now time.Time, msg string) {
	d.resetGuard = ""
	if d.pendingID == "" {
		d.endObservation(observationLost)
	}
	d.verified = false
	d.observedAt = time.Time{}
	d.failed = 0
	d.updateLink(now, false)
	d.saveOutages()
	d.persist(now, &statusFile{
		Ts: now.Unix(), Pending: true, State: "OFFLINE", Error: msg,
		Alerts: []alert{}, Outages: []outage{}, Link: d.link,
	}, nil)
}

func (d *daemon) goodTick(now time.Time, s *dish.DishGetStatusResponse, active, fetchHist bool, dt time.Duration) {
	d.checkTarget()
	d.checkObservationGap(now)
	// Dish identity: accumulated state is per dish. A different id than the
	// loaded partition — including the first sighting after start — switches
	// before anything books (CONTRACT.md v4). A new id from a KNOWN dish must
	// persist for dishSwitchDebounceTicks consecutive good ticks first: a
	// hostile endpoint rotating ids per tick then never creates partitions.
	// The id and hardware string are taken clipped from the trust boundary
	// (identifyDish): the id compared here is the same one that reaches the
	// partition, every state file and the notification text.
	ident := identifyDish(s)
	id := ident.ID
	if strings.TrimSpace(id) == "" {
		d.pendingID, d.pendingIDTicks = "", 0
		d.publishPendingTick(now, "missing dish identity")
		return
	}
	switch {
	case d.dishID == "":
		if !d.switchDish(now, id, ident.HW) {
			d.publishPendingTick(now, "dish partition unavailable")
			return
		}
	case id == d.dishID:
		d.pendingID, d.pendingIDTicks = "", 0
	default:
		if id != d.pendingID {
			d.pendingID, d.pendingIDTicks = id, 0
		}
		d.pendingIDTicks++
		if d.pendingIDTicks < dishSwitchDebounceTicks {
			d.publishPendingTick(now, "confirming dish identity")
			return
		}
		if !d.switchDish(now, id, ident.HW) {
			d.publishPendingTick(now, "dish partition unavailable")
			return
		}
		fetchHist = true
	}
	state, detail := deriveState(s)
	if !d.verified {
		d.endObservation(observationLost)
		dt = 0
	}
	d.verified = true
	d.lastStatus = s
	d.updateLink(now, true)
	// Identity-verified dish answer: advance the stamp exactly here — the
	// only path that ever does (applyGeo's link recompute carries reason
	// without stamping). The outage gate (failTick) treats this field as
	// "a real dish answer postdates X".
	d.link.LastDishOK = now.Unix()
	// Retention evidence (CONTRACT.md): the sweep's "connected" marker.
	// Fail ticks never reach this, so an adopted-but-never-reconnected
	// partition ages out even though its daily.json keeps being written
	// (pre-stamp files are seeded from mtime at load, freezing the stamp).
	d.daily.LastSeen = now.Unix()
	d.rollDaily(now)

	// History: delta-process the ring and refresh dish-reported outages.
	histOK := false
	var usageCursor uint64
	var res ingestResult
	if fetchHist || d.failed > 0 {
		ingestGap := now.Round(0).Sub(d.lastHist.Round(0))
		var h *api.Response
		h = d.fetch(now, &api.Request{Request: &api.Request_GetHistory{GetHistory: &api.GetHistoryRequest{}}})
		// Every array consume() indexes must be the full ring: a short or
		// hostile response (a LAN endpoint answering as the dish can send
		// 900 latencies with an empty drop array) is rejected whole, never
		// ingested — an index panic here would crash-loop the daemon.
		if hh := h.GetDishGetHistory(); fullHistory(hh) {
			uptime, haveUp := uint64(0), false
			if ds := s.GetDeviceState(); ds != nil {
				uptime, haveUp = ds.GetUptimeS(), true
			}
			res = d.ingest(hh, uptime, haveUp, now)
			usageCursor = hh.GetCurrent()
			d.lastHist = now
			d.observeDishOutages(hh.GetOutages(), now, ingestGap)
			histOK = true
		} else if h != nil {
			d.vlog("history: short response")
		}
	}

	// Obstruction map is only needed for the dashboard: skip entirely while
	// the panel is closed. On the first open the last map is minutes old —
	// good enough until the next active due tick refreshes it.
	//
	// The refresh clock advances on EVERY completed attempt, whatever came
	// of it — accepted, refused by validation, refused by the per-call size
	// cap, timed out, unavailable — so the endpoint is asked at most once
	// per mapInterval, and a hanging one costs the tick loop at most one RPC
	// timeout per interval. There is no retry on failure: retrying on the
	// next tick turned an oversize answer into a per-tick download
	// (measured: 9 requests in 9 active ticks). Only an accepted map
	// replaces the last one — last-good-wins, the rule the state files follow
	// ("a hostile value must not replace previously written state"). A
	// switch clears the map explicitly, so nothing of the old dish's
	// survives here. A validation refusal is printed with its reason —
	// with or without -v, once per reason until it changes or a map is
	// accepted again.
	if active && now.Sub(d.lastMap) >= d.cfg.mapInterval {
		m := d.fetch(now, &api.Request{Request: &api.Request_DishGetObstructionMap{DishGetObstructionMap: &dish.DishGetObstructionMapRequest{}}},
			grpc.MaxCallRecvMsgSize(maxObsMapRecvBytes))
		d.lastMap = now
		om, why := toObsMap(m.GetDishGetObstructionMap())
		switch {
		case om != nil:
			d.mapData = om
			d.lastMapWhy = ""
		case m != nil: // a failed RPC was already logged by fetch
			// Printed unconditionally: the shipped unit runs without -v, and
			// behind warn the reason never reached a default install's
			// journal. Bounded on its own key — warn's is cleared by every
			// good status tick, so a continuing refusal repeated on each
			// attempt there.
			if why != d.lastMapWhy {
				fmt.Fprintf(osStderr, "starlinkd: obstruction_map: rejected (%s)\n", why)
				d.lastMapWhy = why
			}
		}
	}

	// Daily/session counters — only while on the Starlink network
	// (CONTRACT.md "Off-network accounting": parked elsewhere ≠ dish downtime).
	if histOK {
		d.bookHistory(now, s, usageCursor, res.usage)
	}

	if d.failed == 0 {
		d.bookAvailability(now, state == "ONLINE")
	}
	d.observedAt = now
	d.annotateOutages(now, state, s)
	d.handleTransitions(now, s, state, dt)
	if d.openOutage != nil && (state == "ONLINE" || d.openOutage.cause == unreachable) {
		d.closeOutage(contactRestored)
	}
	d.failed = 0

	sf := d.buildStatus(now, s, state, detail)
	// hist.json is written on active ticks (the only consumer reads it while
	// the panel is open); idle ticks keep the ring in memory only.
	var hf *histFile
	if active {
		hf = d.buildHist(now)
	}
	d.persist(now, sf, hf)
}

// An egress answer can keep the widget visible but cannot identify a
// terminal. Only consecutive misses on a verified route bracket an observed
// loss of contact. A single miss and the interval to recovery are unknown.
func (d *daemon) failTick(now time.Time, msg string, dt time.Duration, active bool) {
	d.checkTarget()
	d.checkObservationGap(now)
	d.pendingID, d.pendingIDTicks = "", 0
	d.warn("status rpc: " + msg)
	d.updateLink(now, false)
	if d.dishID != "" {
		d.rollDaily(now)
	}
	if d.verified && d.warm && !d.observedAt.IsZero() && d.link.Reason == "egress" && d.link.LastDishOK >= d.lastRouteChangedUnix {
		d.failed++
		if d.failed >= 2 {
			d.bookAvailability(now, false)
			d.observeUnreachable(now)
		}
		d.observedAt = now
	} else {
		d.endObservation(observationLost)
	}
	if d.dishID == "" || (!d.verified && d.lastStatus != nil && d.link.OnStarlink) {
		d.publishPendingTick(now, msg)
		return
	}

	sf := d.buildStatusFail(now, msg)
	d.persist(now, sf, nil)
}

// fetch performs one unary Handle call; nil response on any failure. opts
// are per-call gRPC options — a reply cap belongs to the one RPC that needs
// it, never to the client-wide default the other calls share.
func (d *daemon) fetch(now time.Time, req *api.Request, opts ...grpc.CallOption) *api.Response {
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	resp, err := d.client.Handle(ctx, req, opts...)
	if err != nil {
		d.warn(requestName(req) + ": " + rpcErr(err))
		return nil
	}
	return resp
}

func requestName(req *api.Request) string {
	switch req.GetRequest().(type) {
	case *api.Request_GetHistory:
		return "get_history"
	case *api.Request_DishGetObstructionMap:
		return "obstruction_map"
	default:
		return "request"
	}
}

// ---- history ring processing ----

type ingestResult struct {
	samples int
	usage   []usageSample
}

type usageSample struct {
	counter        uint64 // one-based, newest is current
	wall           time.Time
	downBps, upBps float64
}

func fullHistory(h *dish.DishGetHistoryResponse) bool {
	return len(h.GetPopPingLatencyMs()) == ringSize &&
		len(h.GetPopPingDropRate()) == ringSize &&
		len(h.GetDownlinkThroughputBps()) == ringSize &&
		len(h.GetUplinkThroughputBps()) == ringSize
}

// current is a cumulative count: read [max(previous, current-900, 0), current).
// Only array access wraps. A counter regression cannot be a normal wrap.
func (d *daemon) ingest(h *dish.DishGetHistoryResponse, uptime uint64, haveUptime bool, now time.Time) ingestResult {
	if !fullHistory(h) {
		return ingestResult{}
	}
	cur := h.GetCurrent()
	boot := d.lastStatus.GetDeviceInfo().GetBootcount()
	reboot := d.sampled && (boot != d.lastHistBoot ||
		(haveUptime && d.haveUptime && uptime < d.lastUptime))
	prev := d.prevCur
	now = now.Round(0) // wall time includes suspend
	if !d.sampled || reboot || cur < prev {
		// After a discontinuity only a ring that fits entirely in a
		// demonstrably new boot can be backfilled. Otherwise take a baseline.
		proven := reboot && haveUptime && cur <= uptime &&
			!d.lastSampleWall.IsZero() && float64(uptime) <= now.Sub(d.lastSampleWall).Seconds()
		if d.sampled && !proven {
			prev = cur
			d.baselineAt = now
		} else {
			prev = 0
			d.baselineAt = time.Time{}
		}
		d.resetArrays()
		d.hasHist, d.haveUptime = false, false
		d.lastSampleWall = time.Time{}
		d.lastNewest = 0
	} else if !d.baselineAt.IsZero() && cur > prev {
		// A stale reply followed by the original counter is not a burst
		// of new traffic. Require the delta to fit the elapsed interval
		// before resuming a stream with uncertain continuity.
		if float64(cur-prev) > now.Sub(d.baselineAt).Seconds()+rpcTimeout.Seconds() {
			prev = cur
			d.baselineAt = now
		} else {
			d.baselineAt = time.Time{}
		}
	}
	d.sampled, d.prevCur, d.lastHistBoot = true, cur, boot
	if haveUptime {
		d.haveUptime, d.lastUptime = true, uptime
	}
	// The chart starts empty after adoption. Reconstruct only the suffix
	// whose placement survived in the ledger, at its original sample time.
	cp := d.daily.Checkpoint
	anchored := cp.Ts != 0 && cp.Boot == boot && !(haveUptime && cp.HaveUptime && uptime < cp.Uptime)
	if anchored {
		end, skip := cp.placement(now, cur)
		if skip != 0 && skip >= prev {
			d.resetArrays()
			d.hasHist = false
			d.lastSampleWall = time.Time{}
			prev = skip
		}
		now = end
	}
	count := min(cur-prev, uint64(ringSize))
	d.lastPowerW = 0
	if count == 0 {
		d.takeLivePower(h)
		return ingestResult{}
	}
	if !anchored && d.hasHist && count < ringSize {
		// Preserve one-second spacing across ordinary RPC jitter. A clock
		// step or a stalled stream breaks the implicit spacing of the chart;
		// never slide the old slots along to the new anchor.
		next := d.lastSampleWall.Add(time.Duration(count) * time.Second)
		if now.Sub(next).Abs() <= rpcTimeout {
			now = next
		} else {
			d.resetArrays()
		}
	}
	return d.consume(h, count, cur, now)
}

// Leave enough room even for the sum of a complete ring in signed bytes.
func validRate(bps float64) bool {
	return bps >= 0 && bps < float64(math.MaxInt64)/ringSize*8
}

// consume decodes each second once, oldest first. A gap occupies a second
// but contributes neither a measurement nor usage (including coverage).
func (d *daemon) consume(h *dish.DishGetHistoryResponse, count, cur uint64, end time.Time) ingestResult {
	if !fullHistory(h) || count == 0 || count > ringSize || count > cur {
		return ingestResult{}
	}
	res := ingestResult{samples: int(count), usage: make([]usageSample, 0, count)}
	for g := cur - count; g < cur; g++ {
		slot := g % ringSize
		for _, series := range d.arrays {
			series[slot] = nil
		}
		lat, drop := float64(h.PopPingLatencyMs[slot]), float64(h.PopPingDropRate[slot])
		down, up := float64(h.DownlinkThroughputBps[slot]), float64(h.UplinkThroughputBps[slot])
		// Firmware pads skipped seconds with a zero latency and no loss.
		// A fully dropped ping, in contrast, can carry real traffic.
		if !(drop >= 0 && drop <= 1 && lat >= 0 && lat <= math.MaxFloat32) ||
			(drop < 1 && lat == 0) || !validRate(down) || !validRate(up) {
			continue
		}
		if len(h.PowerIn) == ringSize {
			power := float64(h.PowerIn[slot])
			if power >= 0 && power <= math.MaxFloat32 {
				d.arrays[aPow][slot] = &power
			}
		}
		if drop < 1 {
			d.arrays[aLat][slot] = &lat
		}
		downMbps, upMbps := down/1e6, up/1e6
		d.arrays[aDown][slot], d.arrays[aUp][slot], d.arrays[aDrop][slot] = &downMbps, &upMbps, &drop
		wall := end.Add(-time.Duration(cur-1-g) * time.Second)
		res.usage = append(res.usage, usageSample{counter: g + 1, wall: wall, downBps: down, upBps: up})
	}
	if d.link.OnStarlink {
		d.feedHistory(res.usage)
	}
	d.hasHist = true
	d.lastNewest = int((cur - 1) % ringSize)
	d.lastSampleWall = end
	d.takeLivePower(h)
	return res
}

// A new answer without power telemetry withdraws the live reading even
// when the cursor is unchanged. Never borrow power from an earlier slot.
func (d *daemon) takeLivePower(h *dish.DishGetHistoryResponse) {
	if !d.hasHist || len(h.GetPowerIn()) != ringSize {
		return
	}
	if p := d.arrays[aPow][d.lastNewest]; p != nil {
		d.lastPowerW = round(*p, 1)
	}
}

func pf(v float64, n int) *float64 {
	r := round(v, n)
	return &r
}

// ---- transitions, alerts, hysteresis ----

func (d *daemon) handleTransitions(now time.Time, s *dish.DishGetStatusResponse, state string, dt time.Duration) {
	if d.warm && state != d.prevState {
		d.emit(event{Type: "state_change", From: d.prevState, To: state}, "", "")
		d.vlog("state %s -> %s", d.prevState, state)
	}
	d.prevState = state

	cur := map[string]bool{}
	for _, a := range decodeAlerts(s.GetAlerts()) {
		cur[a.ID] = true
	}
	if d.warm {
		for id := range cur {
			if !d.prevAlerts[id] {
				label := titleCase(id)
				d.emit(event{Type: "alert_set", ID: id, Label: label},
					"Starlink alert", label)
			}
		}
		for id := range d.prevAlerts {
			if !cur[id] {
				d.emit(event{Type: "alert_cleared", ID: id, Label: titleCase(id)}, "", "")
			}
		}
	}
	d.prevAlerts = cur

	fraction := float64(s.GetObstructionStats().GetFractionObstructed())
	if d.hyst.step(fraction, dt.Seconds()) {
		d.emit(event{Type: "obstruction_heavy", Fraction: round(fraction, 5)},
			"Starlink obstructed", fmt.Sprintf("%.1f%% obstruction, last 60s", fraction*100))
	}

	if !d.warm {
		d.warm = true // first good tick: state recorded, nothing announced
	}
}

// emit appends an event and, when summary is non-empty, sends a
// notification — unless the notification bucket is spent, in which case the
// event is still recorded and only the notification is dropped. Neither is
// ever fatal. notifySend stays synchronous; the bucket is what bounds how
// long that can stall the tick loop — at most notifyBurst sends, each under
// its own timeout, per refill window.
func (d *daemon) emit(ev event, summary, body string) {
	ev.Ts = time.Now().Unix()
	if err := appendEvent(d.cfg.dir, ev); err != nil {
		d.vlog("events: %v", err)
	}
	if summary == "" {
		return
	}
	if !d.notifyAllowed() {
		d.vlog("notify: rate-limited (%s)", summary)
		return
	}
	if err := notifySend(summary, body); err != nil {
		d.vlog("notify: %v", err)
	}
}

// notifyAllowed takes one token from the notification bucket. Refill is
// measured on the monotonic reading time.Now() carries, so a wall-clock jump
// can neither drain it nor refill it.
func (d *daemon) notifyAllowed() bool {
	now := time.Now()
	d.notifyTokens = min(notifyBurst, d.notifyTokens+now.Sub(d.notifyAt).Seconds()/notifyRefill.Seconds())
	d.notifyAt = now
	if d.notifyTokens < 1 {
		return false
	}
	d.notifyTokens--
	return true
}

// ---- file builders ----

// dishIdent is a dish's identity as the daemon may use it anywhere: the
// device id, hardware and software strings of an answer, clipped at the dish
// trust boundary. Every consumer — status.json on good and fail ticks, the
// identity comparison in goodTick, the partition key, config.json's
// lastDish, events.jsonl and the notification text — derives from this one
// conversion, so they all agree on the same bounded id.
type dishIdent struct {
	ID, HW, SW string
}

func identifyDish(s *dish.DishGetStatusResponse) dishIdent {
	di := s.GetDeviceInfo()
	return dishIdent{
		ID: clip(di.GetId(), maxDishStrRunes),
		HW: clip(di.GetHardwareVersion(), maxDishStrRunes),
		SW: clip(di.GetSoftwareVersion(), maxDishStrRunes),
	}
}

func (d *daemon) sampleTs() int64 {
	if d.lastSampleWall.IsZero() {
		return 0
	}
	return d.lastSampleWall.Unix()
}

func (d *daemon) historyStats(now time.Time) (lat5mStats, drop15Stats) {
	lat := latStats(d.arrays[aLat], d.lastNewest, sampleWindow(d.lastSampleWall, now, 300))
	ratio, n := dropMean(d.arrays[aDrop], d.lastNewest, sampleWindow(d.lastSampleWall, now, ringSize))
	return lat, drop15Stats{Ratio: ratio, Samples: n}
}

func (d *daemon) buildStatus(now time.Time, s *dish.DishGetStatusResponse, state, detail string) *statusFile {
	di := s.GetDeviceInfo()
	ident := identifyDish(s)
	o := s.GetObstructionStats()
	lat, drop := d.historyStats(now)
	var rows []outage
	rows, drop.TotalOutageS, drop.Count15m = d.outageSummary(now)
	// Power is published only when the dish meters it. Hardware that does
	// not answers with no powerIn or with 0.0 W for every sample, which a
	// running dish never draws: either way there is nothing to show, and
	// a published 0 was read as a real "0.0 W" (#10).
	var livePower *float64
	if d.lastPowerW > 0 && sampleWindow(d.lastSampleWall, now, 60) > 0 {
		livePower = pf(d.lastPowerW, 1)
	}

	sf := &statusFile{
		WatchID: d.watchID, HistRevision: d.histRevision, Outages: rows,
		Ts:       now.Unix(),
		SampleTs: d.sampleTs(),
		Ok:       true,
		Dish: dishInfo{
			ID:        ident.ID,
			HW:        ident.HW,
			SW:        ident.SW,
			Dir:       d.publishedDir(),
			BootCount: int64(di.GetBootcount()),
			UptimeS:   int64(s.GetDeviceState().GetUptimeS()),
			EthMbps:   int64(s.GetEthSpeedMbps()),
		},
		State:       state,
		StateDetail: detail,
		Live: &liveStats{
			LatencyMs: round(float64(s.GetPopPingLatencyMs()), 1),
			DownMbps:  round(float64(s.GetDownlinkThroughputBps())/1e6, 2),
			UpMbps:    round(float64(s.GetUplinkThroughputBps())/1e6, 2),
			PowerW:    livePower,

			TypicalDownMbps: typicalDownNow(&d.arrays, d.lastNewest, d.lastSampleWall, now),
		},
		Lat5m:   lat,
		Drop15m: drop,
		Usage:   d.buildUsage(),
		Avail:   d.availability(),
		Obs: obsStats{
			Fraction:        round(float64(o.GetFractionObstructed()), 5),
			TimeObstructedS: int64(o.GetTimeObstructed() + 0.5),
			ValidS:          int64(o.GetValidS() + 0.5),
		},
		Alerts: decodeAlerts(s.GetAlerts()),
		Update: updateStats{
			State:       strings.TrimPrefix(s.GetSoftwareUpdateState().String(), "SOFTWARE_UPDATE_STATE_"),
			ProgressPct: round(float64(s.GetSoftwareUpdateStats().GetSoftwareUpdateProgress()), 2),
		},
		Gps: gpsStats{
			Valid: s.GetGpsStats().GetGpsValid(),
			Sats:  int64(s.GetGpsStats().GetGpsSats()),
		},
		Link: d.link,
	}
	if geoPublishable(d.geo, now) {
		g := d.geo
		sf.Geo = &g
	}
	d.lastObs = sf.Obs
	return sf
}

// buildStatusFail renders the contract's ok:false / OFFLINE shape, keeping
// last-known dish identity and observations so widgets degrade gracefully.
func (d *daemon) buildStatusFail(now time.Time, msg string) *statusFile {
	lat, drop := d.historyStats(now)
	var rows []outage
	rows, drop.TotalOutageS, drop.Count15m = d.outageSummary(now)
	sf := &statusFile{
		WatchID: d.watchID, HistRevision: d.histRevision, Outages: rows,
		Ts:       now.Unix(),
		SampleTs: d.sampleTs(),
		Ok:       false,
		Error:    msg,
		State:    "OFFLINE",
		Alerts:   []alert{},
		Obs:      d.lastObs,
		Lat5m:    lat,
		Drop15m:  drop,
	}
	sf.Dish.ID = d.dishID
	if s := d.lastStatus; s != nil && identifyDish(s).ID == d.dishID {
		ident := identifyDish(s) // the same clipped identity the good ticks published
		sf.Dish = dishInfo{
			ID: ident.ID, HW: ident.HW, SW: ident.SW,
			BootCount: int64(s.GetDeviceInfo().GetBootcount()), EthMbps: int64(s.GetEthSpeedMbps()),
		}
	}
	sf.Dish.Dir = d.publishedDir() // set even before any answer: an adopted partition is being written
	sf.Usage = d.buildUsage()      // the same lifetime as a good tick: offline is not a new day
	sf.Avail = d.availability()
	sf.Link = d.link
	if geoPublishable(d.geo, now) {
		g := d.geo
		sf.Geo = &g
	}
	return sf
}

// ringHasPositive reports whether a holds a positive sample, the mark of a
// dish that meters power. One that does not fills the ring with nils (no
// powerIn in the answer) or with real zeros, and neither is a reading.
func ringHasPositive(a []*float64) bool {
	for _, v := range a {
		if v != nil && *v > 0 {
			return true
		}
	}
	return false
}

// buildHist emits the ring time-ordered (oldest→newest, per CONTRACT): the
// arrays are slot-indexed, so rotate around the newest sample's slot.
func (d *daemon) buildHist(now time.Time) *histFile {
	outs := d.dishRows(now, 20)
	rotated := func(a []*float64, precision int) []*float64 {
		out := make([]*float64, ringSize)
		values := make([]float64, ringSize)
		for k := range out {
			if v := a[(d.lastNewest+1+k)%ringSize]; v != nil {
				values[k] = round(*v, precision)
				out[k] = &values[k]
			}
		}
		return out
	}
	// powerW keeps its n entries like every series — the consumer refuses
	// a hist.json whose series differ in length — but is null throughout
	// when the ring holds no positive sample: an unmetered dish's flat line
	// of zeros was drawn as a real 0 W trace (#10).
	power := make([]*float64, ringSize)
	if ringHasPositive(d.arrays[aPow]) {
		power = rotated(d.arrays[aPow], 1)
	}
	return &histFile{
		Ts:      d.sampleTs(),
		WatchID: d.watchID, HistRevision: d.histRevision + 1,
		N:         ringSize,
		IntervalS: sampleIntervalS,
		LatencyMs: rotated(d.arrays[aLat], 2),
		DownMbps:  rotated(d.arrays[aDown], 2),
		UpMbps:    rotated(d.arrays[aUp], 2),
		PowerW:    power,
		DropRate:  rotated(d.arrays[aDrop], 2),
		Outages:   outs,
		Map:       d.mapData,
	}
}

// Obstruction-map bounds at the dish trust boundary. The endpoint is
// unauthenticated, and the QML consumer visits every declared cell on the
// GUI thread while re-parsing hist.json every 2 s — an unbounded map is a
// shell stall the dish can trigger at will.
const (
	// maxObsMapDim caps each declared dimension. A real dish reports
	// 123x123 (the live Mini; the round dish reported the same grid in
	// 2021), so 256x256 leaves room without admitting stall-sized grids.
	maxObsMapDim = 256
	// maxObsMapRecvBytes caps the DishGetObstructionMap reply per call, not
	// client-wide: a map at the bound is 256 KiB on the wire (packed
	// float32), while GetHistory legitimately carries five 900-sample arrays
	// and keeps the gRPC default.
	maxObsMapRecvBytes = 1 << 20
)

// toObsMap converts a dish obstruction map into the published shape, or
// refuses it WHOLE with the reason why. The QML consumer loops rows*cols on
// the GUI thread (ObsMap.qml), so a response that is not a coherent, bounded
// grid is rejected rather than truncated or repaired — never trust a partial
// view of the sky. The reason is what the daemon logs, so a refusal is never
// silent: an operator reading the log can tell a hostile grid from a dish
// that changed its format.
func toObsMap(m *dish.DishGetObstructionMapResponse) (*obsMap, string) {
	if m == nil {
		return nil, "no map in the answer"
	}
	rows, cols := int(m.GetNumRows()), int(m.GetNumCols())
	// Dimensions first: rows*cols is evaluated only once both are bounded,
	// so uint32-max dims can never overflow the product.
	why := ""
	switch {
	case rows < 1:
		why = fmt.Sprintf("rows %d < 1", rows)
	case rows > maxObsMapDim:
		why = fmt.Sprintf("rows %d > %d", rows, maxObsMapDim)
	case cols < 1:
		why = fmt.Sprintf("cols %d < 1", cols)
	case cols > maxObsMapDim:
		why = fmt.Sprintf("cols %d > %d", cols, maxObsMapDim)
	}
	if why != "" {
		return nil, why
	}
	// Exactly the declared grid. The old rule (rows*cols <= len(snr)) let a
	// response pad the file with every cell it delivered.
	if n := len(m.GetSnr()); n != rows*cols {
		return nil, fmt.Sprintf("%d cells, want rows*cols = %d", n, rows*cols)
	}
	snr := make([]float64, rows*cols)
	for i, v := range m.GetSnr() {
		// Finiteness is decided on the RAW cell: round() maps NaN/Inf to 0,
		// which would pass a hostile cell off as a clear one instead of
		// rejecting the map whole, like the history samples are skipped.
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Sprintf("non-finite cell %v", float64(v))
		}
		// CONTRACT.md: 0..1 per cell, -1 = no data. The range check runs on
		// the rounded value, because that is what gets published.
		c := round(float64(v), 2)
		if c < -1 || c > 1 {
			return nil, fmt.Sprintf("cell %v outside [-1, 1]", c)
		}
		snr[i] = c
	}
	return &obsMap{
		Rows:        rows,
		Cols:        cols,
		MaxThetaDeg: round(float64(m.GetMaxThetaDeg()), 1),
		Snr:         snr,
	}, ""
}

func pct(online, total float64) *float64 {
	if total <= 0 {
		return nil
	}
	return pf(online/total*100, 2)
}

func (d *daemon) availability() availStats {
	return availStats{
		TodayPct: pct(d.daily.OnlineS, d.daily.TotalS), TodayS: d.daily.TotalS,
		SessionPct: pct(d.sessionOnlineS, d.sessionS), SessionS: d.sessionS,
	}
}

func observationGap(now, last time.Time) bool {
	elapsed := now.Sub(last)
	wall := now.Round(0).Sub(last.Round(0))
	return elapsed < 0 || elapsed > maxBookedDt || wall < 0 || wall > maxBookedDt ||
		(wall-elapsed).Abs() > time.Second
}

func (d *daemon) checkObservationGap(now time.Time) {
	if !d.observedAt.IsZero() && observationGap(now, d.observedAt) {
		d.invalidateNetwork(observationLost)
	}
}

// The daily ledger has already rolled forward. Retain only this local
// day's share there; the session spans the entire observed interval.
func (d *daemon) bookAvailability(now time.Time, online bool) {
	if d.observedAt.IsZero() {
		return
	}
	dt := now.Sub(d.observedAt).Seconds()
	d.sessionS += dt
	if online {
		d.sessionOnlineS += dt
	}
	if d.daily.Date != now.Format(time.DateOnly) {
		return
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	today := min(dt, now.Sub(midnight).Seconds())
	d.daily.TotalS += today
	if online {
		d.daily.OnlineS += today
	}
}

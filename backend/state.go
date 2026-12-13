package main

import (
	"net"
	"time"

	"google.golang.org/grpc"

	api "starlinkd/gen/spacex_api/device/device"
	dish "starlinkd/gen/spacex_api/device/dish"
)

// Ring and cadence constants from CONTRACT.md.
const (
	ringSize        = 900 // history samples, 1s apart
	sampleIntervalS = 1
	rpcTimeout      = 3 * time.Second // per RPC; dish may vanish mid-tick

	// Client keepalive on the dish connection (dial): ping a transport
	// quiet for this long, reap it if the pong misses. 20 s exceeds the
	// slowest healthy cadence gap (10 s idle ticks), so pings fire only
	// when the session has genuinely gone quiet — e.g. ESTABLISHED at the
	// kernel level while its HTTP/2 layer silently stalls (observed
	// 2026-11-16: every RPC timed out on a socket whose TCP keepalives
	// were still ACKed) — and the forced re-dial lands on a live dish.
	keepalivePingInterval = 20 * time.Second
	keepalivePongTimeout  = 10 * time.Second

	// Link/panel dynamics (CONTRACT.md "Link state & marker").
	linkGraceWindow = 10 * time.Minute // hide delay once evidence stops
	probeWindow     = 30 * time.Second // fast-poll burst after a failure or route change
	panelLease      = 90 * time.Second // dashboard-open lease; QML heartbeats every 60s
	starlinkASN     = "AS14593"

	// A longer interval is a gap, not an observation.
	maxBookedDt = 30 * time.Second
	// Freshness cap for dish-reported outage announcements: announce starts
	// at most this old (covers the 60 s idle-skim gap plus slack); older
	// entries only advance the watermark.
	maxOutageAnnounceWindow = 122 * time.Second
	// Minimum seconds between dish-reported outage announcements: a hostile
	// endpoint rotating start timestamps must not fork notify-send per tick.
	outageReannounceS = 60
	// Notification budget: ONE token bucket for every notification emit
	// sends. The dish decides which transitions fire — 19 alert booleans can
	// flip per tick, and a good / fail / fail flap is an outage pair every
	// few ticks — so gates per source never add up to a bound. Starts full;
	// one token back per notifyRefill on the monotonic clock.
	notifyBurst  = 5
	notifyRefill = 10 * time.Second
	// Consecutive good ticks a NEW dish identity must be answered before
	// switchDish adopts it (first-ever sighting adopts immediately). A
	// strictly rotating hostile id then never switches.
	dishSwitchDebounceTicks = 2
	// Hard cap on retained dish partitions; beyond it the least-recently
	// active are evicted (bounds per-tick identity churn).
	maxDishPartitions = 64
)

// Failure-probe re-arms are bounded (postTick): a dish alternating good/fail
// would otherwise start a fresh 30 s fast-poll burst on every transition and
// keep the daemon at the 2 s cadence indefinitely (measured). Past the bound
// a transition does not re-arm until the oldest counted one has aged out of
// the window. Route changes are not counted.
const (
	probeArmMax    = 20
	probeArmWindow = time.Hour
)

// Array index order inside daemon.arrays.
const (
	aLat = iota
	aDown
	aUp
	aPow
	aDrop
	arrayCount
)

type config struct {
	target                string
	interval              time.Duration // poll cadence while the dashboard is open
	idleInterval          time.Duration // poll cadence while the dashboard is closed
	idleHistInterval      time.Duration // background history refresh while closed
	mapInterval           time.Duration
	geoInterval           time.Duration // egress lookup on the settled clock (on-network, or answered off-network)
	geoTransitionInterval time.Duration // egress lookup while classifying / dashboard just opened
	geoEndpoint           string        // egress lookup URL (-geo-url); the demo harness is its only user
	once                  bool
	verbose               bool
	dir                   string // state dir, ~/.local/state/starlinkd
	// Exit after this long without a control-socket command (0 = never).
	idleExit time.Duration
}

// ---- status.json ----

type dishInfo struct {
	ID        string `json:"id"`
	HW        string `json:"hw"`
	SW        string `json:"sw"`
	Dir       string `json:"dir,omitempty"` // partition being written, dishes/<dir>/ (see CONTRACT.md)
	BootCount int64  `json:"bootCount"`
	UptimeS   int64  `json:"uptimeS"`
	EthMbps   int64  `json:"ethMbps"`
}

type liveStats struct {
	LatencyMs float64 `json:"latencyMs"`
	DownMbps  float64 `json:"downMbps"`
	UpMbps    float64 `json:"upMbps"`
	// PowerW is published only when the dish meters power: absent when it
	// reports none, or 0 W throughout, and before the first history sample
	// (CONTRACT.md v6).
	PowerW *float64 `json:"powerW,omitempty"`
	// TypicalDownMbps is the last minute's typical ACTIVE downlink (idle
	// floor, fastest 10% trimmed) — null when too few active samples.
	TypicalDownMbps *float64 `json:"typicalDownMbps,omitempty"`
}

type lat5mStats struct {
	Samples int     `json:"samples"`
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	Mean    float64 `json:"mean"`
}

type drop15Stats struct {
	Samples      int     `json:"samples"`
	Ratio        float64 `json:"ratio"`
	TotalOutageS int64   `json:"totalOutageS"`
	Count15m     int64   `json:"count15m"`
}

type usageStats struct {
	Date             string  `json:"date"`
	Since            int64   `json:"since"`
	Through          int64   `json:"through"`            // cursor time, not the last status poll
	FrozenAt         int64   `json:"frozenAt,omitempty"` // last confirmation of an unchanged cursor
	ObservedS        int64   `json:"observedS"`
	AllTimeObservedS int64   `json:"allTimeObservedS"`
	ResetGuard       string  `json:"resetGuard,omitempty"`
	Valid            bool    `json:"valid"`
	DownGB           float64 `json:"downGB"`
	UpGB             float64 `json:"upGB"`
	AllTimeDownGB    float64 `json:"allTimeDownGB"`
	AllTimeUpGB      float64 `json:"allTimeUpGB"`
}

type availStats struct {
	TodayPct   *float64 `json:"todayPct"`
	SessionPct *float64 `json:"sessionPct"`
	TodayS     float64  `json:"todayS"`
	SessionS   float64  `json:"sessionS"`
}

type obsStats struct {
	Fraction        float64 `json:"fraction"`
	TimeObstructedS int64   `json:"timeObstructedS"`
	ValidS          int64   `json:"validS"`
}

type updateStats struct {
	State       string  `json:"state"`
	ProgressPct float64 `json:"progressPct"`
}

type gpsStats struct {
	Valid bool  `json:"valid"`
	Sats  int64 `json:"sats"`
}

// linkInfo is the off-network UI marker: QML hides the widget whenever
// onStarlink is false; consumers that predate this field never see it.
type linkInfo struct {
	OnStarlink bool   `json:"onStarlink"`
	Reason     string `json:"reason"`     // dish|egress|egress-other|grace
	Since      int64  `json:"since"`      // unix s of the last onStarlink flip
	LastDishOK int64  `json:"lastDishOK"` // unix s of the last successful dish RPC
}

// geoInfo is the egress lookup result (ifconfig.co/json): public IP plus an
// approximate exit location and the carrier the traffic leaves through.
type geoInfo struct {
	Ts         int64  `json:"ts"`
	IP         string `json:"ip,omitempty"`
	City       string `json:"city,omitempty"`
	Region     string `json:"region,omitempty"`
	Country    string `json:"country,omitempty"`
	ASN        string `json:"asn,omitempty"`
	Org        string `json:"org,omitempty"`
	IsStarlink bool   `json:"isStarlink"`
}

type statusFile struct {
	WatchID      string   `json:"watchId"`
	Pending      bool     `json:"pending"`
	HistRevision uint64   `json:"histRevision"`
	Outages      []outage `json:"outages"`

	Ts          int64       `json:"ts"`
	SampleTs    int64       `json:"sampleTs"`
	Ok          bool        `json:"ok"`
	Error       string      `json:"error"`
	Dish        dishInfo    `json:"dish"`
	State       string      `json:"state"`
	StateDetail string      `json:"stateDetail"`
	Live        *liveStats  `json:"live"`
	Lat5m       lat5mStats  `json:"lat5m"`
	Drop15m     drop15Stats `json:"drop15m"`
	Usage       usageStats  `json:"usage"`
	Avail       availStats  `json:"avail"`
	Obs         obsStats    `json:"obs"`
	Alerts      []alert     `json:"alerts"`
	Update      updateStats `json:"update"`
	Gps         gpsStats    `json:"gps"`
	Link        linkInfo    `json:"link"`
	Geo         *geoInfo    `json:"geo,omitempty"`
}

// ---- hist.json ----

type outage struct {
	Cause          string  `json:"cause"`
	Source         string  `json:"source"`
	Start          float64 `json:"start"`
	End            float64 `json:"end"`
	DurS           float64 `json:"durS"`
	Ongoing        bool    `json:"ongoing"`
	LeftNetwork    bool    `json:"leftNetwork"`
	DishSwitched   bool    `json:"dishSwitched"`
	SoftwareUpdate bool    `json:"softwareUpdate"`
	Reboot         bool    `json:"reboot"`
}

type obsMap struct {
	Rows        int       `json:"rows"`
	Cols        int       `json:"cols"`
	MaxThetaDeg float64   `json:"maxThetaDeg"`
	Snr         []float64 `json:"snr"` // row-major, -1 = no data
}

type histFile struct {
	WatchID      string `json:"watchId"`
	HistRevision uint64 `json:"histRevision"`

	Ts        int64      `json:"ts"`
	N         int        `json:"n"`
	IntervalS int        `json:"intervalS"`
	LatencyMs []*float64 `json:"latencyMs"` // null = dropped ping
	DownMbps  []*float64 `json:"downMbps"`
	UpMbps    []*float64 `json:"upMbps"`
	PowerW    []*float64 `json:"powerW"`
	DropRate  []*float64 `json:"dropRate"`
	Outages   []outage   `json:"outages"` // newest first, max 20
	Map       *obsMap    `json:"map"`
}

// ---- daily.json ----

type dailyAllTime struct {
	DownBytes int64      `json:"downBytes"`
	UpBytes   int64      `json:"upBytes"`
	ObservedS int64      `json:"observedS,omitempty"`
	Carry     usageCarry `json:"carry,omitzero"`
}

type dailyFile struct {
	Version     int             `json:"version,omitempty"`
	Since       int64           `json:"since,omitempty"`
	Cutoff      int64           `json:"cutoff,omitempty"` // exclusive watch boundary, independent of reset
	Checkpoint  usageCheckpoint `json:"checkpoint,omitzero"`
	Uncorrected *legacyUsage    `json:"uncorrected,omitempty"`
	ObservedS   int64           `json:"observedS,omitempty"`
	Carry       usageCarry      `json:"carry,omitzero"`
	Date        string          `json:"date"`
	DownBytes   int64           `json:"downBytes"`
	UpBytes     int64           `json:"upBytes"`
	OnlineS     float64         `json:"onlineS"`
	TotalS      float64         `json:"totalS"`
	Outages     int64           `json:"outages"`
	// LastSeen is the unix s of the last identity-verified good tick for
	// this dish (goodTick only — fail ticks never refresh it). It is the
	// retention-sweep evidence for "connected" (CONTRACT.md): file mtime
	// moves on every write, connected or not, so it cannot say this.
	LastSeen int64        `json:"lastSeen,omitempty"`
	AllTime  dailyAllTime `json:"allTime"`
}

// ---- events.jsonl ----

type event struct {
	Ts       int64   `json:"ts"`
	Type     string  `json:"type"`
	Cause    string  `json:"cause,omitempty"`
	DurS     int64   `json:"durS,omitempty"`
	ID       string  `json:"id,omitempty"`
	Label    string  `json:"label,omitempty"`
	Fraction float64 `json:"fraction,omitempty"`
	From     string  `json:"from,omitempty"`
	To       string  `json:"to,omitempty"`
}

// daemon carries all cross-tick state. Every field is touched only from the
// single tick loop, so there is no locking.
type daemon struct {
	cfg    config
	client api.DeviceClient

	arrays       [arrayCount][]*float64 // wire slots, unrounded, nil = no data
	sampled      bool                   // ever ingested a history response
	prevCur      uint64                 // history cursor of last ingest
	haveUptime   bool
	lastUptime   uint64
	lastHistBoot int32     // status boot count at the last history response
	baselineAt   time.Time // receipt of an ambiguous reset, until the first credible delta
	lastNewest   int       // slot of the newest consumed second
	lastPowerW   float64   // newest powerIn sample
	hasHist      bool

	daily          dailyFile
	dailyDirty     bool // failed write: retry this checkpoint before leaving its partition
	resetGuard     string
	resetCh        chan resetRequest
	sessionS       float64 // eligible elapsed seconds in this watch
	sessionOnlineS float64
	observedAt     time.Time

	prevState  string
	prevAlerts map[string]bool
	warm       bool // first good tick observed (no events/notifications)
	hyst       hyst

	// Dish-identity debounce: a new id must be answered on
	// dishSwitchDebounceTicks consecutive good ticks before switchDish runs
	// (hostile id rotation then creates no partitions).
	pendingID      string
	pendingIDTicks int
	// Unix s of the last dish-reported outage announcement (cooldown gate).
	lastOutageAnnounce int64

	openOutage         *outageTrack
	failed             int
	maxDishOutageStart int64 // Unix nanoseconds
	recent             recentOutages

	mapData *obsMap
	lastMap time.Time
	// lastMapWhy is the refusal reason last printed for the obstruction
	// map: a reason repeats only once it has changed, or a map has been
	// accepted again since (goodTick).
	lastMapWhy string
	lastHist   time.Time // last successful history ingest (drives idle cadence)

	// Notification token bucket (emit): starts full, refills on the
	// monotonic clock. Tick-loop-owned like everything else here.
	notifyTokens float64
	notifyAt     time.Time

	// Link state (backend/link.go). Consumers: only the tick loop.
	link                 linkInfo // onStarlink/reason/since/lastDishOK, published in status.json
	lastPositive         int64    // unix s of the last on-starlink evidence
	lastDishOK           bool     // outcome of the most recent GetStatus
	geo                  geoInfo  // last egress lookup; Ts=0 until the first call
	geoFetching          bool     // an egress lookup is in flight
	discardGeo           bool     // lookup started on an earlier route/target
	lastGeoLaunch        time.Time
	geoBump              bool  // dashboard (re)opened: refresh geo if older than transition interval
	lastGeoFailUnix      int64 // unix s of the last failed lookup; failure-backoff anchor (0 = none)
	geoCh                chan geoInfo
	lastRoute            string // default-route fingerprint, "" = no default route
	lastRouteKnown       bool
	routeChanged         bool      // fingerprint changed since the last geo launch
	lastRouteChangedUnix int64     // unix s of the last route change; gates egress outages
	probeUntil           time.Time // one-shot fast-poll burst end
	probeArms            []time.Time
	probeHeld            bool
	panelUntil           time.Time // dashboard-open lease end
	lastTickAt           time.Time // previous round's tick time, for elapsed dt
	lastTickOK           bool
	ctrlLn               net.Listener // panel control socket (optional)
	ctrlPath             string
	ctrlCh               chan string

	// Day history store (backend/day.go): per-minute aggregates over the
	// sample stream, tick-loop-owned like everything else here.
	day            dayAccum
	lastSampleWall time.Time // wall clock of the newest ingested sample

	// Per-dish state partition (backend/dish.go): dishID is the last
	// identity-verified device id, dishDir the state subdirectory holding
	// that dish's accumulated counters. Empty until the first good tick
	// (statDir falls back to the state root).
	dishID       string
	dishDir      string
	watchID      string
	histRevision uint64
	verified     bool // adopted identity answered on this route and target
	watchTarget  string

	// Runtime dish target. conn is the live gRPC connection (swapped by the
	// `set host` control command); client always wraps conn.
	conn       *grpc.ClientConn
	lastStatus *dish.DishGetStatusResponse // last good status, for dish info on failures
	lastObs    obsStats
	lastFile   *statusFile // printed by -once
	lastErr    string      // for rate-limited error logging

	// Idle exit (-idle-exit): the moment the daemon gives up on ever being
	// polled again. Zero while the flag is off; otherwise start + one period,
	// pushed out by every control-socket command (applyControl).
	idleExitAt time.Time
}

func newDaemon(cfg config, client api.DeviceClient) *daemon {
	d := &daemon{
		cfg:        cfg,
		client:     client,
		hyst:       newHyst(60, 300),
		lastTickAt: time.Now(),
		geoCh:      make(chan geoInfo, 1),
		ctrlCh:     make(chan string, 4),
		resetCh:    make(chan resetRequest, 1),
	}
	d.watchTarget = cfg.target
	d.day.minute = -1 // no open bucket until the first sample
	d.resetArrays()
	d.notifyTokens, d.notifyAt = notifyBurst, time.Now() // notification bucket starts full
	if cfg.idleExit > 0 {
		// One full period to hear the first heartbeat: a daemon started at
		// boot must not exit before the shell has had time to load.
		d.idleExitAt = time.Now().Add(cfg.idleExit)
	}
	return d
}

func (d *daemon) resetArrays() {
	for i := range d.arrays {
		d.arrays[i] = make([]*float64, ringSize)
	}
}

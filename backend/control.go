package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	api "starlinkd/gen/spacex_api/device/device"
	dish "starlinkd/gen/spacex_api/device/dish"
)

// runControl performs a one-shot stow/unstow/reboot, then exits.
// Exit 0 on success; nonzero + stderr message on failure.
func runControl(cmd string, args []string) int {
	fs := flag.NewFlagSet("starlinkd "+cmd, flag.ContinueOnError)
	target := fs.String("t", "", "dish gRPC target host:port (default: config.json target or 192.168.100.1:9200)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	t := *target
	if t == "" {
		// Same precedence as the daemon minus the (absent) flag: config then
		// default, so customized targets work for one-shot controls too.
		if dir, err := stateDir(); err == nil {
			if cfgT, ok := loadTargetConfig(dir); ok {
				t = cfgT
			}
		}
	}
	if t == "" {
		t = "192.168.100.1:9200"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := dial(t)
	if err != nil {
		fmt.Fprintf(os.Stderr, "starlinkd: dial %s: %v\n", t, err)
		return 1
	}
	defer conn.Close()

	var req api.Request
	switch cmd {
	case "stow":
		req.Request = &api.Request_DishStow{DishStow: &dish.DishStowRequest{Unstow: false}}
	case "unstow":
		req.Request = &api.Request_DishStow{DishStow: &dish.DishStowRequest{Unstow: true}}
	case "reboot":
		req.Request = &api.Request_Reboot{Reboot: &api.RebootRequest{}}
	}

	if _, err := api.NewDeviceClient(conn).Handle(ctx, &req); err != nil {
		// The panel shows this line verbatim as the control's result, so the
		// dish's status text gets the same boundary here as in status.json.
		fmt.Fprintf(os.Stderr, "starlinkd: %s failed: %s\n", cmd, rpcErr(err))
		return 1
	}
	return 0
}

// ---- runtime dish target ----
//
// The target resolves as: explicit -t flag > config.json (written by
// `starlinkd set host`) > built-in default. The default stays the dish's
// link-local address; there is deliberately NO hostname fallback — DNS is
// untrustworthy on VPNs and foreign networks, and a silent fallback could
// aim dish gRPC at whatever answers a name.

const configName = "config.json"

// daemonConfig is the persisted daemon configuration: the dish gRPC target
// plus the last-seen dish identity (so a restart preloads the right per-dish
// state partition even before that dish answers — CONTRACT.md v4).
type daemonConfig struct {
	Target   string `json:"target"`
	LastDish string `json:"lastDish,omitempty"`
}

// normalizeTarget validates a host[:port] target and appends the default
// port when omitted. Rejects empties, whitespace, control characters, and
// bad ports; caps length at the DNS limit.
func normalizeTarget(t string) (string, error) {
	t = strings.TrimSpace(t)
	if t == "" {
		return "", fmt.Errorf("empty target")
	}
	if len(t) > 253 {
		return "", fmt.Errorf("target too long (%d)", len(t))
	}
	for _, r := range t {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("/@?#%\\", r) {
			return "", fmt.Errorf("invalid character in target")
		}
	}
	host, port := t, "9200"
	if i := strings.LastIndex(t, ":"); i >= 0 {
		host, port = t[:i], t[i+1:]
		if host == "" {
			return "", fmt.Errorf("missing host before ':'")
		}
	}
	// A bare IPv6 literal ("::1") would split into garbage host/port —
	// require bracketed form, matching the widget-side validation.
	if strings.Contains(host, ":") && !(strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]")) {
		return "", fmt.Errorf("bare IPv6 needs brackets: %q", host)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("bad port %q", port)
	}
	return host + ":" + port, nil
}

// loadTargetConfig reads the persisted target; missing/corrupt yields none.
func loadTargetConfig(dir string) (string, bool) {
	dc, ok := loadDaemonConfig(dir)
	if !ok {
		return "", false
	}
	t, err := normalizeTarget(dc.Target)
	if err != nil {
		return "", false
	}
	return t, true
}

// maxConfigBytes caps the config.json the daemon will load. A target is at
// most 253 bytes and a dish id 64 runes, so anything larger was not written
// by this daemon and reads as absent, exactly like a corrupt one.
const maxConfigBytes = 4 << 10

// loadDaemonConfig reads the full persisted configuration; missing, corrupt
// or oversize reads as absent.
func loadDaemonConfig(dir string) (daemonConfig, bool) {
	b, err := readCapped(filepath.Join(dir, configName), maxConfigBytes)
	if err != nil {
		return daemonConfig{}, false
	}
	var dc daemonConfig
	if err := json.Unmarshal(b, &dc); err != nil {
		return daemonConfig{}, false
	}
	return dc, true
}

// writeTargetConfig persists the target, preserving any recorded dish
// identity (atomic) so the next daemon start picks both up even when the
// write happens while no daemon is running.
func writeTargetConfig(dir, target string) error {
	dc, _ := loadDaemonConfig(dir)
	dc.Target = target
	return writeDaemonConfig(dir, dc)
}

// writeDaemonConfig persists the full configuration (atomic).
func writeDaemonConfig(dir string, dc daemonConfig) error {
	b, err := marshalCompact(dc)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, configName), b)
}

// setTarget switches the live daemon to a new dish target: validate, persist,
// swap the connection. Runs only from the tick loop (applyControl), so the
// swap is race-free with in-flight RPCs — fetches use d.client per call.
func (d *daemon) setTarget(target string) error {
	t, err := normalizeTarget(target)
	if err != nil {
		return err
	}
	if t == d.cfg.target {
		return nil
	}
	nc, err := dial(t)
	if err != nil {
		return err
	}
	old := d.conn
	d.conn = nc
	d.client = api.NewDeviceClient(nc)
	d.resetGuard = "" // require a new identity-verified tick at this target
	d.cfg.target = t
	if err := writeDaemonConfig(d.cfg.dir, daemonConfig{Target: t, LastDish: d.dishID}); err != nil {
		d.vlog("write %s: %v", configName, err)
	}
	if old != nil {
		old.Close()
	}
	d.vlog("target: %s", t)
	return nil
}

// ---- panel control socket ----
//
// The dashboard tells starlinkd "open" (immediate refresh + fast-poll lease)
// and "close" (return to idle cadence) over a tiny line protocol on a Unix
// socket in $XDG_RUNTIME_DIR — tmpfs, 0600, no new dependencies. The QML
// panel heartbeats "open" every 60 s; the panelLease covers a crashed shell.
// CONTRACT.md "Panel control socket".

const ctrlSocketName = "starlinkd.sock"

// controlAcceptRetry is the accept loop's pause after a transient Accept
// failure, before it tries again.
const controlAcceptRetry = 100 * time.Millisecond

func controlSocketPath() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, ctrlSocketName)
	}
	if dir, err := stateDir(); err == nil {
		return filepath.Join(dir, ctrlSocketName)
	}
	return ""
}

// startControl listens for panel open/close commands; on error the daemon
// still runs, just without fast wake-ups.
func (d *daemon) startControl() error {
	path := controlSocketPath()
	if path == "" {
		return errors.New("control socket: no usable path")
	}
	if len(path) >= 104 {
		return fmt.Errorf("control socket: path too long (%d)", len(path))
	}
	// Never steal a live daemon's socket: if something is already answering
	// there, let it keep the panel channel (manual double-starts happen).
	if fi, err := os.Stat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		if c, derr := net.DialTimeout("unix", path, 300*time.Millisecond); derr == nil {
			c.Close()
			return errors.New("control socket: another daemon is listening")
		}
	}
	os.Remove(path) // stale socket from a previous run
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		d.vlog("control chmod: %v", err)
	}
	d.ctrlLn, d.ctrlPath = ln, path

	go func() {
		// Accept failures are logged once per distinct message for the life
		// of the process: a daemon that is fd-starved flaps between one
		// successful accept and the next failure, and logging per episode
		// would flood the journal instead.
		last := ""
		for {
			c, err := ln.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return // listener closed at process exit
				}
				// Any other failure is treated as transient: a burst that hits
				// the descriptor limit (EMFILE/ENFILE) or an aborted client
				// must not disable panel control for the life of the process.
				if msg := err.Error(); msg != last {
					d.vlog("control accept: %v (retrying)", err)
					last = msg
				}
				time.Sleep(controlAcceptRetry)
				continue
			}
			go serveControlConn(c, d.ctrlCh, d.resetCh)
		}
	}()
	d.vlog("control socket: %s", path)
	return nil
}

const (
	resetTTL       = 5 * time.Second
	resetCommitted = "committed\n"
)

type resetRequest struct {
	guard   string
	expires time.Time
	result  chan bool
}

func newResetGuard() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func validResetGuard(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Runs only in the tick loop. Refuse to jump a queued target change, or
// to act on a status that has gone stale while waiting (including suspend).
func (d *daemon) resetUsage(req resetRequest, now time.Time) bool {
	sf := d.lastFile
	if !now.Before(req.expires) || !now.Round(0).Before(req.expires.Round(0)) || len(d.ctrlCh) != 0 ||
		d.pendingID != "" || d.failed != 0 || d.dailyDirty || d.dishID == "" ||
		req.guard == "" || req.guard != d.resetGuard || sf == nil || !sf.Ok || !sf.Usage.Valid ||
		sf.Dish.ID != d.dishID || sf.Usage.ResetGuard != req.guard || sf.Usage.Date != d.daily.Date ||
		d.daily.Date != now.Format(time.DateOnly) || sf.Ts > now.Unix() || now.Unix()-sf.Ts > 30 {
		return false
	}
	next := d.daily
	next.AllTime = dailyAllTime{}
	next.Since = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	err := d.saveDaily(next, true)
	if err != nil && !errors.Is(err, errAfterRename) {
		d.vlog("reset usage: %v", err)
		return false
	}
	d.daily, d.resetGuard = next, newResetGuard()
	sf.Usage = d.buildUsage()
	sf.Usage.ResetGuard = d.resetGuard
	// Refresh only the usage block. The status and history ages must stand.
	return d.writeShared("status.json", sf) && err == nil
}

func serveControlConn(c net.Conn, ch chan<- string, resets chan<- resetRequest) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	// 512 covers every legal command ('set host ' + a 253-byte-cap target
	// plus appended :9200). A command is only what a newline terminates
	// inside that buffer, however many writes it arrives in: a stream read
	// can split it, and a peer that closes without the newline — or fills
	// the buffer without one — is rejected rather than have its prefix acted
	// on ("set host 1." normalizes to a different, valid target).
	b := make([]byte, 512)
	var n int
	for n < len(b) {
		k, err := c.Read(b[n:])
		n += k
		if err != nil || bytes.IndexByte(b[:n], '\n') >= 0 {
			break
		}
	}
	end := bytes.IndexByte(b[:n], '\n')
	if end < 0 {
		_, _ = io.WriteString(c, "bad\n")
		return
	}
	cmd := strings.TrimSpace(string(b[:end]))
	forward := ""
	switch {
	case strings.HasPrefix(cmd, "reset-usage "):
		guard := strings.TrimPrefix(cmd, "reset-usage ")
		if !validResetGuard(guard) {
			_, _ = io.WriteString(c, "bad\n")
			return
		}
		req := resetRequest{guard, time.Now().Add(resetTTL), make(chan bool, 1)}
		c.SetDeadline(req.expires.Add(time.Second))
		reply := "busy\n"
		select {
		case resets <- req:
			reply = "rejected\n"
			select {
			case ok := <-req.result:
				if ok {
					reply = resetCommitted
				}
			case <-time.After(time.Until(req.expires)):
			}
		default:
		}
		_, _ = io.WriteString(c, reply)
		return
	case cmd == "open" || cmd == "close" || cmd == "alive":
		// `alive` is the widget's liveness heartbeat: same validation, same
		// queue, same reply as the panel commands.
		forward = cmd
	case strings.HasPrefix(cmd, "set host "):
		if _, err := normalizeTarget(strings.TrimPrefix(cmd, "set host ")); err != nil {
			_, _ = io.WriteString(c, "bad\n")
			return
		}
		forward = cmd
	}
	if forward != "" {
		// "ok" promises the tick loop will see the command, so it may only
		// follow an enqueue that actually happened. A full channel means the
		// command is dropped, and the caller has to hear that instead.
		reply := "busy\n"
		select {
		case ch <- forward:
			reply = "ok\n"
		default:
		}
		_, _ = io.WriteString(c, reply)
		return
	}
	_, _ = io.WriteString(c, "bad\n")
}

// runPanel is the client side of the control socket: `starlinkd panel
// open|close|alive`. Nonzero exit when the daemon is not listening (the QML
// caller ignores errors for open/close; the dashboard still works at idle
// cadence).
//
// `alive` is the widget's liveness heartbeat and, unlike open/close, waits
// for the reply: exit 0 only on the daemon's "ok", so the widget can tell
// "nobody is listening" from "heard". It is a panel mode on purpose. A
// top-level verb of its own would not be fail-safe: on a binary older than
// this one an unknown top-level verb is ignored and starts a full daemon
// beside the real one, whereas `panel` has existed since v1.1 and exits 2
// with its usage line on any mode it does not know — new QML against an old
// binary starts nothing.
func runPanel(args []string) int {
	reset := len(args) == 2 && args[0] == "reset-usage" && validResetGuard(args[1])
	if !reset && (len(args) != 1 || (args[0] != "open" && args[0] != "close" && args[0] != "alive")) {
		fmt.Fprintln(os.Stderr, "usage: starlinkd panel open|close|alive|reset-usage <guard>")
		return 2
	}
	path := controlSocketPath()
	if path == "" {
		fmt.Fprintln(osStderr, "starlinkd: control socket: no usable path")
		return 1
	}
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		fmt.Fprintf(osStderr, "starlinkd: control socket: %v\n", err)
		return 1
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, strings.Join(args, " ")+"\n"); err != nil {
		fmt.Fprintf(osStderr, "starlinkd: control socket: %v\n", err)
		return 1
	}
	if reset {
		c.SetReadDeadline(time.Now().Add(resetTTL + time.Second))
		reply, err := io.ReadAll(io.LimitReader(c, 32))
		if err != nil || string(reply) != resetCommitted {
			fmt.Fprintln(osStderr, "starlinkd: reset not confirmed; refresh usage")
			return 1
		}
		return 0
	}
	if args[0] != "alive" {
		return 0
	}
	reply := make([]byte, 16)
	n, err := c.Read(reply)
	if got := strings.TrimSpace(string(reply[:n])); err != nil || !strings.HasPrefix(got, "ok") {
		fmt.Fprintf(osStderr, "starlinkd: control socket: not acknowledged (%q)\n", got)
		return 1
	}
	return 0
}

// runSetHost is the client side of `starlinkd set host <host[:port]>`.
// Prefers the live daemon's control socket (validates, persists, swaps the
// connection); with no daemon listening, persists config.json directly so
// the next start picks the target up.
func runSetHost(args []string) int {
	if len(args) != 2 || args[0] != "host" {
		fmt.Fprintln(os.Stderr, "usage: starlinkd set host <host[:port]>")
		return 2
	}
	t, err := normalizeTarget(args[1])
	if err != nil {
		fmt.Fprintf(osStderr, "starlinkd: %v\n", err)
		return 2
	}
	if path := controlSocketPath(); path != "" {
		c, derr := net.DialTimeout("unix", path, 2*time.Second)
		if derr == nil {
			c.SetDeadline(time.Now().Add(2 * time.Second))
			_, werr := io.WriteString(c, "set host "+t+"\n")
			b := make([]byte, 8)
			n, rerr := c.Read(b)
			c.Close()
			if werr == nil && rerr == nil && strings.TrimSpace(string(b[:n])) == "ok" {
				return 0
			}
			fmt.Fprintln(osStderr, "starlinkd: set host rejected")
			return 1
		}
		// No daemon listening: persist for the next start.
	}
	dir, err := stateDir()
	if err != nil {
		fmt.Fprintf(osStderr, "starlinkd: state dir: %v\n", err)
		return 1
	}
	lock, err := lockState(dir)
	if err != nil {
		fmt.Fprintf(osStderr, "starlinkd: %v\n", err)
		return 1
	}
	defer lock.Close()
	if err := writeTargetConfig(dir, t); err != nil {
		fmt.Fprintf(osStderr, "starlinkd: %v\n", err)
		return 1
	}
	fmt.Println("starlinkd: dish target set to " + t + " (used at next daemon start)")
	return 0
}

// panelActive reports whether the dashboard-open lease is live (lease also
// covers the one-shot probe burst; nextDelay distinguishes them).
func (d *daemon) panelActive(now time.Time) bool {
	return now.Before(d.panelUntil)
}

// touchIdle pushes the idle-exit deadline one period past now. Without
// -idle-exit it does nothing.
func (d *daemon) touchIdle(now time.Time) {
	if d.cfg.idleExit > 0 {
		d.idleExitAt = now.Add(d.cfg.idleExit)
	}
}

// closeControl stops the panel listener and removes its socket for a clean
// exit (the next start would remove a stale one anyway). Failures are ignored.
func (d *daemon) closeControl() {
	if d.ctrlLn != nil {
		d.ctrlLn.Close()
		os.Remove(d.ctrlPath)
	}
}

// applyControl handles one control-socket command ("open"/"close"/"alive"/
// "set host …"). Each one is also a liveness signal: under -idle-exit it
// pushes the idle deadline out by a full period.
func (d *daemon) applyControl(cmd string, now time.Time) {
	d.touchIdle(now)
	switch {
	case cmd == "open":
		d.panelUntil = now.Add(panelLease)
		d.geoBump = true // fresh egress answer when the dashboard wants it
		d.vlog("panel open: lease %s", panelLease)
	case cmd == "close":
		d.panelUntil = time.Time{}
		d.vlog("panel close")
	case cmd == "alive":
		// The heartbeat carries no state of its own; the refreshed deadline
		// above is all it does.
	case strings.HasPrefix(cmd, "set host "):
		if err := d.setTarget(strings.TrimPrefix(cmd, "set host ")); err != nil {
			d.vlog("set host: %v", err)
		}
	}
}

// nextDelay is the wait until the next background tick: the fast cadence
// while the lease or a probe burst is live, idle otherwise.
func (d *daemon) nextDelay() time.Duration {
	now := time.Now()
	if d.panelActive(now) || now.Before(d.probeUntil) {
		return d.cfg.interval
	}
	return d.cfg.idleInterval
}

// nextWake is how long the main loop may sleep: until the next tick, or only
// until the idle deadline when that comes first — a daemon nobody polls any
// more must not oversleep its own exit.
func (d *daemon) nextWake() time.Duration {
	delay := d.nextDelay()
	if d.cfg.idleExit > 0 {
		if until := time.Until(d.idleExitAt); until < delay {
			delay = until
		}
	}
	return max(delay, 0)
}

// idleExpired reports that the -idle-exit deadline has passed with no
// control-socket command since.
func (d *daemon) idleExpired(now time.Time) bool {
	return d.cfg.idleExit > 0 && !now.Before(d.idleExitAt)
}

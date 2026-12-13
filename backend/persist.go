package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	maxEventBytes     = 512 << 10 // rotate events.jsonl beyond this
	maxReadEventBytes = 600000    // read-events ceiling, matching Model.js MAX_EVENTS_CHARS
)

func stateDir() (string, error) {
	// STARLINKD_STATE_DIR pins the whole state directory, ahead of
	// XDG_STATE_HOME/HOME: the demo harness runs against a sandbox, and the
	// widget can hand its one-shot CLI calls the directory it actually
	// reads. Absolute only — a relative value is a misconfiguration and
	// must fail loudly here, never fall back to the real state directory.
	if dir := os.Getenv("STARLINKD_STATE_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("STARLINKD_STATE_DIR %q is not an absolute path", dir)
		}
		// The directory is the user's choice, so its mode is too. MkdirAll
		// gives 0700 only to directories it creates; an existing one is
		// returned as it is and never chmod'ed — it may be one other people
		// or tools rely on, and Chmod would follow a symlink to do it. The
		// content is protected regardless: every state file is written 0600
		// by atomicWrite, and the event log is tightened through its own
		// descriptor. (The default path below is tightened on purpose.)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		return dir, nil
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(base, "starlinkd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// MkdirAll leaves pre-upgrade permissions unchanged. Tighten the root
	// boundary without recursively rewriting historical files.
	return dir, os.Chmod(dir, 0o700)
}

// stateLinkName is the runtime-dir symlink naming the daemon's state dir for
// consumers that cannot ask the daemon (CONTRACT.md "State directory").
const stateLinkName = "starlinkd"

// errRuntimeDirUntrusted marks a publish that was skipped on purpose: the
// runtime dir is missing, not this user's, or writable by others. Nothing
// failed — the consumers fall back to the env resolution — so the caller
// logs it quietly instead of reporting a fault.
var errRuntimeDirUntrusted = errors.New("runtime dir missing, not owned by this user, or writable by group/others")

// checkRuntimeDir reports errRuntimeDirUntrusted unless dir is a directory
// owned by this user that group and others cannot write — the XDG runtime
// dir's own preconditions. A dir other accounts can write would let one of
// them plant the link (or a non-symlink occupant) and aim the widget at a
// state dir of their choosing.
func checkRuntimeDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("%w: %s: %v", errRuntimeDirUntrusted, dir, err)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s is not owned by uid %d", errRuntimeDirUntrusted, dir, os.Getuid())
	}
	if mode := fi.Mode().Perm(); mode&0o022 != 0 {
		return fmt.Errorf("%w: %s has mode %o", errRuntimeDirUntrusted, dir, mode)
	}
	return nil
}

// publishStateDir points $XDG_RUNTIME_DIR/starlinkd at the daemon's state
// dir. The daemon honors XDG_STATE_HOME; the QML consumers see only the
// shell's environment, so a user service configured with a different state
// directory would keep updating files the UI never reads. The new link is
// created under a temp name beside the target and renamed over the old one:
// consumers never see it missing or half-made.
//
// An unset XDG_RUNTIME_DIR is a no-op — nowhere to publish, and the consumers
// fall back to the same env resolution the daemon uses. So is a runtime dir
// that is not this user's alone (checkRuntimeDir). The one thing never done
// here is removing or replacing a non-symlink occupant of the path (a real
// directory or file): it is the user's, so it is reported and left alone.
// Errors are the caller's to log, never fatal.
func publishStateDir(dir string) error {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		return nil
	}
	if err := checkRuntimeDir(runtime); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	link := filepath.Join(runtime, stateLinkName)
	if fi, err := os.Lstat(link); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%s exists and is not a symlink; left alone", link)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	// The Lstat/Rename pair is not atomic; the runtime dir is the user's own
	// (0700), so only the user's processes could race it. The temp name is
	// ours by pattern — a stale one means a killed predecessor with this pid.
	tmp := filepath.Join(runtime, fmt.Sprintf(".%s.%d.tmp", stateLinkName, os.Getpid()))
	os.Remove(tmp)
	if err := os.Symlink(abs, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// chmodTemp and writeTemp are the two steps of atomicWrite that fail only
// when the filesystem does: tightening the fresh temp file to 0600, and
// writing the data. A plain user cannot provoke either on a file they have
// just created, so they are variables — a test makes one fail to see that
// the error is returned, never swallowed (TestAtomicWriteFailureKeepsOldFile).
var (
	chmodTemp = func(f *os.File) error { return f.Chmod(0o600) }
	writeTemp = func(f *os.File, data []byte) error {
		_, err := f.Write(data)
		return err
	}
)

// atomicWrite writes via tmp+rename so consumers never see partial files.
// The temp file is created fresh under a unique name in the destination
// directory (0600 by construction), so nothing planted at a predictable name
// is ever opened or followed; it is renamed into place, and removed whenever
// any step fails. A failed step is returned to the caller and leaves the
// previous file untouched: only a temp file that was written whole is ever
// renamed over it. The name is "<base>.tmp-<random>", which the day-file
// pruning pattern (day-YYYYMMDD.json, exact length) cannot match.
// Mode 0600: state files carry the machine's public IP and location metadata.
func atomicWrite(path string, data []byte) error {
	return replaceFile(path, data, false)
}

// A reset or migration needs the data and the directory entry on disk
// before success. A failure after rename is distinct: readers already see
// the replacement, so never write the old in-memory ledger back over it.
var errAfterRename = errors.New("replacement visible but directory sync failed")

func replaceFile(path string, data []byte, durable bool) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, base+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	// Plain assignments on purpose: an `if err := …` here scopes its own
	// err, and a failed step then never reaches the checks below — the
	// empty or partial temp was renamed over the good file, as success.
	err = chmodTemp(f)
	if err == nil {
		err = writeTemp(f, data)
	}
	if err == nil && durable {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	} else if durable {
		parent, e := os.Open(dir)
		if e == nil {
			e = parent.Sync()
			parent.Close()
		}
		if e != nil {
			return fmt.Errorf("%w: %v", errAfterRename, e)
		}
	}
	return err
}

// marshalCompact serializes v; a marshal failure is returned, never
// converted into a valid-but-empty document — a hostile value must not
// replace previously written state files.
func marshalCompact(v any) ([]byte, error) {
	return json.Marshal(v)
}

// persist writes the contract files for one tick. Write failures are
// logged, never fatal. hf == nil skips hist.json: idle ticks and failure
// ticks carry no new history data (CONTRACT.md "hist.json — cadence").
// status/hist describe the current dish for the UI (state root); daily.json
// is dish-derived and lands in the dish's partition (CONTRACT.md v4). A
// marshal failure skips the write (last-good-wins — a hostile value never
// replaces a good file with an empty one).
func (d *daemon) persist(now time.Time, sf *statusFile, hf *histFile) {
	if !sf.Pending && d.daily.Version == dailyVersion && d.pendingID == "" {
		d.dailyDirty = true
		d.flushDaily()
	}
	if sf.Pending || d.dailyDirty || d.pendingID != "" || d.daily.Date != now.Format(time.DateOnly) || sf.Dish.ID != d.dishID {
		sf.Usage = usageStats{}
	}
	if !sf.Ok || !sf.Usage.Valid || d.failed != 0 || d.dishID == "" {
		d.resetGuard = ""
	} else if d.resetGuard == "" {
		d.resetGuard = newResetGuard()
	}
	sf.Usage.ResetGuard = d.resetGuard
	if !sf.Pending {
		d.persistDay(now, d.cfg.once)
		d.saveOutages()
		// Only advertise a revision after the history rename succeeds.
		// Never reuse it, even if the following status write fails.
		if hf != nil {
			hf.WatchID, hf.HistRevision = d.watchID, d.histRevision+1
			if d.writeShared("hist.json", hf) {
				d.histRevision = hf.HistRevision
			}
		}
		sf.WatchID, sf.HistRevision = d.watchID, d.histRevision
	}
	d.writeShared("status.json", sf)
	d.lastFile = sf
}

func (d *daemon) writeShared(name string, v any) bool {
	b, err := marshalCompact(v)
	if err == nil {
		err = atomicWrite(filepath.Join(d.cfg.dir, name), b)
	}
	if err != nil {
		d.vlog("write %s: %v", name, err)
	}
	return err == nil
}

func (d *daemon) saveDaily(df dailyFile, durable bool) error {
	if d.dishDir == "" || df.Version != dailyVersion {
		return errors.New("no writable dish ledger")
	}
	if !d.ensureStatDir() {
		return errors.New("unsafe dish partition")
	}
	b, err := marshalCompact(df)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(d.dishDir, "daily.json"), b, durable)
}

// A transient failure leaves one complete in-memory checkpoint to retry,
// including the counter that prevents rebooking an already applied batch.
func (d *daemon) flushDaily() bool {
	if d.dailyDirty {
		if err := d.saveDaily(d.daily, false); err != nil {
			d.vlog("daily.json: %v", err)
			return false
		}
		d.dailyDirty = false
	}
	return true
}

// ensureStatDir creates the current dish's partition directory when missing
// — and tightens it then, once, the way a switch does. An existing directory
// is left alone: this runs on every tick.
func (d *daemon) ensureStatDir() bool {
	if d.dishDir == "" {
		return true
	}
	if ownedDirectory(filepath.Join(d.cfg.dir, dishesDirName)) && ownedDirectory(d.dishDir) {
		return true
	}
	return d.preparePartition(d.dishID, true)
}

// maxDailyBytes caps the daily.json the daemon will load. The one it writes
// is a few hundred bytes; anything larger was not written by this daemon.
const maxDailyBytes = 16 << 10

// readCapped reads a state file the daemon is about to LOAD and refuses more
// than max bytes. Every writer here is bounded, so a larger file is not one
// this daemon wrote: it is reported as an error, and the caller treats it
// exactly like any other unreadable file.
func readCapped(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", filepath.Base(path))
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s: larger than %d bytes", filepath.Base(path), max)
	}
	return b, nil
}

// Never interpret a partial document or a future schema as an empty or
// unversioned ledger. A blocked load leaves Version zero: neither ordinary
// ticks nor a manual reset can then overwrite the original.
func decodeDaily(b []byte) (dailyFile, error) {
	var df dailyFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&df); err != nil {
		return dailyFile{}, err
	}
	var fields struct {
		Version            json.RawMessage
		DownBytes, UpBytes *int64
		AllTime            struct{ DownBytes, UpBytes *int64 }
	}
	a := df.AllTime
	if err := json.Unmarshal(b, &fields); err != nil || fields.DownBytes == nil || fields.UpBytes == nil ||
		fields.AllTime.DownBytes == nil || fields.AllTime.UpBytes == nil ||
		df.DownBytes < 0 || df.UpBytes < 0 || a.DownBytes < 0 || a.UpBytes < 0 ||
		df.DownBytes >= math.MaxInt64-a.DownBytes || df.UpBytes >= math.MaxInt64-a.UpBytes ||
		df.ObservedS < 0 || a.ObservedS < 0 || df.ObservedS >= math.MaxInt64-a.ObservedS ||
		!df.Carry.valid() || !a.Carry.valid() {
		return dailyFile{}, errors.New("invalid daily counters")
	}
	if _, err := time.Parse(time.DateOnly, df.Date); err != nil {
		return dailyFile{}, err
	}
	if fields.Version == nil && df.Uncorrected == nil && df.Since == 0 && df.Cutoff == 0 &&
		df.Checkpoint == (usageCheckpoint{}) && df.ObservedS == 0 && a.ObservedS == 0 {
		return df, nil
	}
	if df.Version != dailyVersion || df.Since <= 0 || df.Cutoff <= 0 || df.Checkpoint.Ts < 0 ||
		df.Checkpoint.SkipThrough > df.Checkpoint.Counter || df.Checkpoint.FrozenAt < 0 ||
		(df.Checkpoint.Ts == 0 && df.Checkpoint.Counter != 0) {
		return dailyFile{}, errors.New("unknown or incomplete daily schema")
	}
	return df, nil
}

// Migrate only this retained dish, before any roll. Keep the old bytes and
// their original date together in the very replacement that excludes them.
func (d *daemon) loadDaily(now time.Time, switched bool) {
	d.daily, d.dailyDirty, d.resetGuard = dailyFile{}, false, ""
	if d.dishDir == "" {
		return // the pre-partition root could contain a mixture of dishes
	}
	path := filepath.Join(d.dishDir, "daily.json")
	b, err := readCapped(path, maxDailyBytes)
	var df dailyFile
	switch {
	case os.IsNotExist(err):
		df = dailyFile{Version: dailyVersion, Since: now.Unix(), Cutoff: now.Unix()}
	case err != nil:
		d.vlog("daily.json: %v (usage disabled)", err)
		return
	default:
		fi, statErr := os.Lstat(path)
		if statErr != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o200 == 0 ||
			int(fi.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
			d.vlog("daily.json: unsafe or read-only (usage disabled)")
			return
		}
		df, err = decodeDaily(b)
		if err != nil {
			d.vlog("daily.json: %v (usage disabled)", err)
			return
		}
		if df.LastSeen == 0 {
			df.LastSeen = fi.ModTime().Unix()
		}
		if df.Version == 0 {
			df.Uncorrected = &legacyUsage{df.Date, df.DownBytes, df.UpBytes, df.AllTime}
			df.DownBytes, df.UpBytes, df.AllTime = 0, 0, dailyAllTime{}
			df.Version, df.Since, df.Cutoff = dailyVersion, now.Unix(), now.Unix()
			if err := d.saveDaily(df, true); err != nil {
				d.vlog("daily.json: migration failed: %v (usage disabled)", err)
				return
			}
		}
	}
	if switched || df.Checkpoint.Ts == 0 {
		df.Cutoff = max(now.Unix(), df.Cutoff)
		df.Checkpoint = usageCheckpoint{}
	}
	d.daily = df
	d.rollDaily(now)
}

// appendEvent appends one JSONL event, rotating to events.old.jsonl first
// when the file exceeds 512KB. The log is opened with O_NOFOLLOW and only
// ever touched through that descriptor: a symlink planted at events.jsonl
// is refused with an error instead of followed.
func appendEvent(dir string, ev event) error {
	p := filepath.Join(dir, "events.jsonl")
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	f, err := openEventLog(p)
	if err != nil {
		return err
	}
	// An oversize log rotates. It is tightened through the descriptor
	// first, so a legacy mode never survives into the rotated file.
	if fi, serr := f.Stat(); serr == nil && fi.Size() > maxEventBytes {
		cerr := f.Chmod(0o600)
		f.Close()
		if cerr != nil {
			return cerr
		}
		if err := os.Rename(p, filepath.Join(dir, "events.old.jsonl")); err != nil {
			return fmt.Errorf("rotate: %w", err)
		}
		if f, err = openEventLog(p); err != nil {
			return err
		}
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// openEventLog opens the event log for appending, creating it 0600. A
// symlink at that path is never followed: O_NOFOLLOW makes the open fail.
func openEventLog(p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.EEXIST) {
		return nil, fmt.Errorf("%s is a symlink: refusing to append through it", p)
	}
	return f, err
}

// resolveStateDirReadOnly resolves the state directory without creating it or
// changing its permissions (preserving 217a30d's rule for STARLINKD_STATE_DIR).
func resolveStateDirReadOnly() (string, error) {
	if dir := os.Getenv("STARLINKD_STATE_DIR"); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", fmt.Errorf("STARLINKD_STATE_DIR %q is not an absolute path", dir)
		}
		return filepath.Clean(dir), nil
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Clean(filepath.Join(base, "starlinkd")), nil
}

// openDirNoFollowOwned opens dir read-only without following a final symlink
// and verifies via fstat that it is a directory owned by the current UID.
// Missing directories return (-1, false, nil).
func openDirNoFollowOwned(dir string) (int, bool, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return -1, false, nil
		}
		return -1, false, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return -1, false, err
	}
	if (st.Mode&syscall.S_IFMT) != syscall.S_IFDIR || int(st.Uid) != os.Getuid() {
		syscall.Close(fd)
		return -1, false, fmt.Errorf("%s is not a directory owned by uid %d", dir, os.Getuid())
	}
	return fd, true, nil
}

// resolveTrustedRuntimeStateLink resolves $XDG_RUNTIME_DIR/starlinkd only when
// XDG_RUNTIME_DIR itself is a private directory owned by this user and the
// link is a symlink owned by this user pointing to an absolute path.
func resolveTrustedRuntimeStateLink(runtimeDir string) (string, error) {
	rtfd, ok, err := openDirNoFollowOwned(runtimeDir)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%s does not exist", runtimeDir)
	}
	var st syscall.Stat_t
	err = syscall.Fstat(rtfd, &st)
	syscall.Close(rtfd)
	if err != nil {
		return "", err
	}
	if st.Mode&0o022 != 0 {
		return "", fmt.Errorf("%s is writable by group/others (mode %o)", runtimeDir, st.Mode&0o777)
	}
	link := filepath.Join(runtimeDir, stateLinkName)
	fi, err := os.Lstat(link)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return "", fmt.Errorf("%s is not a symlink", link)
	}
	if lst, ok := fi.Sys().(*syscall.Stat_t); !ok || int(lst.Uid) != os.Getuid() {
		return "", fmt.Errorf("%s is not owned by uid %d", link, os.Getuid())
	}
	target, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		return "", fmt.Errorf("%s target %q is not an absolute path", link, target)
	}
	return filepath.Clean(target), nil
}

// openStateDirReadOnly opens dir as a read-only directory descriptor owned by
// the current UID without creating it or changing its mode. A symlink at dir
// is refused via O_NOFOLLOW, with one narrow exception for the daemon's own
// published runtime link ($XDG_RUNTIME_DIR/starlinkd) inside a verified
// private XDG_RUNTIME_DIR — whose resolved target is still opened O_NOFOLLOW.
func openStateDirReadOnly(dir string) (int, bool, error) {
	fd, ok, err := openDirNoFollowOwned(dir)
	if err == nil {
		return fd, ok, nil
	}
	if !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		return -1, false, err
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return -1, false, err
	}
	cleanRuntime := filepath.Clean(runtimeDir)
	if filepath.Clean(dir) != filepath.Join(cleanRuntime, stateLinkName) {
		return -1, false, err
	}
	target, rerr := resolveTrustedRuntimeStateLink(cleanRuntime)
	if rerr != nil {
		return -1, false, rerr
	}
	return openDirNoFollowOwned(target)
}

// readFdBounded reads fd in a loop until EOF or more than maxBytes have been
// read, guarding against both short reads and concurrent growth past the cap.
func readFdBounded(fd int, maxBytes int64) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32<<10)
	for {
		n, err := syscall.Read(fd, buf)
		if n > 0 {
			if int64(len(out))+int64(n) > maxBytes {
				return nil, fmt.Errorf("events.jsonl: larger than %d bytes", maxBytes)
			}
			out = append(out, buf[:n]...)
		}
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
	}
}

// readEventsFromDirFd opens events.jsonl relative to dirfd with O_NOFOLLOW and
// O_NONBLOCK, checks fstat for a regular file owned by this UID within
// maxBytes, and reads it in a bounded loop. Missing files return (nil, nil).
func readEventsFromDirFd(dirfd int, maxBytes int64) ([]byte, error) {
	evfd, err := syscall.Openat(dirfd, "events.jsonl", syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, nil
		}
		return nil, err
	}
	defer syscall.Close(evfd)
	var st syscall.Stat_t
	if err := syscall.Fstat(evfd, &st); err != nil {
		return nil, err
	}
	if (st.Mode & syscall.S_IFMT) != syscall.S_IFREG {
		return nil, fmt.Errorf("events.jsonl is not a regular file")
	}
	if int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("events.jsonl is not owned by uid %d", os.Getuid())
	}
	if st.Size < 0 || st.Size > maxBytes {
		return nil, fmt.Errorf("events.jsonl: larger than %d bytes", maxBytes)
	}
	return readFdBounded(evfd, maxBytes)
}

func readEvents(maxBytes int64) ([]byte, error) {
	dir, err := resolveStateDirReadOnly()
	if err != nil {
		return nil, err
	}
	dirfd, ok, err := openStateDirReadOnly(dir)
	if err != nil || !ok {
		return nil, err
	}
	defer syscall.Close(dirfd)
	return readEventsFromDirFd(dirfd, maxBytes)
}

// runReadEvents implements `starlinkd read-events`: a strictly read-only,
// non-blocking, bounded reader for events.jsonl used by the QML panel so
// oversized or non-regular paths cannot stall the shared shell process.
func runReadEvents(args []string) int {
	if len(args) != 0 {
		fmt.Fprintln(osStderr, "usage: starlinkd read-events")
		return 2
	}
	data, err := readEvents(maxReadEventBytes)
	if err != nil {
		fmt.Fprintf(osStderr, "starlinkd: read-events: %v\n", err)
		return 1
	}
	if len(data) > 0 {
		if _, err := osStdout.Write(data); err != nil {
			fmt.Fprintf(osStderr, "starlinkd: read-events: %v\n", err)
			return 1
		}
	}
	return 0
}

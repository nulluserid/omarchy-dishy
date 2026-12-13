package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRollDaily(t *testing.T) {
	d := newDaemon(config{}, nil)
	d.daily = dailyFile{
		Date: "2026-10-18", DownBytes: 100, UpBytes: 50,
		OnlineS: 10, TotalS: 20, Outages: 1,
		AllTime: dailyAllTime{DownBytes: 5, UpBytes: 3},
	}
	d.rollDaily(time.Date(2026, 10, 19, 0, 0, 1, 0, time.Local))
	if d.daily.Date != "2026-10-19" {
		t.Errorf("date = %q", d.daily.Date)
	}
	if d.daily.AllTime.DownBytes != 105 || d.daily.AllTime.UpBytes != 53 {
		t.Errorf("allTime = %+v, want {105 53}", d.daily.AllTime)
	}
	if d.daily.DownBytes != 0 || d.daily.UpBytes != 0 || d.daily.OnlineS != 0 ||
		d.daily.TotalS != 0 || d.daily.Outages != 0 {
		t.Errorf("today not zeroed: %+v", d.daily)
	}
	// Same date: no-op.
	d.daily.DownBytes = 7
	d.rollDaily(time.Date(2026, 10, 19, 12, 0, 0, 0, time.Local))
	if d.daily.DownBytes != 7 {
		t.Errorf("same-date roll changed counters: %+v", d.daily)
	}
}

func TestRollDailyFirstRun(t *testing.T) {
	d := newDaemon(config{}, nil)
	// Empty date: initialize without touching allTime.
	d.daily.AllTime = dailyAllTime{DownBytes: 9}
	d.rollDaily(time.Date(2026, 10, 19, 8, 0, 0, 0, time.Local))
	if d.daily.Date != "2026-10-19" || d.daily.AllTime.DownBytes != 9 {
		t.Errorf("first-run roll: %+v", d.daily)
	}
}

func TestAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.json")
	if err := atomicWrite(p, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || string(b) != `{"a":1}` {
		t.Fatalf("readback = %q, %v", b, err)
	}
	// No temp file is left behind, whatever its name.
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 || left[0] != p {
		t.Errorf("files left behind: %v, want only %s", left, p)
	}
	// Overwrite.
	if err := atomicWrite(p, []byte(`{"a":2}`)); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	if string(b) != `{"a":2}` {
		t.Fatalf("overwrite readback = %q", b)
	}
	// Nothing planted at a predictable temp name is ever opened or followed.
	// The temp file is created fresh under a unique name in the destination
	// directory, so a planted file keeps its content and mode, a planted
	// symlink stays a symlink with its target untouched, and the real file is
	// still written.
	planted, link, decoy := p+".tmp", filepath.Join(dir, "g.json.tmp"), filepath.Join(dir, "decoy")
	if err := os.WriteFile(planted, []byte("planted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decoy, []byte("decoy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, link); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(p, []byte(`{"a":3}`)); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(dir, "g.json"), []byte(`{"b":1}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"a":3}` {
		t.Errorf("readback past a planted temp file = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "g.json")); string(b) != `{"b":1}` {
		t.Errorf("readback past a planted temp symlink = %q", b)
	}
	// Each planted object is reported on its own, so one violation cannot
	// hide another.
	for path, want := range map[string]string{planted: "planted", decoy: "decoy"} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v, want untouched %q", path, b, err, want)
		}
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("planted temp symlink = %v, %v, want it left a symlink", fi, err)
	}
	for _, path := range []string{planted, decoy} {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %o, want 644", path, fi.Mode().Perm())
		}
	}
}

func TestAtomicWriteFailureKeepsOldFile(t *testing.T) {
	// A failed chmod or write must reach the caller as an error, leave the
	// previous file's bytes in place and leave no temp file behind — never
	// publish the empty or partial temp as a successful write. Neither step
	// can be made to fail on a file its owner just created, so each is
	// failed through its seam; the write one leaves half of the new bytes
	// behind first, the way a full disk does.
	errChmod := errors.New("chmod: operation not permitted")
	errWrite := errors.New("write: no space left on device")
	realChmod, realWrite := chmodTemp, writeTemp
	t.Cleanup(func() { chmodTemp, writeTemp = realChmod, realWrite })
	const oldBytes, newBytes = "previous bytes", "new bytes, and more of them than before"
	for _, tc := range []struct {
		name     string
		fail     func()
		wantErr  error  // what the caller must receive; nil: the write succeeds
		wantFile string // what the file must hold afterwards
	}{
		{"failed write", func() {
			writeTemp = func(f *os.File, data []byte) error {
				if _, err := f.Write(data[:len(data)/2]); err != nil {
					return err
				}
				return errWrite
			}
		}, errWrite, oldBytes},
		{"failed chmod", func() { chmodTemp = func(*os.File) error { return errChmod } }, errChmod, oldBytes},
		{"successful write", func() {}, nil, newBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chmodTemp, writeTemp = realChmod, realWrite
			tc.fail()
			dir := t.TempDir()
			p := filepath.Join(dir, "f.json")
			if err := os.WriteFile(p, []byte(oldBytes), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := atomicWrite(p, []byte(newBytes)); !errors.Is(err, tc.wantErr) {
				t.Fatalf("atomicWrite = %v, want %v", err, tc.wantErr)
			}
			if got := readFile(t, p); got != tc.wantFile {
				t.Fatalf("after the write %s = %q, want %q", p, got, tc.wantFile)
			}
			assertMode(t, p, 0o600)
			// Whatever became of the write, exactly the one file remains.
			if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 1 || left[0] != p {
				t.Errorf("files left behind: %v, want only %s", left, p)
			}
		})
	}

	// The callers act on that error. `set host` with no daemon listening
	// writes config.json itself and reports the failure; writeDay keeps the
	// day dirty, so the next window retries it instead of marking the
	// unwritten samples clean.
	dir := t.TempDir()
	if err := writeTargetConfig(dir, "192.168.100.1:9200"); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, configName)
	d := newDaemon(config{dir: t.TempDir()}, nil)
	d.feedSample(t0, 10, 1, nil, 0, nil)
	d.writeDay(t0, true)
	day := filepath.Join(d.cfg.dir, dayFileName(d.day.file.Date))
	beforeCfg, beforeDay := readFile(t, cfg), readFile(t, day)
	d.feedSample(t0.Add(time.Minute), 20, 2, nil, 0, nil) // new samples: the day is dirty again

	writeTemp = func(*os.File, []byte) error { return errWrite }
	cfgErr := writeTargetConfig(dir, "10.0.0.1:9200")
	d.writeDay(t0.Add(2*time.Minute), true)
	writeTemp = realWrite

	if !errors.Is(cfgErr, errWrite) || readFile(t, cfg) != beforeCfg {
		t.Fatalf("writeTargetConfig = %v, config.json = %q; want the write error and the previous config kept", cfgErr, readFile(t, cfg))
	}
	if !d.day.dirty || !d.day.lastWrite.Equal(t0) || readFile(t, day) != beforeDay {
		t.Fatalf("failed day write: dirty = %v, lastWrite = %v, %s = %q; want the day still dirty, as of %v, and the file unchanged",
			d.day.dirty, d.day.lastWrite, day, readFile(t, day), t0)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != want {
		t.Fatalf("%s mode = %o, want %o", path, fi.Mode().Perm(), want)
	}
}

func TestUpgradeStatePermissions(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	dir := filepath.Join(base, "starlinkd")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := stateDir(); err != nil || got != dir {
		t.Fatalf("stateDir = %q, %v", got, err)
	}
	assertMode(t, dir, 0o700)
	p := filepath.Join(dir, "status.json")
	if err := os.WriteFile(p+".tmp", []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	assertMode(t, p, 0o600)
	// The pre-planted temp file was never opened: same content, same mode.
	if b, err := os.ReadFile(p + ".tmp"); err != nil || string(b) != "old" {
		t.Fatalf("planted temp file = %q, %v, want untouched", b, err)
	}
	assertMode(t, p+".tmp", 0o644)
	p = filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := appendEvent(dir, event{Type: "state_change"}); err != nil {
		t.Fatal(err)
	}
	assertMode(t, p, 0o600)
	// A symlink at the events path is refused, never followed — not even to
	// chmod it: the decoy keeps its content and mode, and the link stays a
	// link.
	decoy := filepath.Join(dir, "decoy")
	if err := os.WriteFile(decoy, []byte("decoy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, p); err != nil {
		t.Fatal(err)
	}
	if err := appendEvent(dir, event{Type: "state_change"}); err == nil {
		t.Fatal("appendEvent appended through a symlink")
	}
	if b, err := os.ReadFile(decoy); err != nil || string(b) != "decoy" {
		t.Fatalf("symlink target = %q, %v, want untouched", b, err)
	}
	assertMode(t, decoy, 0o644)
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("events.jsonl = %v, %v; the planted symlink should be left in place", fi, err)
	}

	// STARLINKD_STATE_DIR is the user's choice, so an existing directory
	// keeps its mode — unlike the default path at the top of this test,
	// which is tightened on purpose. What it holds is protected all the
	// same: every file is written 0600 whatever the directory's mode.
	chosen := filepath.Join(t.TempDir(), "chosen")
	if err := os.Mkdir(chosen, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(chosen, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARLINKD_STATE_DIR", chosen)
	if got, err := stateDir(); err != nil || got != chosen {
		t.Fatalf("stateDir with the override = %q, %v", got, err)
	}
	assertMode(t, chosen, 0o755)
	if err := writeTargetConfig(chosen, "192.168.100.1:9200"); err != nil {
		t.Fatal(err)
	}
	assertMode(t, filepath.Join(chosen, "config.json"), 0o600)
	// A directory the override has to create is still 0700.
	created := filepath.Join(t.TempDir(), "missing", "state")
	t.Setenv("STARLINKD_STATE_DIR", created)
	if got, err := stateDir(); err != nil || got != created {
		t.Fatalf("stateDir creating the override = %q, %v", got, err)
	}
	assertMode(t, created, 0o700)
	t.Setenv("STARLINKD_STATE_DIR", "")
}

func TestAppendEventRotation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "events.jsonl")
	// Seed just over the rotation threshold.
	big := strings.Repeat("x", maxEventBytes+1) + "\n"
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := appendEvent(dir, event{Type: "state_change", From: "A", To: "B"}); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(filepath.Join(dir, "events.old.jsonl"))
	if err != nil {
		t.Fatalf("events.old.jsonl missing: %v", err)
	}
	if old.Size() <= maxEventBytes {
		t.Errorf("old file size = %d, want > %d", old.Size(), maxEventBytes)
	}
	assertMode(t, filepath.Join(dir, "events.old.jsonl"), 0o600)
	assertMode(t, p, 0o600)
	cur, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(cur)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"type":"state_change"`) {
		t.Errorf("events.jsonl after rotate = %q", lines)
	}
	// No second rotation while small.
	if err := appendEvent(dir, event{Type: "alert_set", ID: "x", Label: "X"}); err != nil {
		t.Fatal(err)
	}
	cur2, _ := os.ReadFile(p)
	if !strings.Contains(string(cur2), `"id":"x"`) {
		t.Errorf("second append missing: %q", cur2)
	}
}

func TestDailyRoundTrip(t *testing.T) {
	root := t.TempDir()
	partition := func() *daemon {
		d := newDaemon(config{dir: root}, nil)
		d.dishID = "ut-test"
		d.dishDir = d.partitionDir(d.dishID)
		return d
	}
	d := partition()
	dir := d.dishDir
	if !d.preparePartition(d.dishID, true) {
		t.Fatal("prepare partition")
	}
	d.daily = dailyFile{Date: t0.Format(time.DateOnly), DownBytes: 1234, UpBytes: 567,
		Version: dailyVersion, Since: t0.Unix(), Cutoff: t0.Unix(),
		LastSeen: 1760000000,
		AllTime:  dailyAllTime{DownBytes: 872400000000}}
	mb, merr := marshalCompact(d.daily)
	if merr != nil {
		t.Fatal(merr)
	}
	if err := atomicWrite(filepath.Join(dir, "daily.json"), mb); err != nil {
		t.Fatal(err)
	}
	d2 := partition()
	d2.loadDaily(t0, false)
	if d2.daily != d.daily {
		t.Errorf("round trip: %+v != %+v", d2.daily, d.daily)
	}
	// A pre-stamp file (≤ v1.4) is seeded from its mtime on load, freezing
	// the retention stamp (CONTRACT.md retention).
	seed := dailyFile{Date: t0.Format(time.DateOnly), DownBytes: 5}
	sb, serr := marshalCompact(seed)
	if serr != nil {
		t.Fatal(serr)
	}
	if err := atomicWrite(filepath.Join(dir, "daily.json"), sb); err != nil {
		t.Fatal(err)
	}
	mtime := t0
	os.Chtimes(filepath.Join(dir, "daily.json"), mtime, mtime)
	d4 := partition()
	d4.loadDaily(t0.Add(time.Hour), false)
	if d4.daily.LastSeen != mtime.Unix() {
		t.Errorf("stampless file not seeded: LastSeen = %d, want %d", d4.daily.LastSeen, mtime.Unix())
	}
	if d4.daily.Uncorrected == nil || d4.daily.Uncorrected.DownBytes != 5 || d4.daily.DownBytes != 0 {
		t.Errorf("seeded counters lost: %+v", d4.daily)
	}
	// Corrupt file: usage blocked without failing the daemon.
	if err := os.WriteFile(filepath.Join(dir, "daily.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3 := partition()
	d3.loadDaily(t0, false)
	if d3.daily.DownBytes != 0 {
		t.Errorf("corrupt daily not discarded: %+v", d3.daily)
	}
	// Oversize is treated exactly like corrupt: a file that large was not
	// written by this daemon. The valid JSON comes first and the padding
	// after it, so only the size can refuse it — truncation would still
	// leave loadable data.
	oversize := `{"date":"2026-10-19","downBytes":777}` + strings.Repeat(" ", int(maxDailyBytes))
	if err := os.WriteFile(filepath.Join(dir, "daily.json"), []byte(oversize), 0o644); err != nil {
		t.Fatal(err)
	}
	d5 := partition()
	d5.loadDaily(t0, false)
	if d5.daily.DownBytes != 0 {
		t.Errorf("oversize daily loaded: %+v", d5.daily)
	}
}

func captureReadEvents(t *testing.T, args []string) (int, string, string) {
	t.Helper()
	outFile, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	errFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		outFile.Close()
		t.Fatal(err)
	}
	realOut, realErr := osStdout, osStderr
	osStdout, osStderr = outFile, errFile
	code := runReadEvents(args)
	osStdout, osStderr = realOut, realErr
	outPath, errPath := outFile.Name(), errFile.Name()
	outFile.Close()
	errFile.Close()
	outB, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	errB, err := os.ReadFile(errPath)
	if err != nil {
		t.Fatal(err)
	}
	return code, string(outB), string(errB)
}

func TestReadEvents(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	// Extra arguments: usage error, exit 2, empty stdout.
	if code, out, errOut := captureReadEvents(t, []string{"extra"}); code != 2 || out != "" || !strings.Contains(errOut, "usage:") {
		t.Fatalf("extra arg: code=%d out=%q err=%q", code, out, errOut)
	}

	// Relative STARLINKD_STATE_DIR is refused.
	t.Setenv("STARLINKD_STATE_DIR", "relative/state")
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("relative STARLINKD_STATE_DIR: code=%d out=%q, want 1 and empty", code, out)
	}

	// Missing state dir: exit 0, empty stdout, and directory is NOT created.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	t.Setenv("STARLINKD_STATE_DIR", missingDir)
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != "" || errOut != "" {
		t.Fatalf("missing state dir: code=%d out=%q err=%q, want 0 and empty", code, out, errOut)
	}
	if _, err := os.Lstat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("read-events created missing state dir: %v", err)
	}

	// Existing dir with mode 0755, missing events.jsonl: exit 0, empty stdout, mode untouched.
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARLINKD_STATE_DIR", dir)
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != "" || errOut != "" {
		t.Fatalf("missing events.jsonl: code=%d out=%q err=%q, want 0 and empty", code, out, errOut)
	}
	assertMode(t, dir, 0o755)

	// Normal read across multiple read chunks (>32 KiB) leaves both dir and file modes untouched.
	evPath := filepath.Join(dir, "events.jsonl")
	line := `{"ts":1760000000,"type":"outage_start","cause":"NO_SIGNAL"}` + "\n"
	multi := strings.Repeat(line, 1200) // ~74 KiB, multiple 32 KiB reads
	if err := os.WriteFile(evPath, []byte(multi), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(evPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != multi || errOut != "" {
		t.Fatalf("normal multi-chunk read: code=%d len(out)=%d want=%d err=%q", code, len(out), len(multi), errOut)
	}
	assertMode(t, dir, 0o755)
	assertMode(t, evPath, 0o644)

	// Exact ceiling (600000 bytes) succeeds; ceiling + 1 fails closed with no stdout.
	exact := strings.Repeat("a", maxReadEventBytes)
	if err := os.WriteFile(evPath, []byte(exact), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || len(out) != maxReadEventBytes || errOut != "" {
		t.Fatalf("exact cap read: code=%d len(out)=%d err=%q", code, len(out), errOut)
	}
	over := exact + "b"
	if err := os.WriteFile(evPath, []byte(over), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("oversize read: code=%d len(out)=%d, want 1 and empty stdout", code, len(out))
	}

	// Symlink at events.jsonl fails closed with empty stdout and leaves target untouched.
	decoy := filepath.Join(t.TempDir(), "decoy.jsonl")
	if err := os.WriteFile(decoy, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(evPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, evPath); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("symlink events.jsonl: code=%d out=%q, want 1 and empty", code, out)
	}
	assertMode(t, decoy, 0o644)

	// Directory at events.jsonl fails closed.
	if err := os.Remove(evPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(evPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("directory events.jsonl: code=%d out=%q, want 1 and empty", code, out)
	}

	// Planted FIFO at events.jsonl fails closed immediately without blocking.
	if err := os.Remove(evPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(evPath, 0o600); err != nil {
		t.Fatal(err)
	}
	type fifoResult struct {
		data []byte
		err  error
	}
	done := make(chan fifoResult, 1)
	go func() {
		data, err := readEvents(maxReadEventBytes)
		done <- fifoResult{data: data, err: err}
	}()
	var got fifoResult
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("read-events blocked on a FIFO at events.jsonl")
	}
	if got.err == nil || len(got.data) != 0 {
		t.Fatalf("fifo events.jsonl: data=%q err=%v, want error and empty data", got.data, got.err)
	}
	if err := os.Remove(evPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	// Untrusted symlink at STARLINKD_STATE_DIR is refused.
	badLink := filepath.Join(t.TempDir(), "evil-link")
	if err := os.Symlink(dir, badLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARLINKD_STATE_DIR", badLink)
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("untrusted state dir symlink: code=%d out=%q, want 1 and empty", code, out)
	}

	// Trusted $XDG_RUNTIME_DIR/starlinkd symlink inside a 0700 runtime dir succeeds.
	rt := filepath.Join(t.TempDir(), "rt")
	if err := os.Mkdir(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	rtLink := filepath.Join(rt, stateLinkName)
	if err := os.Symlink(dir, rtLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", rt)
	t.Setenv("STARLINKD_STATE_DIR", rtLink)
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != line || errOut != "" {
		t.Fatalf("trusted runtime link: code=%d out=%q err=%q", code, out, errOut)
	}

	// Group-writable XDG_RUNTIME_DIR is untrusted, so its starlinkd link is refused.
	if err := os.Chmod(rt, 0o770); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("group-writable runtime dir: code=%d out=%q, want 1 and empty", code, out)
	}

	// A runtime symlink pointing to another symlink is still refused by O_NOFOLLOW.
	if err := os.Chmod(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rtLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(badLink, rtLink); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := captureReadEvents(t, nil); code != 1 || out != "" {
		t.Fatalf("chained runtime symlink: code=%d out=%q, want 1 and empty", code, out)
	}

	// Default XDG_STATE_HOME resolution (no STARLINKD_STATE_DIR) works read-only.
	xdgBase := t.TempDir()
	xdgState := filepath.Join(xdgBase, "starlinkd")
	t.Setenv("STARLINKD_STATE_DIR", "")
	t.Setenv("XDG_STATE_HOME", xdgBase)
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != "" || errOut != "" {
		t.Fatalf("missing default XDG_STATE_HOME dir: code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Lstat(xdgState); !os.IsNotExist(err) {
		t.Fatalf("read-events created default XDG_STATE_HOME dir: %v", err)
	}
	if err := os.Mkdir(xdgState, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdgState, "events.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := captureReadEvents(t, nil); code != 0 || out != line || errOut != "" {
		t.Fatalf("default XDG_STATE_HOME read: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunRejectsUnexpectedArgs(t *testing.T) {
	missingState := filepath.Join(t.TempDir(), "must-not-be-created")
	t.Setenv("STARLINKD_STATE_DIR", missingState)
	t.Setenv("XDG_RUNTIME_DIR", "")

	errFile, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	realErr := osStderr
	osStderr = errFile
	code := run([]string{"unknown-verb"})
	osStderr = realErr
	errPath := errFile.Name()
	errFile.Close()

	if code != 2 {
		t.Fatalf("run(unknown-verb) = %d, want 2", code)
	}
	errB, err := os.ReadFile(errPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(errB), `unexpected argument "unknown-verb"`) {
		t.Fatalf("stderr = %q, want unexpected argument message", string(errB))
	}
	if _, err := os.Lstat(missingState); !os.IsNotExist(err) {
		t.Fatalf("run(unknown-verb) touched state dir: %v", err)
	}
}

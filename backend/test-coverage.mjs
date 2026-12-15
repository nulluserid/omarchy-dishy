import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

const source = readFileSync(new URL('../Model.js', import.meta.url), 'utf8')
const Model = {}
runInNewContext(source.replace(/^\.pragma library\r?\n/, '\n'), Model, { filename: 'Model.js' })

const midnight = new Date(2026, 11, 13).getTime() / 1000
for (const all of [false, true]) {
  // One hour measured before the cursor stops advancing.
  const through = midnight + 3600
  const usage = { since: midnight, through, observedS: 3600, allTimeObservedS: 3600 }
  const lag = Model.coverage({ ts: through + 5400 }, usage, all)
  assert.equal(lag.measured, 3600)
  assert.ok(lag.unknown >= 4500, `90-minute lag: only ${lag.unknown}s unknown`)
  assert.ok(Number.isInteger(lag.pending) && lag.pending > 0 && lag.pending <= 900)
  assert.equal(lag.measured + lag.unknown + lag.pending, 9000)

  const frozenAt = through + 5400
  const frozen = Model.coverage({ ts: frozenAt }, { ...usage, frozenAt }, all)
  assert.deepEqual([frozen.measured, frozen.unknown, frozen.pending], [3600, 5400, 0])

  const normal = Model.coverage({ ts: through + 60 }, usage, all)
  assert.deepEqual([normal.measured, normal.unknown, normal.pending], [3600, 0, 60])

  const ts = through + 18000
  const recovered = Model.coverage({ ts }, { ...usage, through: ts, observedS: 4500, allTimeObservedS: 4500 }, all)
  assert.deepEqual([recovered.measured, recovered.unknown, recovered.pending], [4500, 17100, 0])
}

// Yesterday's cursor cannot extend Today's coverage before local midnight.
const today = Model.coverage({ ts: midnight + 60 }, {
  since: midnight - 7200, through: midnight - 3600, observedS: 0, allTimeObservedS: 3600
}, false)
assert.deepEqual([today.start, today.measured, today.unknown, today.pending], [midnight, 0, 0, 60])
console.log('PASS Model.coverage')

// The Power readout while the chart trails: the bar reads status.json on its
// own timer and the panel hist.json on another, so status is routinely one
// revision ahead, and v1.10.0 blanked valid watts until the chart caught up.
const nowS = midnight + 43200
const watchId = '0123456789abcdef0123456789abcdef'
const sampleOf = rev => nowS - 1 - (43 - rev)  // one second of sample per revision
const statusAt = (rev, live, extra = {}) => Model.snapshot({
  ts: nowS, ok: true, state: 'ONLINE', pending: false, watchId, histRevision: rev,
  sampleTs: sampleOf(rev), dish: { id: 'demo-a', dir: 'demo-a' }, live, ...extra
}, nowS)
const histAt = rev => ({ watchId, histRevision: rev, ts: sampleOf(rev), intervalS: 1, n: 1,
  latencyMs: [18], downMbps: [14.2], upMbps: [1.2], powerW: [27], dropRate: [0] })
const liveW = s => Model.livePowerW(s, nowS)
const readout = s => Model.fmtW(liveW(s))  // the Power card's valueText
// One read per entry: [history revision the panel has, status revision, watts].
const reads = [[41, 41, 27], [41, 42, 28], [42, 42, 28], [42, 43, 29], [43, 43, 29]].map(([at, rev, watts]) => {
  const s = statusAt(rev, { powerW: watts })
  return [Model.matchesHist(histAt(at), s), readout(s)]
})
// The chart trails on the 2nd and 4th read; the watts never blank.
assert.deepEqual(reads.map(r => r[0]), [true, false, true, false, true])
assert.deepEqual(reads.map(r => r[1]), ['27.0 W', '28.0 W', '28.0 W', '29.0 W', '29.0 W'])
assert.ok(Model.summary(statusAt(42, { powerW: 28 }), nowS).endsWith('28.0 W'))  // the bar tooltip's rule
// No reading is null, a dash through fmtW: a sample over 30 s old, a missing
// reading (v1.8.0 omits it), a zero one (a v1.7.0 daemon), a failed poll that
// still carries watts. At exactly 30 s the sample is still live.
const none = [
  [{ powerW: 28 }, { sampleTs: nowS - 31 }], [undefined, {}], [{ powerW: 0 }, {}], [{ powerW: 28 }, { ok: false }]
]
assert.deepEqual(none.map(([live, extra]) => liveW(statusAt(42, live, extra))), Array(4).fill(null))
assert.deepEqual(none.map(([live, extra]) => readout(statusAt(42, live, extra))), Array(4).fill('—'))
assert.equal(readout(statusAt(42, { powerW: 28 }, { sampleTs: nowS - 30 })), '28.0 W')
console.log('PASS Model.livePowerW')

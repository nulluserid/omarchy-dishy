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

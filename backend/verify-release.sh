#!/usr/bin/env bash
# Fail-closed source AND shipped-artifact gate. Run from any directory.
set -euo pipefail
cd "$(dirname "$0")"
export GOTOOLCHAIN="${GOTOOLCHAIN:-local}"
export GOOS=linux GOARCH=amd64 GOAMD64=v1 GOEXPERIMENT= GOFLAGS=-mod=readonly
want_go="go$(awk '$1 == "go" {print $2}' go.mod)"
test "$(go env GOVERSION)" = "$want_go" || { echo "Use $want_go" >&2; exit 1; }
version="v$(jq -er .version ../manifest.json)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

go mod verify
bash ./check-licenses.sh
bash ./test-licenses.sh
node ./test-coverage.mjs
# Fresh code generation + rebuild, without replacing the committed artifact.
OUTPUT="$work/starlinkd" VERSION="$version" bash ./build.sh
cmp bin/starlinkd "$work/starlinkd" || { echo "Bundled binary does not match source/toolchain/manifest; rebuild it." >&2; exit 1; }
test "$(bin/starlinkd -version)" = "starlinkd $version"
metadata=$(go version -m bin/starlinkd)
printf '%s\n' "$metadata"
test "$(printf '%s\n' "$metadata" | head -n 1)" = "bin/starlinkd: $want_go"
for setting in 'CGO_ENABLED=0' 'GOOS=linux' 'GOARCH=amd64' 'GOAMD64=v1' '-trimpath=true'; do
    grep -Fq -- "$setting" <<< "$metadata"
done
test -z "$(gofmt -l . | grep -v '^gen/' || true)"
go mod tidy -diff

# A passing package can still omit or skip a regression. Check the same race run.
verify_math_tests() {
    jq -ers '
        [
            "TestWireCadence",
            "TestWireCadence/idle",
            "TestWireCadence/active",
            "TestWireCadence/bursty-active",
            "TestWireCadence/bursty-mixed",
            "TestHistoryCapture",
            "TestChangingSamples",
            "TestInvalidReusedSlots",
            "TestSampleWindowsAndFrozenCursor",
            "TestDayWatermarkRestart",
            "TestDayRepeatedHour",
            "TestUsageIdleCadenceCountsEachSecondOnce",
            "TestUsageActiveCadenceMatchesLink",
            "TestUsageMatchesRawSamples",
            "TestPhantomGaps",
            "TestUsageInvalidAndDiscontinuousHistory",
            "TestUsageGateRestart",
            "TestAdoptLastDish",
            "TestDishSwitchPartitionsKeepStats",
            "TestDishSwitchResetsWatchState",
            "TestDishSwitchNoByteBackfill",
            "TestUsageRetryBeforeSwitch",
            "TestUsageRestoredOverlap",
            "TestUsageRestoredOverlap/1m30s",
            "TestUsageRestoredOverlap/5h0m0s",
            "TestUsageAllTimeIncludesToday",
            "TestUsageAllTimeIncludesToday/fresh_install",
            "TestUsageAllTimeIncludesToday/mid-day",
            "TestUsageAllTimeIncludesToday/rounded_once",
            "TestUsageAllTimeIncludesToday/fail_tick",
            "TestUsageAllTimeIncludesToday/local_midnight_roll",
            "TestUsageMidnightAndClockChanges",
            "TestUsageMidnightAndClockChanges/2026-03-09",
            "TestUsageMidnightAndClockChanges/2026-11-02",
            "TestUsageStalledAcrossMidnight",
            "TestUsageStalledAcrossMidnight/live/longer_than_ring",
            "TestUsageStalledAcrossMidnight/restored/longer_than_ring",
            "TestUsageStalledAcrossMidnight/live/short_advance",
            "TestUsageStalledAcrossMidnight/restored/short_advance",
            "TestUsageStalledAcrossMidnight/live/unchanged",
            "TestUsageStalledAcrossMidnight/restored/unchanged",
            "TestLedgerResetOnFirstStart",
            "TestUsageOnlyRetainedPartitions",
            "TestUsageProtectUnreadable",
            "TestUsageProtectUnreadable/corrupt",
            "TestUsageProtectUnreadable/empty",
            "TestUsageProtectUnreadable/oversize",
            "TestUsageProtectUnreadable/future",
            "TestUsageProtectUnreadable/read-only",
            "TestUsageProtectUnreadable/failed_migration",
            "TestUsageWriterExclusion",
            "TestUsageResetBoundaries",
            "TestUsageResetWithPendingHistory",
            "TestUsageResetRejectsStaleRequests",
            "TestUsageResetSocket",
            "TestUsageResetRequiresExactReply",
            "TestDishOutageStartUnix",
            "TestDishOutageEpochFeedsWindow",
            "TestOutagesInWindow",
            "TestObserveDishOutages",
            "TestOutageListWindow24h",
            "TestOutageListMerge",
            "TestOutageListSurvivesRestart",
            "TestOutageDurationIsObservedTime",
            "TestAnnounceWindowCap",
            "TestOutageAnnounceCooldown",
            "TestPct",
            "TestAvailabilityAcrossMidnight",
            "TestSuspendClamp",
            "TestFailTickOffNetworkFreeze",
            "TestGraceHoldNoOutageNotificationsOrBooking",
            "TestOnLinkChangeClosesOutageSilently",
            "TestWatchPublication",
            "TestRotatingIDDebounce",
            "TestApplyGeoDoesNotStampDish",
            "TestNetworkChangeInvalidatesInFlightGeo",
            "TestEgressOutageRouteGate",
            "TestEgressOutageDishOKGate"
        ] as $required
        | map(select(.Package == "starlinkd" and
              (.Action == "pass" or .Action == "skip" or .Action == "fail"))) as $results
        | $required[] as $name
        | [$results[] | select(.Test == $name) | .Action] as $actions
        | if $actions == ["pass"] then "PASS \($name)"
          else error("Required math test \($name): expected one pass, got \($actions)")
          end
    ' "$work/tests.json"
}

if ! CGO_ENABLED=1 go test -race -count=1 -json ./... > "$work/tests.json" || ! verify_math_tests; then
    jq -jr '.Output // empty' "$work/tests.json" >&2 || cat "$work/tests.json" >&2
    exit 1
fi
CGO_ENABLED=0 go vet ./...

# Text mode is intentional: JSON/SARIF modes do not fail on findings.
# The override supports a frozen official DB snapshot in an offline sandbox.
db="${GOVULNDB:-https://vuln.go.dev}"
CGO_ENABLED=0 govulncheck -db "$db" ./...
govulncheck -db "$db" -mode=binary bin/starlinkd
bash ./test-install.sh
echo "Release gate passed: $version ($want_go)"

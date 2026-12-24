#!/bin/sh
# soak.sh — spawn and shut down slinit-as-PID-1 containers, many times.
#
#   ./tests/container/soak.sh                    # 100 cycles
#   CYCLES=500 ./tests/container/soak.sh
#   KEEP_IMAGE=1 ./tests/container/soak.sh       # reuse the built image
#   SOAK_BUDGET_SEC=10800 CYCLES=999999 ./tests/container/soak.sh
#                                         # run for three hours, however
#                                         # many cycles that turns out to be
#
# A single case proves a path works once. Container mode's failures have
# been timing-dependent (a boot service dying before the event loop
# started hung slinit forever; acceptance case 69 was flaky), so this
# runs the lifecycle over and over and reports every cycle that was not
# clean.
#
# Each cycle boots a small but realistic tree — a plain worker, a
# service that leaves orphans for PID 1 to reap, and one that ignores
# SIGTERM so the stop path has to escalate — then stops it the way a
# runtime or an operator would, rotating through `docker stop`,
# SIGINT (Ctrl-C through `docker run`) and SIGRTMIN+4 (poweroff).
#
# A cycle fails if the container is not ready in 10s, does not exit
# within 10s of being told to, exits non-zero, or has to be SIGKILLed by
# the runtime (137). Logs of failed cycles are kept in _build/soak/,
# headed by what is needed to tell a late exit of slinit from a runtime
# that was late to notice it: when the stop was sent and when the client
# returned, the runtime's own StartedAt/FinishedAt/ExitCode/OOMKilled,
# the host's load and pressure at that moment, and timestamped logs.
set -u

CT_DIR="$(cd "$(dirname "$0")" && pwd)"
export CT_DIR
. "$CT_DIR/lib.sh"

CYCLES="${CYCLES:-100}"
STOP_BUDGET_MS="${STOP_BUDGET_MS:-5000}"

# SOAK_BUDGET_SEC stops the loop once this much wall time has passed,
# whatever CYCLES says. 0 disables it, which is the default and the
# behaviour every existing invocation keeps.
#
# For a scheduled soak this is what you want instead of a cycle count: a
# count has to be guessed against the speed of whatever machine picks the
# job up, and guessing low wastes the window while guessing high gets the
# job killed mid-cycle with no summary. A budget fills the window on any
# machine and always reaches the summary.
SOAK_BUDGET_SEC="${SOAK_BUDGET_SEC:-0}"
SOAK_STARTED=$(date +%s)
OUT="$BUILD_DIR/soak"

"$RUNTIME" info >/dev/null 2>&1 || { echo "soak: '$RUNTIME' is not usable" >&2; exit 2; }
if [ "${KEEP_IMAGE:-0}" != "1" ] || ! "$RUNTIME" image inspect "$IMAGE" >/dev/null 2>&1; then
    echo "building $IMAGE ..."
    build_image || { echo "image build failed" >&2; exit 2; }
fi

SVC=$(new_svcdir)
N=slinit-ct-soak-$$
trap 'ct_rm $N; rm -rf "$SVC"' EXIT
rm -rf "$OUT"
mkdir -p "$OUT"

cat > "$SVC/boot" <<'EOF'
type = internal
depends-on: worker
depends-on: orphaner
depends-on: stubborn
EOF
cat > "$SVC/worker" <<'EOF'
type = process
command = /bin/sh -c "while :; do sleep 1; done"
EOF
cat > "$SVC/orphaner" <<'EOF'
type = process
command = /bin/sh -c "while :; do (sleep 0.05 &); sleep 0.1; done"
EOF
cat > "$SVC/stubborn" <<'EOF'
type = process
command = /bin/sh -c "trap '' TERM; while :; do sleep 1; done"
stop-timeout = 1
EOF

# utc NANOSECONDS — a `date +%s%N` reading in the form the runtimes use,
# or "-" if there is none.
utc() {
    [ -n "$1" ] || { echo -; return; }
    date -u -d "@$((${1} / 1000000000)).$(printf '%09d' $((${1} % 1000000000)))" \
        '+%Y-%m-%dT%H:%M:%S.%NZ'
}

# failure_log WHY SENT_NS RETURNED_NS — write the log of a failed cycle.
# Only a failed cycle calls it, so a passing one pays nothing. Call it
# before ct_rm.
failure_log() {
    echo "cycle $i ($how): $1"
    # The host first: it is the one thing that changes while we look.
    echo "host at:       $(date -u '+%Y-%m-%dT%H:%M:%S.%NZ')"
    echo "loadavg:       $(cat /proc/loadavg 2>/dev/null)"
    for _r in cpu io memory; do
        [ -r "/proc/pressure/$_r" ] &&
            sed "s/^/pressure $_r: /" "/proc/pressure/$_r"
    done
    echo "stop sent:     $(utc "$2")"
    echo "client return: $(utc "$3")"
    for _f in StartedAt FinishedAt Running ExitCode OOMKilled; do
        echo "State.$_f: $("$RUNTIME" inspect -f "{{.State.$_f}}" $N 2>&1)"
    done
    echo "--- logs (runtime timestamps) ---"
    "$RUNTIME" logs --timestamps $N 2>&1
}

ready_ms="" stop_ms="" failures=0 killed=0
i=1
completed=0
while [ "$i" -le "$CYCLES" ]; do
    if [ "$SOAK_BUDGET_SEC" -gt 0 ] &&
       [ "$(( $(date +%s) - SOAK_STARTED ))" -ge "$SOAK_BUDGET_SEC" ]; then
        echo "  budget of ${SOAK_BUDGET_SEC}s reached after $completed cycles"
        break
    fi
    case $((i % 3)) in
        0) how=stop ;;
        1) how=INT ;;
        2) how=RTMIN+4 ;;
    esac

    t0=$(date +%s%N)
    ct_start $N "$SVC"
    if ! ct_wait_ready $N 10; then
        failures=$((failures + 1))
        echo "cycle $i: not ready in 10s"
        failure_log "not ready in 10s" "" "" > "$OUT/cycle-$i.log"
        ct_rm $N
        i=$((i + 1))
        continue
    fi
    t1=$(date +%s%N)
    ready_ms="$ready_ms $(((t1 - t0) / 1000000))"

    t0=$(date +%s%N)
    if [ "$how" = stop ]; then
        "$RUNTIME" stop -t 10 $N >/dev/null
    else
        "$RUNTIME" kill -s "$how" $N >/dev/null
        if ! ct_wait_exit $N 10; then
            "$RUNTIME" kill $N >/dev/null 2>&1
        fi
    fi
    t1=$(date +%s%N)
    ms=$(((t1 - t0) / 1000000))
    stop_ms="$stop_ms $ms"

    ec=$(ct_exit_code $N)
    bad=""
    [ "$ec" = "137" ] && { bad="SIGKILLed by the runtime"; killed=$((killed + 1)); }
    [ -z "$bad" ] && [ "$ec" != "0" ] && bad="exit $ec"
    [ -z "$bad" ] && [ "$ms" -gt "$STOP_BUDGET_MS" ] && bad="stop took ${ms}ms"
    if [ -n "$bad" ]; then
        failures=$((failures + 1))
        echo "cycle $i ($how): $bad"
        failure_log "$bad" "$t0" "$t1" > "$OUT/cycle-$i.log"
    fi
    ct_rm $N

    completed=$i
    [ $((i % 25)) -eq 0 ] && echo "  ... $i cycles, $failures failed"
    i=$((i + 1))
done

# pct P LIST — the P-th percentile of a space-separated list of numbers.
pct() {
    echo "$2" | tr ' ' '\n' | grep -v '^$' | sort -n | awk -v p="$1" '
        { v[NR] = $1 }
        END { if (NR == 0) { print "-"; exit }
              i = int((NR - 1) * p / 100) + 1; print v[i] }'
}

echo
echo "Soak: $completed cycles, $failures failed ($killed SIGKILLed by the runtime)"
echo "  ready: p50 $(pct 50 "$ready_ms")ms  p95 $(pct 95 "$ready_ms")ms  max $(pct 100 "$ready_ms")ms"
echo "  stop:  p50 $(pct 50 "$stop_ms")ms  p95 $(pct 95 "$stop_ms")ms  max $(pct 100 "$stop_ms")ms"
[ "$failures" -gt 0 ] && echo "  logs of failed cycles: $OUT/"
[ "$failures" -eq 0 ]

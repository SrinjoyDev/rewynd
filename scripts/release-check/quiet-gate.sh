#!/bin/bash
# Wait until this machine is quiet enough for RELEASING.md's server performance check (release
# check 6), and say so (release check, REWYND-059 AC-6). Start that check only when this gate
# reports quiet, and run the gate again before each invocation: on a shared or busy machine the
# check's CPU probe reads slower than its baseline's, and above 1.5 times slower the guard rules
# the run cannot be judged.
#
#   bash scripts/release-check/quiet-gate.sh [max seconds to wait, default 600]
#
# Every 5 s it prints how busy all CPUs were over the last 5 s, read from the kernel-wide
# /proc/stat (so work outside this shell or container counts too), and how long a fixed
# single-threaded loop of 200,000 sha256 rounds takes, which shows a CPU slowed by its host or by
# throttling while the load looks idle. It reports quiet after QUIET_SAMPLES (4) samples in a row
# with CPUs under QUIET_BUSY_PCT (10) % busy and the loop at or under QUIET_LOOP_MS (150) ms.
# 150 ms suits the builder's i7-10610U under WSL2, whose loop takes about 120 ms when quiet; on
# another machine, run the gate on an idle machine first and set QUIET_LOOP_MS a little above
# what it prints. Exit code 0 when quiet, 1 when the wait ran out. Linux only; needs python3.
set -u
limit=${1:-600}
samples=${QUIET_SAMPLES:-4} busy_max=${QUIET_BUSY_PCT:-10} loop_max=${QUIET_LOOP_MS:-150}

cpu() { # prints busy and idle jiffies of all CPUs together
  read -r _ user nice sys idle iowait irq softirq steal _ < /proc/stat
  echo "$((user + nice + sys + irq + softirq + steal)) $((idle + iowait))"
}
loop_ms() {
  python3 -I -c 'import hashlib, time
h, t = b"x" * 1024, time.perf_counter()
for _ in range(200000):
    h = hashlib.sha256(h).digest()
print(round((time.perf_counter() - t) * 1000))'
}

echo "# quiet when $samples samples in a row are under $busy_max % busy with the loop at or under $loop_max ms"
start=$(date +%s) streak=0
read -r busy0 idle0 < <(cpu)
while [ $(($(date +%s) - start)) -lt "$limit" ]; do
  sleep 5
  read -r busy1 idle1 < <(cpu)
  db=$((busy1 - busy0)) di=$((idle1 - idle0))
  busy0=$busy1 idle0=$idle1
  pct=$((100 * db / (db + di > 0 ? db + di : 1)))
  ms=$(loop_ms)
  if [ "$pct" -lt "$busy_max" ] && [ "$ms" -le "$loop_max" ]; then streak=$((streak + 1)); else streak=0; fi
  echo "$(date -u +%T) load $(cut -d' ' -f1 /proc/loadavg), CPUs ${pct} % busy, loop ${ms} ms, quiet ${streak}/${samples}"
  if [ "$streak" -ge "$samples" ]; then
    echo "quiet: start the server performance check now"
    exit 0
  fi
done
echo "not quiet within ${limit} s: do not start the server performance check"
exit 1

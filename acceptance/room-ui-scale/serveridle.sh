#!/usr/bin/env bash
# room server idle: <minutes> with no page and no CLI traffic; samples CPU ticks and RSS each minute; goroutine and cpu profiles at the end.
run=$1; label=$2; mins=${3:-10}
NS=$(dirname "$0")/ns.sh; ev=${EVIDENCE_DIR:-/home/foo/Documents/Project/teamup-work/logs/room-ui-scale}/$(basename $run); mkdir -p $ev
proc() { for p in /proc/[0-9]*; do l=$(readlink $p/exe 2>/dev/null); case "$l" in $run/*) f=$(sed 's/.*) //' $p/stat); set -- $f; echo "$(date -u +%T) $(basename $l) cpu_ticks=$(( ${12} + ${13} )) rss_kb=$(( ${22} * 4 )) threads=${17}";; esac; done; }
: > $ev/server-$label-idle.txt
for m in $(seq 0 $mins); do proc >> $ev/server-$label-idle.txt; [ $m -lt $mins ] && sleep 60; done
$NS $run teamup check profile goroutine --out $run/prof-gor-$label.pprof >/dev/null 2>&1 && cp $run/prof-gor-$label.pprof $ev/
$NS $run teamup check profile cpu --seconds 30 --out $run/prof-idlecpu-$label.pprof >/dev/null 2>&1 && cp $run/prof-idlecpu-$label.pprof $ev/
cat $ev/server-$label-idle.txt

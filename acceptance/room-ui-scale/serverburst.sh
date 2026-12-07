#!/usr/bin/env bash
# room server: a burst of N agent-style messages across the active channels while the CPU profile runs.
# Usage: serverburst.sh <run> <label> [n=200] [streams=4]   (page closed). Writes <evidence>/<run>/server-<label>-*.
run=$1; label=$2; n=${3:-200}; streams=${4:-4}
NS=$(dirname "$0")/ns.sh; ev=${EVIDENCE_DIR:-/home/foo/Documents/Project/teamup-work/logs/room-ui-scale}/$(basename $run); mkdir -p $ev
proc() { for p in /proc/[0-9]*; do l=$(readlink $p/exe 2>/dev/null); case "$l" in $run/*) f=$(sed 's/.*) //' $p/stat); set -- $f; echo "$(basename $l) cpu_ticks=$(( ${12} + ${13} )) rss_kb=$(( ${22} * 4 ))";; esac; done; }
chans=$($NS $run teamup channels --json | python3 -c "import json,sys;d=json.load(sys.stdin);c=d['channels'] if isinstance(d,dict) else d;print(' '.join(x['id'] for x in c if x.get('status','active')=='active'))")
me=$($NS $run teamup members --json | python3 -c "import json,sys;d=json.load(sys.stdin);m=d['members'] if isinstance(d,dict) else d;print(next(x['id'] for x in m if x['kind']=='human'))")
set -- $chans; nch=$#
echo "channels: $nch"; proc > $ev/server-$label-proc-before.txt
$NS $run teamup check profile cpu --seconds 20 --out $run/prof-cpu-$label.pprof > $ev/server-$label-cpuprof.log 2>&1 &
sleep 1; t0=$(date +%s.%N)
per=$(( n / streams ))
for s in $(seq $streams); do
  ( for i in $(seq $per); do ch=$(echo $chans | cut -d' ' -f$(( (i + s) % nch + 1 ))); $NS $run teamup send --channel $ch --to $me --text "room-ui-scale burst $s.$i: a short agent status line" >/dev/null 2>&1; done ) &
done
wait %2 %3 %4 %5 2>/dev/null; wait
t1=$(date +%s.%N); echo "burst of $n sends took $(python3 -c "print(round($t1-$t0,1))") s" | tee $ev/server-$label-burst.txt
proc > $ev/server-$label-proc-after.txt
$NS $run teamup check profile allocs --out $run/prof-allocs-$label.pprof > $ev/server-$label-allocs.log 2>&1
$NS $run teamup check profile heap --out $run/prof-heap-$label.pprof > $ev/server-$label-heap.log 2>&1
cp $run/prof-*-$label.pprof $ev/ 2>/dev/null
cat $ev/server-$label-proc-before.txt $ev/server-$label-proc-after.txt

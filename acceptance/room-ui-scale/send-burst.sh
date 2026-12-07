#!/usr/bin/env bash
# send-burst.sh <run> <channel-name> <count> <seconds> <tag>: n messages over s seconds from the operator CLI, to the human member
run=$1; chan=$2; n=$3; secs=$4; tag=$5
T="env -C $run/proj teamup"
cid=$(cd $run/proj && teamup channels --json | python3 -c "import json,sys;d=json.load(sys.stdin);c=d['channels'] if isinstance(d,dict) else d;print(next(x['id'] for x in c if x.get('name')=='$chan'))")
mid=$(cd $run/proj && teamup members --json | python3 -c "import json,sys;d=json.load(sys.stdin);m=d['members'] if isinstance(d,dict) else d;print(next(x['id'] for x in m if x['kind']=='human'))")
gap=$(python3 -c "print($secs/$n)")
cd $run/proj
for i in $(seq $n); do teamup send --channel $cid --to $mid --text "$tag $i: a short agent status line for the arrival burst" >/dev/null; sleep $gap; done

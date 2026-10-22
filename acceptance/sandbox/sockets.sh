#!/usr/bin/env bash
# Socket trend (plan §3, upper bound only): every 10 s, inside the sandbox, the number of established Unix stream
# connections whose peer is the core's abstract socket. Usage (inside ns.sh): sockets.sh <out-file>
out=${1:?out}
while :; do
  n=$(ss -x state established 2>/dev/null | grep -c '@teamup-v1')
  printf '{"t":"%s","core_socket_connections":%s}\n' "$(date -u +%FT%TZ)" "$n" >> "$out"
  sleep 10
done

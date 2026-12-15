#!/bin/sh
# Started by /etc/init.d/kmvpn instead of kmvpn itself when block_on_crash
# is off: if kmvpn dies on its own (crash, killed for lack of memory), lift
# the kill switch and restore the DNS until procd starts it again, like the
# apps (the system tears their VPN down when they crash).
#   run-unguarded.sh <config.json>
CONF=$1
KMVPN=${KMVPN:-/usr/bin/kmvpn}
"$KMVPN" run -c "$CONF" &
pid=$!
# procd stops the service with SIGTERM: pass it on, kmvpn cleans up itself
trap 'kill -TERM $pid 2>/dev/null; wait $pid; exit 0' TERM INT
wait $pid
rc=$?
logger -t kmvpn "kmvpn exited unexpectedly (code $rc): kill switch lifted until it restarts"
"$KMVPN" cleanup -c "$CONF" >/dev/null 2>&1
exit $rc

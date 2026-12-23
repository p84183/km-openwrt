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
# "kmvpn cnip update" asks procd to send SIGHUP (reload the list): pass it on
trap 'kill -HUP $pid 2>/dev/null' HUP
while :; do
	wait $pid
	rc=$?
	# a trapped signal also ends "wait": keep waiting while kmvpn runs
	kill -0 $pid 2>/dev/null || break
done
# an update holds the block (DECISIONS D6): leave it, procd restarts kmvpn,
# and kmvpn-upgrade lifts the block itself if none takes over in time
if [ -e /var/run/kmvpn/shutdown ]; then
	logger -t kmvpn "kmvpn exited unexpectedly (code $rc) during an update: kill switch kept"
	exit $rc
fi
logger -t kmvpn "kmvpn exited unexpectedly (code $rc): kill switch lifted until it restarts"
# cleanup checks the owner first: a newer kmvpn that already took over
# (restart overlap) keeps its guard. No direct "nft delete" here, that
# would bypass the check.
"$KMVPN" cleanup -c "$CONF" >/dev/null 2>&1
exit $rc

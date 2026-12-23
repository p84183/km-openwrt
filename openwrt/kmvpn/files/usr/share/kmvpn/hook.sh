#!/bin/sh
# Called by kmvpn:
#   up | down  the tunnel came up / went down
#              Env: DEVICE TUNNEL_IP DNS DNS_SERVER GATEWAY SERVER_IP MODE
#   dns        point dnsmasq at DNS_SERVER (dnsmasq syntax, e.g. 127.0.0.1#53535);
#              an empty DNS_SERVER restores the normal upstream (ISP) DNS.
#              With the kill switch kmvpn sets it once at start and clears it
#              at stop, so reconnecting never falls back to the ISP's DNS.
#              Exits non-zero when the change could not be made, so kmvpn
#              shows it and retries instead of believing dnsmasq moved.
#   flush      clear dnsmasq's cache (the mode changed while connected)

DNSMASQ_SNIPPET=kmvpn.conf

dnsmasq_dirs() {
	ls -d /tmp/dnsmasq.d /tmp/dnsmasq.cfg*.d 2>/dev/null
}

case "$1" in
up)
	logger -t kmvpn "up: $DEVICE ip=$TUNNEL_IP dns=$DNS dns_server=$DNS_SERVER mode=$MODE"
	;;
down)
	logger -t kmvpn "down: $DEVICE"
	;;
dns)
	# on stop, kmvpn (SIGTERM) and "kmvpn cleanup" (init script) both come here:
	# the second one has to wait until the first has restarted dnsmasq, because
	# the kill switch is lifted right after this
	lock /var/lock/kmvpn-dns.lock
	trap 'lock -u /var/lock/kmvpn-dns.lock' EXIT
	changed=0
	fail=0
	want=""
	[ -n "$DNS_SERVER" ] && want=$(printf 'server=%s\nno-resolv' "$DNS_SERVER")
	dirs=$(dnsmasq_dirs)
	# pointing dnsmasq somewhere with nowhere to write it is a failure,
	# not a success: the LAN would keep using the ISP's DNS
	[ -n "$want" ] && [ -z "$dirs" ] && fail=1
	for d in $dirs; do
		f="$d/$DNSMASQ_SNIPPET"
		if [ -n "$want" ]; then
			# rewrite (and restart dnsmasq) only when it changes
			[ "$(cat "$f" 2>/dev/null)" = "$want" ] && continue
			printf '%s\n' "$want" > "$f" || fail=1
			changed=1
		elif [ -f "$f" ]; then
			rm -f "$f" || fail=1
			changed=1
		fi
	done
	if [ "$changed" = 1 ]; then
		logger -t kmvpn "dnsmasq -> ${DNS_SERVER:-normal upstream DNS}"
		/etc/init.d/dnsmasq restart >/dev/null 2>&1 || fail=1
	fi
	exit $fail
	;;
flush)
	# the mode changed while connected: drop the answers made for the old one
	killall -HUP dnsmasq 2>/dev/null
	;;
esac
exit 0

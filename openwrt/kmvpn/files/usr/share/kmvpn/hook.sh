#!/bin/sh
# Called by kmvpn with "up" or "down".
# Env: DEVICE TUNNEL_IP DNS DNS_SERVER GATEWAY SERVER_IP MODE
# DNS_SERVER (dnsmasq syntax, may be empty) is where dnsmasq should forward to.

DNSMASQ_SNIPPET=kmvpn.conf

dnsmasq_dirs() {
	ls -d /tmp/dnsmasq.d /tmp/dnsmasq.cfg*.d 2>/dev/null
}

case "$1" in
up)
	logger -t kmvpn "up: $DEVICE ip=$TUNNEL_IP dns=$DNS dns_server=$DNS_SERVER mode=$MODE"
	if [ -n "$DNS_SERVER" ]; then
		for d in $(dnsmasq_dirs); do
			printf 'server=%s\nno-resolv\n' "$DNS_SERVER" > "$d/$DNSMASQ_SNIPPET"
		done
		/etc/init.d/dnsmasq restart >/dev/null 2>&1
	fi
	;;
down)
	logger -t kmvpn "down: $DEVICE"
	changed=0
	for d in $(dnsmasq_dirs); do
		[ -f "$d/$DNSMASQ_SNIPPET" ] && rm -f "$d/$DNSMASQ_SNIPPET" && changed=1
	done
	[ "$changed" = 1 ] && /etc/init.d/dnsmasq restart >/dev/null 2>&1
	;;
esac
exit 0

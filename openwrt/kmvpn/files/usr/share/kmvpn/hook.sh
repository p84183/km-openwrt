#!/bin/sh
# Called by kmvpn with "up" or "down".
# Env: DEVICE TUNNEL_IP DNS GATEWAY SERVER_IP MODE
. /lib/functions.sh

DNSMASQ_SNIPPET=kmvpn.conf

dnsmasq_dirs() {
	ls -d /tmp/dnsmasq.d /tmp/dnsmasq.cfg*.d 2>/dev/null
}

case "$1" in
up)
	logger -t kmvpn "up: $DEVICE ip=$TUNNEL_IP dns=$DNS mode=$MODE"
	config_load kmvpn
	config_get_bool use_vpn_dns main use_vpn_dns 0
	if [ "$use_vpn_dns" = 1 ] && [ -n "$DNS" ] && [ "$DNS" != "0.0.0.0" ]; then
		for d in $(dnsmasq_dirs); do
			printf 'server=%s\nno-resolv\n' "$DNS" > "$d/$DNSMASQ_SNIPPET"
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

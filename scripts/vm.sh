#!/bin/sh
# Run OpenWrt in a QEMU virtual machine to test kmvpn (macOS Apple Silicon or Linux arm64).
#
#   scripts/vm.sh start 25          boot OpenWrt 25.12 (apk); "24" = 24.10 (ipk)
#   scripts/vm.sh install 25 <pkg>... copy packages into the VM and install them
#   scripts/vm.sh ssh 25 [cmd]      shell (or one command) inside the VM
#   scripts/vm.sh stop 25           power off
#   scripts/vm.sh reset 25          stop and throw the disk away (next start = fresh OpenWrt)
#
# Web UI (LuCI): http://127.0.0.1:8080 for 24, http://127.0.0.1:8081 for 25, user root, no password.
set -e

DIR=${KM_VM_DIR:-$HOME/git/km-openwrt-vm}
cmd=$1 v=$2
[ -n "$cmd" ] && [ -n "$v" ] || { sed -n '2,11p' "$0"; exit 2; }
shift 2

case "$v" in
24) ver=24.10.8; ssh_port=2222; web_port=8080; con_port=4555 ;;
25) ver=25.12.6; ssh_port=2223; web_port=8081; con_port=4556 ;;
*) echo "version must be 24 or 25" >&2; exit 2 ;;
esac
img=$DIR/vm$v.img
pidfile=$DIR/vm$v.pid
base=openwrt-$ver-armsr-armv8-generic-ext4-combined-efi.img

vssh() {
	ssh -p "$ssh_port" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
		-o LogLevel=ERROR -o ConnectTimeout=5 root@127.0.0.1 "$@"
}

running() { [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; }

# console CMD: run a shell command on the serial console (used before the network is set up)
console() {
	python3 - "$con_port" "$1" <<'EOF'
import socket, sys, time
for _ in range(30):
    try:
        s = socket.create_connection(("127.0.0.1", int(sys.argv[1])))
        break
    except OSError:
        time.sleep(1)
else:
    sys.exit("QEMU serial console not reachable")
s.settimeout(1)
def wait_for(token, secs, poke=b""):
    buf, end = b"", time.time() + secs
    while time.time() < end:
        if poke:
            s.sendall(poke)
        try:
            buf += s.recv(65536)
        except socket.timeout:
            pass
        if token in buf:
            return True
    return False
# don't type anything before the console is up: keys sent during boot stop the bootloader
if not wait_for(b"activate this console", 240):
    sys.exit("OpenWrt did not finish booting")
if not wait_for(b"root@", 30, b"\n"):
    sys.exit("no shell prompt on the serial console")
s.sendall(sys.argv[2].encode() + b"; echo CONSOLE''-DONE\n")
if not wait_for(b"CONSOLE-DONE", 60):
    sys.exit("console command did not finish")
EOF
}

case "$cmd" in
start)
	running && { echo "VM $v is already running"; exit 0; }
	command -v qemu-system-aarch64 >/dev/null || { echo "install QEMU first: brew install qemu" >&2; exit 1; }
	mkdir -p "$DIR"
	fresh=0
	if [ ! -f "$img" ]; then
		if [ ! -f "$DIR/$base" ]; then
			echo ">> downloading OpenWrt $ver"
			url=https://downloads.openwrt.org/releases/$ver/targets/armsr/armv8
			curl -fL# -o "$DIR/$base.gz" "$url/$base.gz"
			(cd "$DIR" && curl -fsSL "$url/sha256sums" | grep " \*$base.gz" | shasum -a 256 -c -)
			gunzip -kf "$DIR/$base.gz" 2>/dev/null || true
		fi
		cp "$DIR/$base" "$img"
		fresh=1
	fi
	accel="-accel hvf -cpu host"
	[ "$(uname)" = Linux ] && accel="-accel kvm -cpu host"
	fw=$(ls /opt/homebrew/share/qemu/edk2-aarch64-code.fd /usr/local/share/qemu/edk2-aarch64-code.fd \
		/usr/share/qemu/edk2-aarch64-code.fd /usr/share/AAVMF/AAVMF_CODE.fd 2>/dev/null | head -1)
	echo ">> booting OpenWrt $ver"
	# shellcheck disable=SC2086
	qemu-system-aarch64 -M virt $accel -m 512 -smp 2 -bios "$fw" \
		-drive file="$img",format=raw,if=virtio \
		-netdev user,id=n0,hostfwd=tcp:127.0.0.1:$ssh_port-:22,hostfwd=tcp:127.0.0.1:$web_port-:80 \
		-device virtio-net-pci,netdev=n0 -display none -monitor none \
		-serial tcp:127.0.0.1:$con_port,server,nowait \
		>"$DIR/vm$v.log" 2>&1 </dev/null &
	# not -daemonize: on macOS the forked process loses hvf acceleration
	echo $! >"$pidfile"
	if [ "$fresh" = 1 ]; then
		# the VM has one network card; make it a DHCP client of QEMU so it gets internet
		echo ">> first boot: configuring network"
		console "uci set network.lan.proto=dhcp; uci -q delete network.lan.ipaddr; uci -q delete network.lan.netmask; uci commit network; /etc/init.d/network restart; sleep 5"
	fi
	for i in $(seq 1 24); do vssh true 2>/dev/null && break; sleep 5; done
	vssh 'grep DISTRIB_DESCRIPTION /etc/openwrt_release; ip -4 -o addr show br-lan'
	echo ">> ready: scripts/vm.sh ssh $v    web: http://127.0.0.1:$web_port"
	;;
install)
	[ $# -gt 0 ] || { echo "usage: scripts/vm.sh install $v <package files>" >&2; exit 2; }
	list=
	for f in "$@"; do
		name=$(basename "$f")
		vssh "cat > /tmp/$name" < "$f"
		list="$list /tmp/$name"
	done
	if [ "$v" = 25 ]; then
		# signed build (dist/km-openwrt.pem next to the packages): trust our key
		# like a real router would; otherwise fall back to --allow-untrusted
		key=$(dirname "$1")/km-openwrt.pem untrusted=--allow-untrusted
		if [ -f "$key" ]; then
			vssh "mkdir -p /etc/apk/keys && cat > /etc/apk/keys/km-openwrt.pem" < "$key"
			untrusted=
		fi
		vssh "apk update >/dev/null && apk add $untrusted $list"
	else
		vssh "opkg update >/dev/null && opkg install --force-reinstall $list"
	fi
	;;
ssh)
	vssh "$@"
	;;
stop)
	running || { echo "VM $v is not running"; exit 0; }
	vssh poweroff 2>/dev/null || true
	sleep 5
	running && kill "$(cat "$pidfile")"
	rm -f "$pidfile"
	;;
reset)
	"$0" stop "$v"
	rm -f "$img"
	echo "disk removed; next start boots a fresh OpenWrt $ver"
	;;
*)
	sed -n '2,11p' "$0"; exit 2 ;;
esac

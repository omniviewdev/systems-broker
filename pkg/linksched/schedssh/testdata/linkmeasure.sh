#!/usr/bin/env bash
# Runs the measurements of measure_test.go on an emulated link of 800 ms and 0.9 Mbit/s: builds the
# test static, and runs it as root of a new user, mount and network namespace whose loopback carries
# netem, chrooted into a directory of this user (sshauth wants the owner of every parent to be you or
# root, and the real root is not mapped in a namespace). Needs unshare, ip, tc and chroot; no sudo.
# Arguments go to the test binary, as -test.run MeasureBacklog. DELAY and RATE change the link.
set -euo pipefail
umask 077 # sshauth refuses key and known_hosts files that others can write
here=$(cd "$(dirname "$0")/.." && pwd)
root=${LINKMEASURE_DIR:-$HOME/.cache/linkmeasure/root}
delay=${DELAY:-400ms} rate=${RATE:-900kbit} limit=${LIMIT:-1000} # LIMIT: packets of 1500 bytes in the buffer of the link
mkdir -p "$root/bin" "$root/etc" "$root/home" "$root/tmp"
chmod 700 "$root/home" "$root/tmp"
printf 'root:x:0:0:root:/home:/bin/sh\n' >"$root/etc/passwd"
printf 'root:x:0:\n' >"$root/etc/group"
(cd "$here" && CGO_ENABLED=0 go test -c -tags linkmeasure -o "$root/bin/schedssh.test" .)
chroot=$(command -v chroot || echo /usr/sbin/chroot)
args=$(printf ' %q' "$@") # quoted for the shell of the namespace
# A test changes the rate of the link by writing it (as "5mbit") into /tmp/rate of its root; the
# watcher applies it in the namespace, outside the chroot, and removes the file.
exec unshare -rmn sh -c "ip link set lo up mtu 1500 && ip addr add 10.99.0.1/32 dev lo &&
	ip addr add 10.99.0.2/32 dev lo &&
	ip addr add 10.99.0.3/32 dev lo && ip addr add 10.99.0.4/32 dev lo && tc qdisc add dev lo root netem delay $delay rate $rate limit $limit &&
	{ env -i HOME=/home TMPDIR=/tmp LINKMEASURE=1 $chroot $root /bin/schedssh.test -test.run Measure -test.v -test.timeout 20m$args & } &&
	tp=\$! && while kill -0 \$tp 2>/dev/null; do
		if [ -f $root/tmp/rate ]; then r=\$(cat $root/tmp/rate); rm -f $root/tmp/rate;
			tc qdisc change dev lo root netem delay $delay rate \$r limit $limit; fi; sleep 0.2; done; wait \$tp"

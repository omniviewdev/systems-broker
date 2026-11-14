#!/bin/sh
set -eu
umask 077

# Host keys are generated at container startup, never baked into the image.
mkdir -p /run/sshd /home/broker-test/.ssh
dbus-uuidgen --ensure=/etc/machine-id
chmod 0444 /etc/machine-id
if [ ! -s /etc/ssh/ssh_host_ed25519_key ]; then
    ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key
fi
install -m 0600 -o broker-test -g broker-test /etc/broker-test-key.pub /home/broker-test/.ssh/authorized_keys
chown broker-test:broker-test /home/broker-test/.ssh
chmod 0700 /home/broker-test/.ssh

if [ "${BROKER_TEST_SYSTEMD:-0}" = 1 ]; then
    exec /sbin/init
fi
exec /usr/sbin/sshd -D -e

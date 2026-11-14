FROM debian:bookworm-slim
ENV container=docker

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install --no-install-recommends -y \
       openssh-server systemd systemd-sysv dbus ca-certificates iproute2 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 10001 --shell /bin/sh broker-test \
    && usermod --password '*' broker-test \
    && mkdir -p /run/sshd /etc/ssh/sshd_config.d \
    && rm -f /etc/ssh/ssh_host_* \
    && rm -f /etc/machine-id /var/lib/dbus/machine-id \
    && ln -s /etc/machine-id /var/lib/dbus/machine-id \
    && systemctl enable ssh.service

COPY sshd_config /etc/ssh/sshd_config
COPY entrypoint.sh /usr/local/bin/broker-test-entrypoint
RUN chmod 0755 /usr/local/bin/broker-test-entrypoint

EXPOSE 22
ENTRYPOINT ["/usr/local/bin/broker-test-entrypoint"]

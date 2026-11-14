FROM golang:1.27.4-bookworm

ENV DEBIAN_FRONTEND=noninteractive \
    GOWORK=off \
    GOTOOLCHAIN=local \
    container=docker

RUN apt-get update \
    && apt-get install -y --no-install-recommends systemd systemd-sysv dbus ca-certificates \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/* \
    && systemd-machine-id-setup \
    && mkdir -p /etc/systemd/system \
    && ln -sf /dev/null /etc/systemd/system/getty.target \
    && ln -sf /dev/null /etc/systemd/system/console-getty.service \
    && ln -sf /dev/null /etc/systemd/system/systemd-logind.service

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -mod=readonly -o /opt/broker ./cmd/broker \
    && CGO_ENABLED=0 go test -mod=readonly -tags=integration -c -o /opt/systemd-live.test ./tests/systemd

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]

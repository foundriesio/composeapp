# dockerd for the test environment, with a newer containerd unless CONTAINERD_VERSION is "stock".
# Built by `docker compose` on first start; rebuild with `docker compose build`.
ARG DOCKER_VERSION=29.7.2
# Empty: the stock dockerd; 1: the dockerd with the Foundries patches
ARG DOCKERD_FIO_PATCH=

FROM docker:${DOCKER_VERSION}-dind AS dockerd
FROM ghcr.io/foundriesio/moby:${DOCKER_VERSION}_fio AS dockerd-fio

FROM dockerd${DOCKERD_FIO_PATCH:+-fio}
ARG CONTAINERD_VERSION=2.4.1
ARG TARGETARCH
# Replace the containerd shipped with Docker; dockerd starts the one found on its PATH
RUN [ "${CONTAINERD_VERSION}" = stock ] || \
    wget -qO- https://github.com/containerd/containerd/releases/download/v${CONTAINERD_VERSION}/containerd-static-${CONTAINERD_VERSION}-linux-${TARGETARCH}.tar.gz \
    | tar -xz -C /usr/local

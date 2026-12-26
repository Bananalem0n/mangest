# syntax=docker/dockerfile:1
# mangest in a container: the binary with its page, and the programs it runs
# (Ansible, git and the OpenSSH client).
#
# Build from the repository root:
#   docker build -f deploy/container/Dockerfile -t mangest .
#
# README.md, "Run it in a container", says how to start it and what a
# container does not protect.

# The same bun that CI builds the page with.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.5 AS bun

# The build runs on the machine's own platform and cross-compiles: Go builds
# for another system without an emulator, and the page is the same everywhere.
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
WORKDIR /src
COPY . .
ARG TARGETOS
ARG TARGETARCH
# CGO is off so that the binary is static and does not depend on the C
# library of the image below. scripts/build.sh stays the one place that knows
# how mangest is built.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/root/.bun/install/cache \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH scripts/build.sh

# Ubuntu 24.04 and its Ansible package: the same source as
# deploy/host/install.sh and CI.
FROM ubuntu:24.04
# "ansible" brings the community collections, about 530 MB of an image of
# about 820 MB. "ansible-core" has only the ansible.builtin modules, which is
# all the packs in examples/ use, and gives an image of about 300 MB.
ARG ANSIBLE_PACKAGE=ansible
# tini is process 1: ssh leaves connection processes behind after a run, and
# something must collect them when they end.
RUN apt-get update -q \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends \
        "$ANSIBLE_PACKAGE" git openssh-client ca-certificates tini \
    && rm -rf /var/lib/apt/lists/* \
    # A fixed number, so that a folder mounted from the host can be given to
    # it, and so that Kubernetes can check that the user is not root.
    && groupadd --gid 10001 mangest \
    && useradd --uid 10001 --gid 10001 --home-dir /var/lib/mangest --shell /usr/sbin/nologin mangest \
    && install -d -o mangest -g mangest -m 0750 /var/lib/mangest \
    && install -d -o mangest -g mangest -m 0700 /var/lib/mangest/data
COPY --from=build /src/bin/mangest /opt/mangest/bin/mangest
USER 10001:10001
ENV HOME=/var/lib/mangest
# The whole home, not only the data folder: Ansible keeps ~/.ansible/tmp and
# its ssh control sockets there.
VOLUME ["/var/lib/mangest"]
EXPOSE 8080
# /api/health needs no sign-in. python3 is here because Ansible needs it.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["python3", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/api/health', timeout=4)"]
ENTRYPOINT ["/usr/bin/tini", "--", "/opt/mangest/bin/mangest"]
# Inside a container the port is reached from outside the container's own
# loopback, so mangest must listen on every address. --allow-remote is what
# permits that, and it forces sign-in on every request.
CMD ["--listen", "0.0.0.0:8080", "--data", "/var/lib/mangest/data", "--allow-remote"]

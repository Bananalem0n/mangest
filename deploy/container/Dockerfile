# syntax=docker/dockerfile:1
# mangest in a container: the binary with its page, and the programs it runs
# (Ansible, git and the OpenSSH client).
#
# Build from the repository root:
#   docker build -f deploy/container/Dockerfile -t mangest .
#
# README.md, "Run it in a container", says how to start it and what a
# container does not protect. compose.yaml beside this file starts it with
# more of the container locked down.
#
# The first two stages do what scripts/build.sh does, split so that a change
# to Go code does not build the page again, and a change to the page does not
# download Go modules again. The two must stay in step: the bun version, the
# bun commands, where the page is copied, the build tag and the version stamp.
# deploy/container/test.sh fails when the image has no page or another version.

# The page is the same on every platform, and Go cross-compiles, so both
# stages run on the building machine's own platform, without an emulator.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.5 AS page
WORKDIR /src/web
# The lock file on its own first, so that only a change to it installs the
# packages again.
COPY web/package.json web/bun.lock ./
RUN --mount=type=cache,target=/root/.bun/install/cache \
    bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY VERSION ./
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=page /src/web/dist/ internal/web/dist/
ARG TARGETOS
ARG TARGETARCH
# CGO is off so that the binary is static and does not depend on the C
# library of the image below.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    version=$(tr -d '[:space:]' <VERSION) \
    && [ -n "$version" ] \
    && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
        go build -tags ui -ldflags "-X main.version=$version" -o /out/mangest ./cmd/mangest

# Ansible is Alpine's own package. It is in Alpine's community repository,
# which gets fixes only until the next Alpine release, about every six months:
# raise the version in both stages below when a new one comes out.
#
# The one collection mangest itself needs. It reads Ansible's results as JSON,
# and the callback that prints them left ansible-core for ansible.posix.
# Alpine has it only inside the package of every collection, so it is taken
# from there. It is Python text, the same on every platform.
FROM --platform=$BUILDPLATFORM alpine:3.25 AS posix
RUN apk add --no-cache ansible \
    && mkdir -p /out/ansible_collections/ansible \
    && cp -R /usr/lib/python3*/site-packages/ansible_collections/ansible/posix /out/ansible_collections/ansible/ \
    && apk del --no-cache ansible

FROM alpine:3.25
# "ansible-core" has only the ansible.builtin modules, which is all the packs
# in examples/ use. "ansible" adds the community collections.
ARG ANSIBLE_PACKAGE=ansible-core
# tini is process 1: ssh leaves connection processes behind after a run, and
# something must collect them when they end.
#
# !pyc leaves out Python's compiled files. That makes the image smaller, and
# each start of Ansible slower, because it compiles its code again. Remove
# !pyc to turn that round.
RUN apk add --no-cache \
        "$ANSIBLE_PACKAGE" git openssh-client-default ca-certificates tini '!pyc' \
    # A fixed number, so that a folder mounted from the host can be given to
    # it, and so that Kubernetes can check that the user is not root.
    && addgroup -g 10001 mangest \
    && adduser -D -H -u 10001 -G mangest -h /var/lib/mangest -s /sbin/nologin mangest \
    && install -d -o mangest -g mangest -m 0750 /var/lib/mangest \
    && install -d -o mangest -g mangest -m 0700 /var/lib/mangest/data
COPY --from=posix /out/ /usr/share/ansible/collections/
COPY --from=build /out/mangest /opt/mangest/bin/mangest
USER 10001:10001
ENV HOME=/var/lib/mangest
# The whole home, not only the data folder: Ansible keeps ~/.ansible/tmp, its
# ssh control sockets and any collections you install there.
VOLUME ["/var/lib/mangest"]
EXPOSE 8080
# /api/health needs no sign-in. It starts Ansible to read its version, which
# takes seconds on a slow machine, so the time limit is generous. wget is part
# of the base image. compose.yaml has the same command.
HEALTHCHECK --interval=30s --timeout=10s --start-period=20s --retries=3 \
    CMD ["wget", "-q", "-T", "9", "-O", "/dev/null", "http://127.0.0.1:8080/api/health"]
ENTRYPOINT ["/sbin/tini", "--", "/opt/mangest/bin/mangest"]
# Inside a container the port is reached from outside the container's own
# loopback, so mangest must listen on every address. --allow-remote is what
# permits that, and it forces sign-in on every request.
CMD ["--listen", "0.0.0.0:8080", "--data", "/var/lib/mangest/data", "--allow-remote"]

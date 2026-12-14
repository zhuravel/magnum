# The image of `make test-linux` (scripts/test-linux.sh): Ubuntu 26.04, the server's release, with what the gate
# needs and nothing of this machine: Go and golangci-lint at the versions mise.toml pins (build args), each download
# checked against the SHA-256 the script pins next to its version before it is unpacked, git, make, the
# procps ps and lsof the process-table code reads, zsh and bash for the shells' tests, and a user of the server's
# shape (magnum, uid 1001, home /home/magnum, login shell bash) the tests run as, never root (root reads a file of
# mode 0000, which tests of an unreadable file count on failing). The worktree is not in the image: the script
# streams it into each container.
FROM ubuntu:26.04

ARG GO_VERSION
ARG GO_SHA256_AMD64
ARG GO_SHA256_ARM64
ARG GOLANGCI_LINT_VERSION
ARG GOLANGCI_LINT_SHA256_AMD64
ARG GOLANGCI_LINT_SHA256_ARM64
ARG TARGETARCH

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates curl git make procps lsof tar gzip zsh bash tzdata util-linux sqlite3 \
 && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) go_sum="$GO_SHA256_AMD64" lint_sum="$GOLANGCI_LINT_SHA256_AMD64" ;; \
      arm64) go_sum="$GO_SHA256_ARM64" lint_sum="$GOLANGCI_LINT_SHA256_ARM64" ;; \
      *) echo "no SHA-256 pin for the architecture $TARGETARCH"; exit 1 ;; \
    esac; \
    [ -n "$go_sum" ] && [ -n "$lint_sum" ] || { echo "no SHA-256 pin for $TARGETARCH (build args)"; exit 1; }; \
    lint="golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${TARGETARCH}"; \
    curl -fsSLo /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    curl -fsSLo /tmp/lint.tar.gz "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}/${lint}.tar.gz"; \
    printf '%s  %s\n' "$go_sum" /tmp/go.tar.gz "$lint_sum" /tmp/lint.tar.gz | sha256sum --strict -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    tar -C /usr/local/bin --strip-components=1 -xzf /tmp/lint.tar.gz "${lint}/golangci-lint"; \
    rm /tmp/go.tar.gz /tmp/lint.tar.gz

RUN useradd --uid 1001 --create-home --home-dir /home/magnum --shell /bin/bash magnum \
 && mkdir -p /home/magnum/.cache /home/magnum/src \
 && chown -R magnum:magnum /home/magnum

USER magnum
WORKDIR /home/magnum/src
ENV PATH=/usr/local/go/bin:/home/magnum/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    GOCACHE=/home/magnum/.cache/go-build \
    GOMODCACHE=/home/magnum/.cache/gomod \
    GOLANGCI_LINT_CACHE=/home/magnum/.cache/golangci-lint \
    GOTOOLCHAIN=local \
    LANG=C.UTF-8

#!/bin/sh
# test-linux: magnum's gate on Linux, in an Ubuntu 26.04 container (Docker, OrbStack on a Mac), for `make
# test-linux`. It builds the image of scripts/test-linux.Dockerfile with the Go and golangci-lint versions mise.toml
# pins, streams this checkout's files (tracked, and new ones git does not ignore, as they are now: uncommitted
# changes included) into a fresh container, commits them there to a throwaway repository (the gate greps and lists
# tracked files), and runs `make $LINUX_TARGET` (default gate) in it as an unprivileged user. The modules and the
# build cache stay in the volume "$LINUX_IMAGE-cache" between runs. The container is removed when it ends (--rm), on
# an interrupt too; nothing of this machine but the checkout's files goes in, and nothing comes out but the output.
# SHELL and XDG_RUNTIME_DIR are set as a GitHub runner and a systemd login set them (the directory itself is absent).
#
# Environment: LINUX_IMAGE (default magnum-test-linux: the image, its containers and its cache volume are named after
# it), LINUX_TARGET (default gate; test-race works too), and TEST_PKGS, TESTFLAGS, PKGS and TEST_P, passed to make
# when set. The Makefile runs it under the gate lock (it loads the machine like a gate).
set -eu

image="${LINUX_IMAGE:-magnum-test-linux}"
target="${LINUX_TARGET:-gate}"
cd "$(git rev-parse --show-toplevel)"

command -v docker >/dev/null 2>&1 || { echo "test-linux: docker is not on PATH (install OrbStack or Docker)"; exit 1; }
go_version="$(sed -n 's/^go = "\(.*\)"$/\1/p' mise.toml)"
lint_version="$(sed -n 's/^golangci-lint = "\(.*\)"$/\1/p' mise.toml)"
[ -n "$go_version" ] && [ -n "$lint_version" ] || { echo "test-linux: mise.toml pins no go or golangci-lint"; exit 1; }

# The SHA-256 of each download the image makes, next to its version, for both architectures: Go's from
# https://go.dev/dl/?mode=json, golangci-lint's from its release's checksums file. The Dockerfile checks each download
# against its pin. A version mise.toml pins with no line here stops the run: add its sums when you change the pin.
pins='
go            1.27.4 amd64 7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840
go            1.27.4 arm64 3392582988a273a87ab5043ee1b2c9c17a2c3c00580bf9326c47a2e0aaaeac92
golangci-lint 2.15.0 amd64 9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea
golangci-lint 2.15.0 arm64 b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998
'
pin() { printf '%s\n' "$pins" | awk -v t="$1" -v v="$2" -v a="$3" '$1 == t && $2 == v && $3 == a { print $4 }'; }
go_amd64="$(pin go "$go_version" amd64)" go_arm64="$(pin go "$go_version" arm64)"
lint_amd64="$(pin golangci-lint "$lint_version" amd64)" lint_arm64="$(pin golangci-lint "$lint_version" arm64)"
[ -n "$go_amd64" ] && [ -n "$go_arm64" ] && [ -n "$lint_amd64" ] && [ -n "$lint_arm64" ] || {
  echo "test-linux: scripts/test-linux.sh pins no SHA-256 for go $go_version or golangci-lint $lint_version: add their sums"
  exit 1
}

# The image is built again only when the Dockerfile, a pinned version or a pinned sum changed (its label holds them):
# a build whose image is current still asks the registry for the base image, which can hang offline or behind a busy
# builder.
sums="$(printf '%s' "$go_amd64$go_arm64$lint_amd64$lint_arm64" | git hash-object --stdin | cut -c1-12)"
key="$(git hash-object scripts/test-linux.Dockerfile)-go$go_version-lint$lint_version-$sums"
if [ "$(docker image inspect -f '{{ index .Config.Labels "magnum.test-linux" }}' "$image" 2>/dev/null)" != "$key" ]; then
  docker build --quiet --build-arg "GO_VERSION=$go_version" --build-arg "GOLANGCI_LINT_VERSION=$lint_version" \
    --build-arg "GO_SHA256_AMD64=$go_amd64" --build-arg "GO_SHA256_ARM64=$go_arm64" \
    --build-arg "GOLANGCI_LINT_SHA256_AMD64=$lint_amd64" --build-arg "GOLANGCI_LINT_SHA256_ARM64=$lint_arm64" \
    --label "magnum.test-linux=$key" -t "$image" -f scripts/test-linux.Dockerfile scripts >/dev/null
fi

args=""
for k in TEST_PKGS TESTFLAGS PKGS TEST_P; do
  eval "v=\${$k-}"
  if [ -n "$v" ]; then args="$args $k=$(printf '%s' "$v" | sed "s/'/'\\\\''/g; s/^/'/; s/\$/'/")"; fi
done

# The files as they are now; a tracked file deleted in the worktree is left out.
git ls-files -z --cached --others --exclude-standard |
  xargs -0 sh -c 'for f; do [ -f "$f" ] && printf "%s\0" "$f"; done; exit 0' sh |
  COPYFILE_DISABLE=1 tar --null -T - -cf - |
  docker run --rm -i --name "$image-$$" -v "$image-cache:/home/magnum/.cache" -e TZ= \
    -e SHELL=/bin/bash -e XDG_RUNTIME_DIR=/run/user/1001 "$image" sh -c '
    set -eu
    tar --warning=no-unknown-keyword -xf -
    git init -q && git add -A && git -c user.name=test-linux -c user.email=test-linux@example.com commit -qm "test-linux" --no-verify
    echo "test-linux: $(. /etc/os-release && echo "$PRETTY_NAME"), $(go version), $(uname -m)"
    eval "exec make --no-print-directory '"$target"' $0"' "$args"

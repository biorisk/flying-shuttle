#!/usr/bin/env bash
# Install and run Flying Shuttle (in-process MLX via cgo; no Python required).
#
# Usage:  ./start.sh            # install, then run in the foreground
#         ./start.sh --no-build # skip installing, just run shuttle
#         SHUTTLE_ADDR=:8090 ./start.sh
set -euo pipefail

cd "$(dirname "$0")"

if [[ "${1:-}" != "--no-build" ]]; then
	echo "start.sh: installing…" >&2
	go tool templ generate >/dev/null
	go install ./cmd/shuttle
else
	shift || true
fi

exec shuttle "$@"

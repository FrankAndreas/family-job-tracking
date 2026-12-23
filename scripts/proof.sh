#!/usr/bin/env bash
# The whole proof of the Go backend against the Python one, in one go: test parity, then the contract check and the
# memory measurement side by side on one build of both images. Takes a few minutes.
#   scripts/proof.sh
# PYTHON, KEEP: see scripts/proof-setup.sh. Exit status: not 0 when parity, the contract or the measurement fails.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
"$root/scripts/test-parity.sh"

py="family-jobs-proof-$$-python" go="family-jobs-proof-$$-go" out="$(mktemp)"
cleanup() { docker rmi "$py" "$go" >/dev/null 2>&1 || true; rm -f "$out"; }
trap cleanup EXIT
trap 'exit 130' INT TERM
for image in "$py $root/backend" "$go $root/backend-go"; do
    free="$(df -Pk "$(docker info -f '{{.DockerRootDir}}')" | awk 'NR == 2 { print $4 }')"
    [ "$free" -ge $((3 * 1024 * 1024)) ] || { echo "BLOCKED: less than 3 GB free for Docker" >&2; exit 4; }
    read -r name folder <<<"$image"
    docker build -q -t "$name" "$folder" >/dev/null
done

memory=0 contract=0
PY_IMAGE="$py" GO_IMAGE="$go" "$root/scripts/measure-memory.sh" >"$out" 2>&1 &
measuring=$!
PY_IMAGE="$py" GO_IMAGE="$go" "$root/scripts/contract-check.sh" || contract=$?
wait "$measuring" || memory=$?
echo "== Memory"
cat "$out"
echo "== parity ok, contract: exit $contract, memory: exit $memory"
[ "$contract" = 0 ] && [ "$memory" = 0 ]

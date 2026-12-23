# Shared by contract-check.sh and measure-memory.sh (sourced, after `set -euo pipefail`, `prefix=...` and `net=...`):
# both images, a network that leads nowhere (--internal, no published port), a temporary folder, a certificate of the
# proof's own and the container of the stand-ins (the family hub, Resend, web pages; scripts/contract_stack.py).
# Everything is removed at the end, by name; with KEEP set, the logs are copied there first.
# PYTHON: the Python for the driver, with the backend's and the tests' packages (default venv/bin/python); PY_IMAGE,
# GO_IMAGE: images to use instead of building them (built ones are removed at the end).
# Sets root, python, py_image, go_image and tmp; exports PROOF_NET.
# From the budget's backend-go, c6e67bc.
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python="${PYTHON:-$root/venv/bin/python}"
if ! command -v "$python" >/dev/null; then
    echo "No Python at $python. Set PYTHON to one with backend/requirements.txt and tests/requirements.txt, or make" \
        "venv/ as README.md says." >&2
    exit 1
fi
python="$(realpath -s "$(command -v "$python")")"
tmp="" built=()
export PROOF_NET="$net"

cleanup() {
    docker rm -f "$prefix-py" "$prefix-go" "$prefix-fakes" >/dev/null 2>&1 || true
    docker network rm "$prefix" >/dev/null 2>&1 || true
    if [ "${#built[@]}" -gt 0 ]; then docker rmi "${built[@]}" >/dev/null 2>&1 || true; fi
    if [ -n "$tmp" ]; then
        if [ -n "${KEEP:-}" ]; then mkdir -p "$KEEP" && cp "$tmp"/*.log "$KEEP" 2>/dev/null || true; fi
        rm -rf "$tmp"
    fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# Under 3 GB free where Docker keeps its images, nothing is built
room() {
    local free
    free="$(df -Pk "$(docker info -f '{{.DockerRootDir}}')" | awk 'NR == 2 { print $4 }')"
    if [ "$free" -lt $((3 * 1024 * 1024)) ]; then
        echo "BLOCKED: less than 3 GB free for Docker" >&2
        exit 4
    fi
}

py_image="${PY_IMAGE:-}" go_image="${GO_IMAGE:-}"
if [ -z "$py_image" ]; then
    room
    py_image="$prefix-python"
    built+=("$py_image")
    docker build -q -t "$py_image" "$root/backend" >/dev/null
fi
if [ -z "$go_image" ]; then
    room
    go_image="$prefix-go"
    built+=("$go_image")
    docker build -q -t "$go_image" "$root/backend-go" >/dev/null
fi

tmp="$(mktemp -d)"
mkdir -p "$tmp/fakes"
"$python" -B "$root/scripts/contract_stack.py" certificate "$tmp/fakes"
docker network create --internal --ipv6 --subnet "3abc:7:$net::/64" "$prefix" >/dev/null
docker run -d --name "$prefix-fakes" --network "$prefix" --ip6 "3abc:7:$net::10" \
    --network-alias hub --network-alias api.resend.com --network-alias intern.example.com \
    --user 0 -e PYTHONDONTWRITEBYTECODE=1 -e PYTHONUNBUFFERED=1 -e PROOF_NET="$net" \
    -v "$root/scripts:/proof:ro" -v "$tmp/fakes:/fakes:ro" \
    "$py_image" python /proof/contract_stack.py fakes /fakes >/dev/null
fakes_address="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$prefix-fakes")"
for _ in $(seq 1 100); do
    if (exec 3<>"/dev/tcp/$fakes_address/8086") 2>/dev/null; then break; fi
    sleep 0.1
done

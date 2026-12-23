#!/usr/bin/env bash
# The contract check of the Go backend: both backends run in their own images (the Python one from backend/Dockerfile,
# so Python's version and the packages are the NAS's), with docker-compose.yml's settings, and get the same requests;
# scripts/contract_session.py says what is done, scripts/contract_stack.py what is compared and allowed.
#   scripts/contract-check.sh
# PYTHON, PY_IMAGE, GO_IMAGE, KEEP: see scripts/proof-setup.sh; ONLY: some of session,swapped,crossover.
#
# Nothing goes to another server: the hub, Resend and the pages behind suggested links are stand-ins in a Docker network
# without a way out, where api.resend.com is the stand-in's name, with a certificate only these containers trust. All
# data is invented, in a temporary folder that is removed at the end with the containers, the network and the images.
# Needs openssl and pdftoppm. Exit status 3: something differs, or a route or refusal was not met.
# From the budget's backend-go, c6e67bc.
set -euo pipefail

prefix="family-jobs-proof-$$" net=1
# shellcheck source=scripts/proof-setup.sh
source "$(dirname "${BASH_SOURCE[0]}")/proof-setup.sh"

status=0
"$python" -u -B "$root/scripts/contract_session.py" --prefix "$prefix" --network "$prefix" --tmp "$tmp" \
    --python-image "$py_image" --go-image "$go_image" ${ONLY:+--only "$ONLY"} || status=$?

echo "== The logs"
secrets='inbound-secret-invented|re_invented_key|(tok|cf)-(Anna|Ben|Lia|Rudi|Vera|Nobody)'
addresses='[A-Za-z0-9.+-]+@[A-Za-z0-9.-]*example\.(ch|com|org|net)'
for log in "$tmp/py.log" "$tmp/go.log"; do
    [ -f "$log" ] || continue
    echo "$(basename "$log"): $(wc -l <"$log") lines, $(grep -cE "$secrets" "$log" || true) with a secret," \
        "$(grep -cE "$addresses" "$log" || true) with an address"
    if grep -qE "$secrets" "$log"; then
        grep -E "$secrets" "$log" | head -3 >&2
        status=3
    fi
done
echo "The Go backend's warnings and errors (each once):"
grep -E ' (WARN|ERROR) |level=(WARN|ERROR)' "$tmp/go.log" 2>/dev/null \
    | sed -E 's/^[0-9/ T:.+-]+//; s/^time=[^ ]+ //' | sed -E 's/[0-9]+/N/g' | sort | uniq -c | sed 's/^/  /' \
    | cut -c1-220 || true

if [ "$status" = 0 ]; then echo "contract ok"; else echo "contract check failed" >&2; fi
exit "$status"

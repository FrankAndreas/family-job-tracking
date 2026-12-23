#!/usr/bin/env bash
# Checks that every Python backend test has a Go counterpart: for each `def test_foo_bar` in tests/test_*.py, also in a
# class, a Go `func TestFooBar` somewhere in backend-go (letter case aside, for Go's initialisms), or a line in
# backend-go/parity-exceptions.txt, which is one of
#   tests/<file>.py::<test> = <TestName>   the Go test has this other name (it must exist)
#   tests/<file>.py::<test>  <reason>      there is none, and why
# A test of a class is tests/<file>.py::<Class>::<test>. One Go test stands for one Python test: where two Python tests
# have the same name, all but one need a line. Parametrised tests count once (one def), so pytest collects more. A line
# that is no longer needed fails too.
#   scripts/test-parity.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exceptions="$root/backend-go/parity-exceptions.txt"

# test_foo_bar -> TestFooBar
go_name() {
    local name="${1#test_}" out="Test" part parts
    IFS=_ read -ra parts <<<"$name"
    for part in "${parts[@]}"; do
        out+="${part^}"
    done
    printf '%s\n' "$out"
}

# The tests of one file, as pytest names them: test, or Class::test
python_tests() {
    awk '/^class / { class = $2; sub(/[(:].*/, "", class); next }
         /^(async )?def / { class = "" }
         match($0, /^(    )?(async )?def test_[A-Za-z0-9_]+/) {
             name = substr($0, RSTART, RLENGTH); sub(/.*def /, "", name)
             if ($0 ~ /^    /) { if (class != "") print class "::" name } else print name
         }' "$1"
}

# A test that is skipped or not built proves nothing. Two things are no such test: notAsRoot's skip for root, who may
# write everywhere (CI and scripts/go-dev.sh run as a user), and a build tag on a file that holds no test (mailparse's
# time limit under the race detector).
skips="$(grep -rnE '\.Skip(f|Now)?\(' "$root/backend-go" --include='*_test.go' \
    | grep -vE 'inbound_test\.go:[0-9]+:[[:space:]]*t\.Skip\("root writes into every folder"\)$' || true)"
tagged="$(grep -rlE '^//go:build|^// \+build' "$root/backend-go" --include='*_test.go' \
    | xargs -r grep -lE '^func (Test|Fuzz|Example)' || true)"
if [ -n "$skips$tagged" ]; then
    printf '%s\n' "$skips" "$tagged" >&2
    echo "a Go test is skipped, or built only sometimes (see above)" >&2
    exit 1
fi
if find "$root/backend-go" -name '*_test.go' | sed 's/_test\.go$//' \
    | grep -E '/[._][^/]*$|/testdata/|_(linux|windows|darwin|freebsd|amd64|arm64|arm|386)$'; then
    echo "a Go test file is never built, or only on some systems (see above)" >&2
    exit 1
fi
go_tests="$(grep -rhoE '^func Test[A-Za-z0-9_]+\(t \*testing\.T\)' "$root/backend-go" --include='*_test.go' \
    | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u)"

problems=0
problem() {
    echo "$1"
    problems=$((problems + 1))
}

declare -A python=() other_name=() without=() covered=() named=()
ids=()
for file in "$root"/tests/test_*.py; do
    while read -r test; do
        id="tests/$(basename "$file")::$test"
        python[$id]=1
        ids+=("$id")
        name="$(go_name "${test##*::}")"
        named[${name,,}]=$((${named[${name,,}]:-0} + 1))
    done < <(python_tests "$file")
done
if [ "${#ids[@]}" -eq 0 ]; then
    echo "no Python tests found in $root/tests" >&2
    exit 1
fi

while read -r id rest; do
    case "$id" in '' | '#'*) continue ;; esac
    if [ -n "${other_name[$id]:-}${without[$id]:-}" ]; then
        problem "listed twice: $id"
    elif [ -z "${python[$id]:-}" ]; then
        problem "stale line: $id (no such Python test)"
    elif [[ "$rest" == "= "* ]]; then
        other_name[$id]="${rest#= }"
    elif [ -n "$rest" ]; then
        without[$id]="$rest"
    else
        problem "no reason: $id"
    fi
done <"$exceptions"

for id in "${ids[@]}"; do
    name="$(go_name "${id##*::}")"
    if [ -n "${other_name[$id]:-}" ]; then
        grep -qxF "${other_name[$id]}" <<<"$go_tests" || problem "missing: $id (no Go ${other_name[$id]})"
    elif [ -n "${without[$id]:-}" ]; then
        # Where another Python test has the name, the Go test of that name is the other one's
        if [ "${named[${name,,}]}" -eq 1 ] && grep -qixF "$name" <<<"$go_tests"; then
            problem "needless line: $id (there is a Go $name)"
        fi
    elif grep -qixF "$name" <<<"$go_tests"; then
        if [ -n "${covered[$name]:-}" ]; then
            problem "one Go $name for two Python tests: ${covered[$name]} and $id"
        else
            covered[$name]="$id"
        fi
    else
        problem "missing: $id (no Go $name, and no line in parity-exceptions.txt)"
    fi
done

if [ "$problems" -gt 0 ]; then
    echo "$problems problem(s); ${#ids[@]} Python tests checked" >&2
    exit 1
fi
echo "parity ok: ${#ids[@]} Python tests (${#other_name[@]} under another name, ${#without[@]} without a Go test)"

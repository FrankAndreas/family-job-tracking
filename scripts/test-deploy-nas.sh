#!/usr/bin/env bash
# Tests scripts/deploy-nas.sh without a NAS: a folder stands in for it, "ssh" and "sudo" are stand-ins that run the
# commands here, and nas-update.sh is one that notes how it was called. No container is started. Needs docker compose.
#   scripts/test-deploy-nas.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
nas="$tmp/nas"
repo="$tmp/repo"
mkdir -p "$tmp/bin" "$repo/scripts"

cat > "$tmp/bin/ssh" <<'EOS'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do
    case "$1" in -O) exit 0 ;; -o) shift 2 ;; -t) shift ;; *) break ;; esac
done
shift    # the host
exec sh -c "$*"
EOS
cat > "$tmp/bin/sudo" <<'EOS'
#!/usr/bin/env bash
[ "$1 $2 $3 $4" = "-k -S -p " ] || { echo "sudo: unexpected $*" >&2; exit 1; }
IFS= read -r password && [ "$password" = invented ] || exit 1
shift 4
exec "$@"
EOS
chmod +x "$tmp/bin/ssh" "$tmp/bin/sudo"

cp "$root/scripts/deploy-nas.sh" "$repo/scripts/"
cat > "$repo/scripts/nas-update.sh" <<'EOS'
#!/usr/bin/env bash
echo "$*" >> "$(dirname "$0")/calls"
[ ! -e "$(dirname "$0")/fail" ]
EOS
chmod +x "$repo/scripts/nas-update.sh"
commit() { git -C "$repo" add -A && git -C "$repo" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m "$1" && git -C "$repo" update-ref refs/remotes/origin/main HEAD; }
git init -q "$repo"

set_up() { # the NAS has the update script and a compose file with a setting of its own
    rm -rf "$nas"
    mkdir "$nas"
    cp "$root/docker-compose.yml" "$repo/"
    commit "$1"
    cp "$repo/scripts/nas-update.sh" "$nas/"
    { echo "# my own line"; without_build; } > "$nas/compose.yaml"
    echo "PUID=1031" > "$nas/.env"
    cp "$nas/compose.yaml" "$tmp/before"
}
without_build() { awk '/^    build:/ { skip = 1; next } skip && /^      / { next } { skip = 0; print }' "$root/docker-compose.yml"; }
deploy() { # <answers> [option]...
    local answers=$1
    shift
    code=0
    printf "$answers" | PATH="$tmp/bin:$PATH" NAS_HOST=nas NAS_DIR="$nas" NAS_PASS_CMD="echo invented" \
        "$repo/scripts/deploy-nas.sh" "$@" > "$tmp/output" 2>&1 || code=$?
}
failed=0
same() { if [ "$2" = "$3" ]; then echo "   ok: $1"; else echo "   FAIL: $1: $2, not $3"; failed=1; sed 's/^/   | /' "$tmp/output"; fi; }
says() { same "says \"$1\"" "$(grep -cF -- "$1" "$tmp/output" | sed 's/^[1-9].*/yes/')" yes; }
calls() { cat "$nas/calls" 2>/dev/null || true; }
file_is() { same "the compose file is $1" "$(cat "$nas/compose.yaml")" "$2"; }
kept() { find "$nas" -name 'compose.yaml.before-*'; }

echo "== replaced"
set_up replaced
deploy 'y\n'
same "exit code" "$code" 0
says "-# my own line"
file_is "the repository's without build" "$(without_build)"
same "no build part" "$(grep -c 'build:' "$nas/compose.yaml" || true)" 0
same "the old one is kept" "$(cat "$(kept)")" "$(cat "$tmp/before")"
same "the update makes the containers anew" "$(calls)" "--force $nas"
same ".env" "$(cat "$nas/.env")" "PUID=1031"
echo "== the next time"
rm "$nas/calls"
deploy ''
same "exit code" "$code" 0
says "compose.yaml: unchanged"
same "a normal update" "$(calls)" "$nas"

echo "== declined"
set_up declined
deploy 'n\n'
same "exit code" "$code" 0
file_is "as before" "$(cat "$tmp/before")"
same "a normal update" "$(calls)" "$nas"

echo "== --yes leaves it alone"
set_up yes
deploy '' --yes
same "exit code" "$code" 0
says "stays as it is"
file_is "as before" "$(cat "$tmp/before")"

echo "== a file Docker refuses"
set_up refused
echo "nonsense: true" >> "$repo/docker-compose.yml"
commit nonsense
deploy 'y\n'
same "exit code" "$code" 1
says "was not replaced"
file_is "as before" "$(cat "$tmp/before")"
same "nothing was updated" "$(calls)" ""

echo "== the update fails"
set_up fails
touch "$nas/fail"
deploy 'y\n'
same "exit code" "$code" 1
says "sudo cp -p $(basename "$(kept)") compose.yaml"
rm "$nas/fail" "$nas/calls"
deploy ''
same "the next time: exit code" "$code" 0
same "the next time: makes the containers anew after all" "$(calls)" "--force $nas"

echo "== no compose file"
set_up none
rm "$nas/compose.yaml"
deploy ''
same "exit code" "$code" 1
says "No compose file"

if [ "$failed" = 0 ]; then echo "deploy-nas ok"; else echo "deploy-nas: a check failed" >&2; exit 1; fi

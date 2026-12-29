#!/bin/bash
# Deploy Family Job Tracking to the NAS from this machine, over SSH.
#
# Updates nas-update.sh and the compose file on the NAS (showing a diff and asking
# first), then runs nas-update.sh there to install the latest images right away
# instead of waiting for the nightly task, and shows the result.
#
# Usage:   scripts/deploy-nas.sh [--yes] [--force]
# Config:  .deploy.env in the repository root (gitignored, see .deploy.env.example),
#          or environment variables, which take precedence:
#          NAS_HOST      SSH target (user@host or an alias from ~/.ssh/config), required
#          NAS_DIR       app folder on the NAS (default: /volume1/docker/family-jobs)
#          NAS_PASS_CMD  optional command printing the NAS password (first line used),
#                        e.g. "pass show nas"; it is piped straight to ssh and sudo
# Options: --yes     don't ask for confirmation; a compose file that differs is
#                    left alone then, as it may hold settings of its own
#          --force   restart the app even if no new image was published
#                    (e.g. after editing .env on the NAS)
#
# The compose file is the repository's docker-compose.yml without its "build:"
# parts (there is no source code on the NAS). What is special about an
# installation belongs in the .env on the NAS, which is never copied or shown.

set -euo pipefail

ASSUME_YES=0
FORCE=""
for arg in "$@"; do
    case "$arg" in
        --yes|-y) ASSUME_YES=1 ;;
        --force) FORCE="--force" ;;
        -h|--help) sed -n '2,24p' "$0"; exit 0 ;;
        *) echo "Unknown option: $arg" >&2; exit 2 ;;
    esac
done

REPO_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_DIR"

# Read KEY=VALUE lines from .deploy.env without executing it; environment wins
if [ -f .deploy.env ]; then
    while IFS='=' read -r key value; do
        case "$key" in
            NAS_HOST|NAS_DIR|NAS_PASS_CMD)
                value="${value%\"}"; value="${value#\"}"; value="${value%\'}"; value="${value#\'}"
                [ -z "${!key:-}" ] && printf -v "$key" '%s' "$value" ;;
        esac
    done < <(grep -E '^[A-Z_]+=' .deploy.env)
fi
NAS_DIR="${NAS_DIR:-/volume1/docker/family-jobs}"
NAS_PASS_CMD="${NAS_PASS_CMD:-}"
[ -n "${NAS_HOST:-}" ] || { echo "Set NAS_HOST in .deploy.env (see .deploy.env.example) or the environment" >&2; exit 2; }

confirm() {
    [ "$ASSUME_YES" -eq 1 ] && return 0
    read -r -p "$1 [y/N] " answer
    [[ "$answer" =~ ^[Yy]$ ]]
}

# One SSH connection for all commands, so the password is needed only once
WORK_DIR=$(mktemp -d)
SSH_OPTS=(-o ControlMaster=auto -o "ControlPath=$WORK_DIR/cm-%C" -o ControlPersist=60)
cleanup() {
    ssh "${SSH_OPTS[@]}" -O exit "$NAS_HOST" 2>/dev/null || true
    rm -rf "$WORK_DIR"
}
trap cleanup EXIT

if [ -n "$NAS_PASS_CMD" ]; then
    # ssh asks this helper for the password; it holds the command, never the password.
    # Host key questions are refused: confirm a new NAS's key once with a manual `ssh`.
    cat > "$WORK_DIR/askpass" <<EOF
#!/bin/bash
case "\$1" in
    *yes/no*|*fingerprint*) echo "Unknown host key: connect once with 'ssh $NAS_HOST' to verify it" >&2; echo no ;;
    *) $NAS_PASS_CMD | head -n1 ;;
esac
EOF
    chmod 700 "$WORK_DIR/askpass"
    export SSH_ASKPASS="$WORK_DIR/askpass" SSH_ASKPASS_REQUIRE=force
fi

nas() { ssh "${SSH_OPTS[@]}" "$NAS_HOST" "$@"; }

# Run a command with sudo on the NAS. With NAS_PASS_CMD the password is piped to
# `sudo -k -S`, which always reads it, so it can never reach the command itself.
nas_sudo() {
    if [ -n "$NAS_PASS_CMD" ]; then
        bash -c "$NAS_PASS_CMD" | head -n1 | nas "sudo -k -S -p '' $1"
    else
        ssh -t "${SSH_OPTS[@]}" "$NAS_HOST" "sudo $1"
    fi
}

if ! git diff --quiet HEAD -- scripts/nas-update.sh \
    || [ "$(git rev-parse HEAD)" != "$(git rev-parse origin/main 2>/dev/null)" ]; then
    echo "Note: deploying files that differ from origin/main (uncommitted changes or another branch)."
    confirm "Continue anyway?" || exit 1
fi

echo "Connecting to $NAS_HOST ..."
nas true || { echo "Cannot log in to $NAS_HOST (host key, password or network; see the ssh error above)" >&2; exit 1; }
nas "test -d '$NAS_DIR'" || { echo "Folder $NAS_DIR not found on $NAS_HOST" >&2; exit 1; }

# Upload a file if it changed: copy it to a temporary file as the SSH user, then
# move it into place with sudo (the app folder usually belongs to root)
upload_if_changed() {
    local local_file=$1 name=$2 mode=$3 remote_tmp
    if nas "cat '$NAS_DIR/$name' 2>/dev/null" | diff -u --label "NAS: $name" --label "local: $name" - "$local_file"; then
        echo "$name: unchanged"
        return 1
    fi
    confirm "Upload the changes to $name above?" || { echo "Aborted." >&2; exit 1; }
    # A fresh private file (mktemp), not a guessable /tmp name another NAS account could prepare
    remote_tmp=$(nas "mktemp /tmp/deploy-nas.XXXXXXXX")
    nas "cat > '$remote_tmp'" < "$local_file"
    nas_sudo "install -m $mode '$remote_tmp' '$NAS_DIR/$name'" && nas "rm -f '$remote_tmp'"
    echo "$name: uploaded"
}

# Bring the compose file on the NAS up to date with the repository's. The old one is kept as <name>.before-<time>.
# Sets compose_name, and compose_backup if the file was replaced. $unapplied marks a new file until an update used it
unapplied=.compose-file-not-applied
compose_backup=""
update_compose_file() {
    local new=$WORK_DIR/compose.new old=$WORK_DIR/compose.old remote_tmp stamp
    # The one nas-update.sh takes
    compose_name=$(nas "cd '$NAS_DIR' && for f in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
        if [ -f \$f ]; then echo \$f; break; fi; done")
    if [ -z "$compose_name" ]; then
        echo "No compose file in $NAS_DIR: install the app first (see the deployment guide)" >&2
        exit 1
    fi
    if ! nas "cat '$NAS_DIR/$compose_name'" > "$old"; then
        echo "Note: $compose_name can't be read as this user, so it isn't compared and stays as it is." >&2
        return 0
    fi
    awk '/^    build:/ { skip = 1; next } skip && /^      / { next } { skip = 0; print }' docker-compose.yml > "$new"
    if diff -u --label "NAS: $compose_name" --label "local: docker-compose.yml" "$old" "$new"; then
        echo "$compose_name: unchanged"
        return 0
    fi
    if [ "$ASSUME_YES" -eq 1 ]; then
        echo "Note: $compose_name differs (above) and stays as it is; run without --yes to replace it."
        return 0
    fi
    echo
    echo "Lines with - are on the NAS only and would be gone. If one holds a setting of yours (a port, a folder, a"
    echo "name), answer N, put it in the .env on the NAS, and run this again."
    if ! confirm "Replace $compose_name on the NAS?"; then
        echo "$compose_name: stays as it is"
        return 0
    fi
    stamp=$(date +%Y%m%d-%H%M%S)
    remote_tmp=$(nas "mktemp /tmp/deploy-nas.XXXXXXXX")
    nas "cat > '$remote_tmp'" < "$new"
    # Checked with the NAS's own Docker and .env before it takes the old one's place
    if ! nas_sudo "sh -c 'set -e; cd \"$NAS_DIR\"; PATH=\$PATH:/usr/local/bin
        if docker compose version >/dev/null 2>&1; then c=\"docker compose\"; else c=docker-compose; fi
        \$c --project-directory . -f \"$remote_tmp\" config -q
        cp -p $compose_name $compose_name.before-$stamp
        touch $unapplied
        install -m 644 \"$remote_tmp\" $compose_name'"; then
        nas "rm -f '$remote_tmp'"
        echo "$compose_name was not replaced (see the error above); nothing was updated." >&2
        exit 1
    fi
    nas "rm -f '$remote_tmp'"
    compose_backup=$compose_name.before-$stamp
    echo "$compose_name: replaced (the old one: $compose_backup)"
}

upload_if_changed scripts/nas-update.sh nas-update.sh 755 || true
update_compose_file
# A new compose file counts only once the containers are made anew, also if an earlier run didn't get that far
if nas "test -e '$NAS_DIR/$unapplied'"; then FORCE="--force"; fi

echo "Running the update on the NAS ..."
if ! nas_sudo "sh -c '\"$NAS_DIR/nas-update.sh\" $FORCE \"$NAS_DIR\" && rm -f \"$NAS_DIR/$unapplied\"'"; then
    if [ -n "$compose_backup" ]; then
        echo "The update failed with the new $compose_name. If that is the reason, go back to the old one on the NAS:" >&2
        echo "  cd $NAS_DIR && sudo cp -p $compose_backup $compose_name && sudo ./nas-update.sh --force" >&2
    fi
    exit 1
fi

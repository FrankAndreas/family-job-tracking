#!/bin/bash
# Nightly auto-update for a Family Job Tracking Docker deployment (e.g. on a Synology NAS).
#
# Every run backs up the SQLite database when it changed since the last backup. Then it pulls the app images (backend,
# frontend) and, only if a newer image was published or the compose file names another one, recreates the app containers
# and waits until the backend is healthy and the frontend leads to it. If they don't get healthy, the previous images and
# the database from just before are put back (rollback). That also works between the Python and the Go backend, in both
# directions. An update that was cut off (a power cut) is finished or undone by the next run. Without a new image it only
# checks that the app is healthy. The compose/.env configuration is never changed by this script.
#
# The files (data/files/: attachments, documents, e-mails) are in no database backup, and they are not copied each night.
# Each update of the backend keeps a snapshot of them beside its backup (db-backups/jobs-<time>.files, hard links, which
# take no room). An undo brings back from it what the new version deleted or moved away, and first copies what is newer
# than the backup to db-backups/undone-files-<time>/: the database that is put back doesn't know those files. The script
# never deletes these copies, nor the snapshot an undo has used (db-backups/undone-before-<time>). The app may write in
# the files folder and this script runs as root, so it follows no link there.
#
# Usage:   nas-update.sh [--force] [APP_DIR]
#   APP_DIR  folder containing the compose file (compose.yaml, docker-compose.yml, ...)
#            (default: the folder this script is in)
#   --force  recreate the app containers even if no new image was pulled
#            (e.g. after editing the compose file)
#
# Exit codes: 0 = up to date or updated successfully, 1 = failure (including an
#             app that isn't healthy, and an update that was rolled back).
# See README_DOCKER.md ("Automatic Updates") for the Task Scheduler setup.

set -uo pipefail

# Task Scheduler runs with a minimal PATH; Docker lives in /usr/local/bin on DSM
export PATH="$PATH:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

APP_SERVICES="backend frontend"
BACKUP_KEEP=5        # always keep at least the newest 5 backups
BACKUP_MIN_DAYS=7    # and every backup younger than 7 days
HEALTH_TIMEOUT=${HEALTH_TIMEOUT:-300}
BACKUP_PAUSE=${BACKUP_PAUSE:-10}    # seconds before a backup that failed is tried again
MISSING_OK=5         # so many files may be gone after an update without a mail about it

FORCE=0
APP_DIR=""
for arg in "$@"; do
    case "$arg" in
        --force) FORCE=1 ;;
        -h|--help) sed -n '2,/^$/{/^#/p;}' "$0"; exit 0 ;;
        *) APP_DIR="$arg" ;;
    esac
done
APP_DIR="${APP_DIR:-$(cd "$(dirname "$0")" && pwd)}"
cd "$APP_DIR" || { echo "Cannot cd to $APP_DIR"; exit 1; }
APP_DIR=$(pwd)    # the whole path, also when a relative one was given: the script changes into the files folder

LOG_DIR="$APP_DIR/logs"
BACKUP_DIR="$APP_DIR/db-backups"
# Backups and logs are for root only: they hold the family's applications, documents and mails
umask 077
mkdir -p "$LOG_DIR" "$BACKUP_DIR"
chmod 700 "$LOG_DIR" "$BACKUP_DIR"
LOG_FILE="$LOG_DIR/update.log"

# Into the file first: whoever reads along may be gone (a lost connection), and the line must still be there
log() {
    local line
    line="$(date '+%Y-%m-%d %H:%M:%S') $*"
    printf '%s\n' "$line" >> "$LOG_FILE"
    printf '%s\n' "$line" | cat 2>/dev/null
}
fail() { log "FAILED: $*"; exit 1; }

# A backup in progress: not named like a finished one (jobs-*.gz), so one that
# was cut off is never kept or restored as a backup
PARTIAL="$BACKUP_DIR/.partial"
FILES_PARTIAL="$BACKUP_DIR/.undone-files.partial"    # the same for a copy of files
SNAPSHOT_PARTIAL="$BACKUP_DIR/.files.partial"          # and for the snapshot of an update
REFUSED="$BACKUP_DIR/refused-images"                    # the images of the last update that was undone

# The containers' names start with CONTAINER_PREFIX from .env (a second instance on this machine has its own)
PREFIX=$(sed -n 's/^CONTAINER_PREFIX=//p' .env 2>/dev/null | tail -n1 | sed 's/[[:space:]]#.*//' | tr -d "\"' \r")
PREFIX=${PREFIX:-jobs}

# Only one run at a time. The lock is a link whose target is the process id: made in
# one step, so it is never there without its content, not even after a power cut
# (flock isn't available everywhere). It counts only while that process is still
# this script (and not this very run, which may have got the same id after a restart)
LOCK="$APP_DIR/.update.lock"
is_this_script() { grep -qaF "$(basename "$0")" "/proc/$1/cmdline" 2>/dev/null; }
lock_is_stale() {
    local pid
    pid=$(readlink "$LOCK")
    [ "$pid" = $$ ] || ! is_this_script "$pid"
}
if [ ! -L "$LOCK" ] && [ -e "$LOCK" ]; then
    # A folder: from an older version of this script, which may still be running
    if is_this_script "$(cat "$LOCK/pid" 2>/dev/null)"; then
        log "Another update is running (an older version of this script)"
        exit 1
    fi
    rm -rf "$LOCK"
fi
if ! ln -sn $$ "$LOCK" 2>/dev/null; then
    [ -L "$LOCK" ] || fail "cannot make the lock $LOCK"
    if lock_is_stale && rm -f "$LOCK" && ln -sn $$ "$LOCK" 2>/dev/null; then
        log "Taking over the lock of an update that was cut off"
    else
        log "Another update is running (remove $LOCK if it is stale)"
        exit 1
    fi
fi
trap 'rm -rf "$PARTIAL" "$FILES_PARTIAL" "$SNAPSHOT_PARTIAL"; rm -f "$LOCK"' EXIT

# An update that has begun leaves a file with what is needed to undo it. How far it has come is the file's name: the next
# step is a rename, which needs no space on a full disk and is never half done. Removed when the app is healthy again.
STOPPING="$BACKUP_DIR/UPDATE-STOPPING.txt"   # the old version is being stopped, nothing can have been changed
STARTED="$BACKUP_DIR/UPDATE-STARTED.txt"     # the new version may have started and changed the database
UNDOING="$BACKUP_DIR/UPDATE-UNDOING.txt"     # the new version is stopped; images and database are being put back
UNDONE="$BACKUP_DIR/UPDATE-UNDONE.txt"       # images and database are the old ones again, only the start is left
UNDO_FAILED="$BACKUP_DIR/UNDO-FAILED.txt"    # someone has to undo it by hand; until then nothing is started or updated
marker=""                    # the file of this update
database_file="" files_dir="" # the database and the files folder on this machine
stopped_as=""                # the backend's container and last start, as the undo left it when it stopped it
containers=""                # the containers from before the update
kept_files=""                # the folders its rollback copied files to (keep_files)
old_backend="" old_frontend=""    # the images to go back to (ids); empty: not changed by the update
new_backend="" new_frontend=""    # the images it installs (ids)
backup=""                    # the database backup of this update
copies=""                    # what its rollback threw away: the database as the new version left it (keep_database)
entered=""                   # the new version may have been used since the backup: it is never put back then (note_used)
image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null; }
write_marker() {
    new_backend=$(image_id "$backend_image")
    new_frontend=$(image_id "$frontend_image")
    printf '%s\n' "An update of Family Job Tracking began on $(date '+%Y-%m-%d %H:%M:%S'). nas-update.sh reads this file and removes it at the end." \
        "To undo the update by hand: README_DOCKER.md, \"Rolling back an update\"." \
        "backup=$backup" "database=$database_file" "files_dir=$files_dir" "containers=$backend_cid $frontend_cid" \
        "backend=$old_backend" "frontend=$old_frontend" "backend_name=$backend_image" "frontend_name=$frontend_image" \
        "new_backend=$new_backend" "new_frontend=$new_frontend" > "$BACKUP_DIR/.marker" \
        && mv -f "$BACKUP_DIR/.marker" "$STOPPING" && sync && marker=$STOPPING
}
# All that were made since the update began: a rollback that was cut off leaves one, and the next run makes another
# shellcheck disable=SC2005,SC2046  # on one line
find_copies() {
    copies=$(echo $(find "$BACKUP_DIR" -maxdepth 1 -name 'undone-*.gz' -newer "$marker" | sort))
    kept_files=$(echo $(find "$BACKUP_DIR" -maxdepth 1 -type d -name 'undone-files-*' -newer "$marker" | sort))
}
# The same for a message
about_copies() {
    [ -z "$copies" ] || echo "The database as it was before the rollback, with everything entered since the update began: $copies$(
        [ "${copies% *}" = "$copies" ] || echo " (the newest is ${copies##* }; the others are from earlier tries)")"
    [ -z "$kept_files" ] || echo "Copies of the files that are newer than the backup: $kept_files"
}
read_marker() {
    marker=$1
    backup=$(sed -n 's/^backup=//p' "$marker")
    database_file=$(sed -n 's/^database=//p' "$marker")
    files_dir=$(sed -n 's/^files_dir=//p' "$marker")
    containers=$(sed -n 's/^containers=//p' "$marker")
    stopped_as=$(sed -n 's/^stopped_as=//p' "$marker" | tail -n1)
    entered=$(sed -n 's/^entered=//p' "$marker" | tail -n1)
    old_backend=$(sed -n 's/^backend=//p' "$marker")
    old_frontend=$(sed -n 's/^frontend=//p' "$marker")
    new_backend=$(sed -n 's/^new_backend=//p' "$marker")
    new_frontend=$(sed -n 's/^new_frontend=//p' "$marker")
    find_copies
}
update_is_over() {
    [ -n "$marker" ] || return 0
    rm -f "$marker" 2>>"$LOG_FILE" && sync && return 0
    log "FAILED: $marker can't be removed: delete it by hand, or the next run thinks that the update was cut off (reason in $LOG_FILE)"
    return 1
}
next_step() { mv -f "$marker" "$1" && sync && marker=$1; }
# An image from before and the name compose.yaml had for it, for the commands in README_DOCKER.md
image_from_before() { # backend|frontend <id>
    [ -z "$2" ] || echo " $1 $2 (as $(sed -n "s/^$1_name=//p" "$marker"))"
}
# The snapshot of the files of this update, if there is one: an undo that got far has renamed it (keep_snapshot)
about_snapshot() {
    local stamp=${backup##*/jobs-} folder
    stamp=${stamp%.sqlite.gz}
    for folder in "$BACKUP_DIR/undone-before-$stamp" "$BACKUP_DIR/jobs-$stamp.files"; do
        [ -z "$backup" ] || [ ! -d "$folder" ] || { echo "The files as they were then: $folder. "; return; }
    done
}
# What is needed to undo the update by hand
about_update() {
    echo "The backup from just before the update: $backup. $(about_snapshot)${copies:+$(about_copies). }The images from before:$(image_from_before backend "$old_backend")$(image_from_before frontend "$old_frontend")"
}
by_hand() {
    echo "$(about_update). Follow README_DOCKER.md, \"If the log says THE ROLLBACK FAILED TOO\"; its last step deletes $UNDO_FAILED"
}
if [ -e "$UNDO_FAILED" ]; then
    read_marker "$UNDO_FAILED"
    fail "an earlier update couldn't be undone, so nothing is updated. $(by_hand)"
fi

compose_file=""
for f in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
    [ -f "$f" ] && { compose_file=$f; break; }
done
[ -n "$compose_file" ] || fail "no compose file (compose.yaml or docker-compose.yml) in $APP_DIR"

if docker compose version >/dev/null 2>&1; then
    COMPOSE=(docker compose)
elif command -v docker-compose >/dev/null 2>&1; then
    COMPOSE=(docker-compose)
else
    fail "neither 'docker compose' nor 'docker-compose' found"
fi

# Reuse the project name of the running stack, so a project created in the
# Container Manager UI isn't duplicated under the folder name
if [ -z "${COMPOSE_PROJECT_NAME:-}" ]; then
    backend_id=$("${COMPOSE[@]}" ps -q backend 2>/dev/null | head -n1)
    [ -z "$backend_id" ] && backend_id=$(docker ps -aq --filter name="^${PREFIX}-backend\$" | head -n1)
    if [ -n "$backend_id" ]; then
        project=$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project" }}' "$backend_id" 2>/dev/null)
        workdir=$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project.working_dir" }}' "$backend_id" 2>/dev/null)
        # Never take over a stack that was started from another folder
        if [ -n "$workdir" ] && [ "$(cd "$workdir" 2>/dev/null && pwd -P)" != "$(pwd -P)" ]; then
            fail "$PREFIX-backend belongs to the stack in $workdir, not $APP_DIR; run the script from that folder or set COMPOSE_PROJECT_NAME"
        fi
        [ -n "$project" ] && export COMPOSE_PROJECT_NAME="$project"
    fi
fi
compose() { "${COMPOSE[@]}" "$@"; }

# Container of a service, running or stopped; not a one-off container ("compose
# run") that a backup cut off has left behind
container_of() {
    local ids id
    ids=$(compose ps -a -q "$1" 2>/dev/null) || return 1
    for id in $ids; do
        [ "$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.oneoff" }}' "$id" 2>/dev/null)" = True ] && continue
        echo "$id"
        return 0
    done
    return 0
}

# The image the compose file names for a service, with the values of .env filled
# in. Read from "compose config", which both composes print with two spaces per
# level (only the newer one could print the images alone)
wanted_image() {
    compose config 2>>"$LOG_FILE" | awk -v service="  $1:" -v quote="'" '
        /^[^ ]/ { in_services = ($0 == "services:") }
        /^  [^ ]/ { in_service = (in_services && $0 == service) }
        in_service && /^    image: / { gsub("[\"" quote "]", "", $2); print $2 }'
}

# The name under which the image before an update is kept: <image>:previous. A second instance has the same images, so
# it keeps its own as <image>:previous-<its prefix>, and never moves the first one's
previous_name() {
    local tag=previous
    [ "$PREFIX" = jobs ] || tag=$(printf 'previous-%s' "$PREFIX" | tr -c 'A-Za-z0-9_.-' '-' | cut -c1-128)
    case "${1##*/}" in
        *:*) echo "${1%:*}:$tag" ;;
        *) echo "$1:$tag" ;;
    esac
}

# Runs "sh -c <arguments>" in the running backend, if Docker calls it healthy. If
# not, in a one-off container on the same data, of the image from before if an
# update is being undone. A backend that keeps crashing can look running and end
# a moment later, in the middle of the command: Docker reports that in many ways,
# or not at all, and half of the output is out by then. It never gets healthy.
# Without any backend container, in a one-off container of the image the compose
# file names.
backend_sh() {
    if [ -z "$backend_cid" ]; then
        compose run --rm --no-deps -T --entrypoint sh backend -c "$@"
        return
    fi
    if [ "$(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "$backend_cid")" = "running healthy" ]; then
        docker exec "$backend_cid" sh -c "$@"
        return
    fi
    # Not "compose run": the compose file may name another image by now, perhaps a broken one
    docker run --rm --network none --volumes-from "$backend_cid" -e "DATABASE_URL=$database_url" \
        --user "$(docker inspect -f '{{.Config.User}}' "$backend_cid")" --entrypoint sh \
        "${old_backend:-$(docker inspect -f '{{.Image}}' "$backend_cid")}" -c "$@"
}

# True if the backend itself says that it is healthy, asked in its container
backend_answers() {
    # shellcheck disable=SC2016  # $0 (the Python code) is expanded by the container's sh
    docker exec "$(container_of backend)" sh -c \
        'if command -v family-jobs >/dev/null 2>&1; then exec family-jobs healthcheck; else exec python3 -c "$0"; fi' \
        'import urllib.request; urllib.request.urlopen("http://localhost:8000/health", timeout=5)' >/dev/null 2>&1
}

# True if the app's API answers through the frontend, its only way in: asked in the frontend's container, so it doesn't
# matter where its port is published. Where to log in (/api/hub) is open without a login, so an answer means that nginx
# and the backend work together. A 4xx counts too (the backend said it; the frontend's own failures are 502, 503 and
# 504, and a connection that is refused)
frontend_answers() {
    local reply
    reply=$(docker exec "$(container_of frontend)" wget -q -T 5 -O /dev/null http://127.0.0.1:8080/api/hub 2>&1) && return 0
    case "$reply" in *"HTTP/1."?" 4"[0-9][0-9]*) return 0 ;; esac
    return 1
}

# Wait up to $HEALTH_TIMEOUT seconds until the backend is healthy (Docker's healthcheck) and the frontend leads to it;
# leaves what is wrong in $status
wait_healthy() {
    local deadline=$(( $(date +%s) + HEALTH_TIMEOUT )) late docker_says
    while true; do
        late=""
        [ "$(date +%s)" -lt "$deadline" ] || late=yes
        docker_says=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$(container_of backend)" 2>/dev/null)
        status="backend: ${docker_says:-missing}"
        # An older compose file asks with Python, which the Go image doesn't have, and the current one asks with "family-jobs",
        # which the former Python image doesn't have: Docker then calls a backend unhealthy that isn't. So the backend
        # is asked, too
        if [ "$docker_says" = healthy ] || { { [ "$docker_says" != starting ] || [ -n "$late" ]; } && backend_answers; }; then
            if frontend_answers; then
                [ "$docker_says" = healthy ] || log "The backend answers that it is healthy, but Docker says \"$docker_says\": the healthcheck in $compose_file doesn't fit it (README_DOCKER.md, \"The backend image is Go\")"
                return 0
            fi
            status="backend: healthy, but the frontend doesn't lead to it"
        fi
        [ -z "$late" ] || return 1
        sleep 5
    done
}
save_logs() { compose logs --tail 50 $APP_SERVICES >>"$LOG_FILE" 2>&1; }

# True if the service's container is missing or doesn't run the image that the
# compose file names ($2), as it was pulled last
needs_update() {
    local cid running wanted
    cid=$(container_of "$1")
    [ -z "$cid" ] && return 0
    running=$(docker inspect -f '{{.Image}}' "$cid")
    wanted=$(image_id "$2") || return 0
    [ "$running" != "$wanted" ]
}

# Writes a backup to stdout: a consistent copy, also while the backend is writing. The backend has a command for it
# ("family-jobs backup"); in an installation that still runs the former Python backend, or went back to it (README_DOCKER.md,
# "The backend image is Go"), its Python makes the copy. The container's sh looks which of the two it has.
backup_sqlite() {
    # shellcheck disable=SC2016  # $0 (the Python code) is expanded by the container's sh
    backend_sh 'if command -v family-jobs >/dev/null 2>&1; then exec family-jobs backup -; else exec python3 -c "$0"; fi' '
import os, sqlite3, sys, tempfile
path = os.environ["DATABASE_URL"].split("sqlite:///", 1)[1]
tmp = tempfile.NamedTemporaryFile(suffix=".db", delete=False)
tmp.close()
src = sqlite3.connect("file:%s?mode=ro" % path, uri=True)
dst = sqlite3.connect(tmp.name)
src.backup(dst)
found = dst.execute("PRAGMA quick_check(1)").fetchone()[0]
dst.close()
src.close()
if found != "ok":
    sys.exit("The database is damaged: " + found)
with open(tmp.name, "rb") as f:
    sys.stdout.buffer.write(f.read())
os.unlink(tmp.name)
'
}

# A power cut or a kill in the middle of a write leaves a journal beside the database. Neither backend can copy it then;
# the backend cleans it up when it starts. Says so, if there is one
about_journal() {
    # shellcheck disable=SC2016  # expanded by the container's sh
    backend_sh 'test -s "${DATABASE_URL#sqlite:///}-journal"' >/dev/null 2>&1 || return 0
    log "There is a journal beside the database (${database_url#sqlite:///}-journal): a write was cut off, e.g. by a power cut. The backend cleans it up when it starts, and then the next run can back it up"
}

# True if the file is a whole backup of a Family Job Tracking database. Says on stderr what is wrong
backup_is_good() {
    local file=$1 head page pages
    gzip -t "$file" || { echo "The backup is not a whole gzip file" >&2; return 1; }
    [ "$(gzip -dc "$file" | head -c 15)" = "SQLite format 3" ] \
        || { echo "The backup is not a SQLite database" >&2; return 1; }
    # A copy that was cut off without an error is shorter than it says itself: SQLite keeps the page size in the
    # bytes 16 and 17 (1 means 65536) and the number of pages in 28 to 31
    # shellcheck disable=SC2207  # numbers, split on purpose
    head=($(gzip -dc "$file" | head -c 32 | od -An -v -tu1))
    page=$(( head[16] * 256 + head[17] ))
    [ "$page" -ne 1 ] || page=65536
    pages=$(( ((head[28] * 256 + head[29]) * 256 + head[30]) * 256 + head[31] ))
    [ "$(gzip -dc "$file" | wc -c)" -eq $(( page * pages )) ] \
        || { echo "The backup is incomplete: not the $pages pages of $page bytes it should have" >&2; return 1; }
    # The backup commands make a valid copy of an empty database, too
    [ "$(gzip -dc "$file" | grep -aFc 'applications')" -gt 0 ] \
        || { echo "The backup has no Family Job Tracking tables: the database is empty" >&2; return 1; }
}

# The image to run a command of the app in, apart from the running containers: the one from before if an update is being
# undone, else the backend container's, else the one the compose file names
app_image() {
    if [ -n "$old_backend" ]; then
        echo "$old_backend"
    elif [ -n "$backend_cid" ]; then
        docker inspect -f '{{.Image}}' "$backend_cid"
    else
        echo "$backend_image"
    fi
}

# True if the whole copy is sound and this app's, read by the app's own code in a container of its own, with nothing of
# the family's in it: the Go image restores it into an empty database (which checks it), the Python one asks SQLite
database_is_sound() {
    local image
    image=$(app_image) || return 1
    sound_for "$image" "$1" && return 0
    # The Go image refuses every schema but its own. So that this doesn't block the way back to Python from a database
    # it won't open, the image the compose file names may vouch for the copy instead (not while an update is undone)
    [ ! -e "$UNDOING" ] && [ -n "$backend_cid" ] && sound_for "$backend_image" "$1"
}
sound_for() { # <image> <backup>
    # shellcheck disable=SC2016  # $0 (the Python code) is expanded by the container's sh
    gzip -dc "$2" | docker run --rm -i --network none --entrypoint sh "$1" -c \
        'if command -v family-jobs >/dev/null 2>&1; then DATABASE_URL=sqlite:////tmp/check.db exec family-jobs restore -; else exec python3 -c "$0"; fi' '
import sqlite3, sys, tempfile
tmp = tempfile.NamedTemporaryFile(suffix=".db")
tmp.write(sys.stdin.buffer.read())
tmp.flush()
db = sqlite3.connect(tmp.name)
found = db.execute("PRAGMA quick_check(1)").fetchone()[0]
if found != "ok":
    sys.exit("The copy is damaged: " + found)
names = ("users", "settings", "applications", "events", "attachments")
if db.execute("SELECT count(*) FROM sqlite_master WHERE type = ? AND name IN (?, ?, ?, ?, ?)", ("table",) + names).fetchone()[0] != 5:
    sys.exit("Not a Family Job Tracking database")
'
}

# Makes a checked backup in the file $1, which is either the whole backup or left as it was. Tried up to three times: on a
# busy machine Docker may lose the end of what a container writes
make_backup() {
    local try
    for try in 1 2 3; do
        # Removed first: the rest of a run that was killed may still be writing to it
        rm -f "$PARTIAL"
        { backup_sqlite | gzip > "$PARTIAL" && backup_is_good "$PARTIAL" && database_is_sound "$PARTIAL" && mv "$PARTIAL" "$1"; } 2>>"$LOG_FILE" \
            && return 0
        [ "$try" -lt 3 ] || return 1
        log "Copying the database failed (reason in $LOG_FILE), trying again"
        sleep "$BACKUP_PAUSE"
    done
}

# Gives the names in compose.yaml to the images from before, right before compose starts one of them. A second instance
# on this machine uses the same names: its pull, at any moment, gives them to the newest version again
name_old_images() {
    [ -z "$old_backend" ] || docker tag "$old_backend" "$backend_image" 2>>"$LOG_FILE" || return 1
    [ -z "$old_frontend" ] || docker tag "$old_frontend" "$frontend_image" 2>>"$LOG_FILE" || return 1
}

# Puts a backup back into the database's own file, which so keeps its owner, through a one-off container of the image
# the compose file's name stands for now; the backend must be stopped. Both ways check the backup as a whole first, and
# a database too damaged to be written to is kept as a copy beside it (jobs.db.damaged-<time>) and replaced.
restore_sqlite() {
    backup_is_good "$1" || return 1
    name_old_images || return 1
    # shellcheck disable=SC2016  # $0 (the Python code) is expanded by the container's sh
    gzip -dc "$1" | compose run --rm --no-deps -T --entrypoint sh backend -c \
        'if command -v family-jobs >/dev/null 2>&1; then exec family-jobs restore -; else exec python3 -c "$0"; fi' '
import os, shutil, sqlite3, sys, tempfile, time
path = os.environ["DATABASE_URL"].split("sqlite:///", 1)[1]
tmp = tempfile.NamedTemporaryFile(suffix=".db", delete=False)
tmp.write(sys.stdin.buffer.read())
tmp.close()
src = sqlite3.connect(tmp.name)
found = src.execute("PRAGMA quick_check(1)").fetchone()[0]
if found != "ok":
    sys.exit("The backup is damaged: " + found)
try:
    tables = src.execute("SELECT count(*) FROM sqlite_master WHERE type = ? AND name IN (?, ?, ?, ?, ?)", ("table", "users", "settings", "applications", "events", "attachments")).fetchone()[0]
except sqlite3.DatabaseError:
    tables = 0
if tables != 5:
    sys.exit("The backup is not a Family Job Tracking database")
def copy():
    dst = sqlite3.connect(path)
    try:
        src.backup(dst)
    finally:
        dst.close()
try:
    copy()
except sqlite3.DatabaseError as error:
    if (getattr(error, "sqlite_errorcode", None) or 0) & 0xFF not in (sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB):
        raise
    kept = path + ".damaged-" + time.strftime("%Y%m%d-%H%M%S")
    shutil.copy2(path, kept)
    print("The database is damaged and gets replaced; a copy is kept:", kept)
    for suffix in ("-journal", "-wal", "-shm"):
        if os.path.exists(path + suffix):
            os.unlink(path + suffix)
    os.truncate(path, 0)
    copy()
src.close()
os.unlink(tmp.name)
'
}

# --- the family's data -------------------------------------------------------------------------------------------------

# Where on this machine a path of the backend's container is, led back through its volumes. Fails if it is in none
host_path() { # <path as the backend has it>
    local path=$1 workdir
    workdir=$(docker inspect -f '{{.Config.WorkingDir}}' "$backend_cid") || return 1
    case "$path" in /*) ;; *) path="$workdir/$path" ;; esac
    # "/app/./data//attachments/" -> "/app/data/attachments"
    path=$(printf '%s\n' "$path" | sed -e ':a' -e 's#/\./#/#' -e 'ta' -e 's#//*#/#g' -e 's#/$##')
    docker inspect -f '{{range .Mounts}}{{println .Destination}}{{println .Source}}{{end}}' "$backend_cid" \
        | awk -v path="$path" '
            NR % 2 { to = $0; next }
            to != "" && (path == to || index(path, to "/") == 1) && length(to) > best { best = length(to); found = $0 substr(path, length(to) + 1) }
            END { if (found == "") exit 1; print found }'
}

# Sets $database_file and $files_dir to where the backend container has them on this machine: the database of
# DATABASE_URL, and "files" in DATA_DIR (by default ./data), as both backends have it
find_data() {
    local env database folder
    env=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$backend_cid") || return 1
    database=${database_url#sqlite:///}
    folder=$(printf '%s\n' "$env" | sed -n 's/^DATA_DIR=//p' | head -n1)
    database_file=$(host_path "$database") && files_dir=$(host_path "${folder:-./data}/files")
}

# What the backend that compose.yaml describes would find: asked in a container of its own, which starts no app. A file
# or folder is told by its device and inode, which are the same from wherever it is looked at
compose_probe() {
    # shellcheck disable=SC2016  # expanded by the container's sh
    compose run --rm --no-deps -T --entrypoint sh backend -c '
database="${DATABASE_URL#sqlite:///}"
folder="${DATA_DIR:-./data}/files"
echo "url=$DATABASE_URL"
echo "database=$database"
echo "files_dir=$folder"
echo "database_is=$(stat -L -c %d:%i "$database" 2>/dev/null)"
echo "database_in=$(stat -L -c %d:%i "$(dirname "$database")" 2>/dev/null)"
echo "files_are=$(stat -L -c %d:%i "$folder" 2>/dev/null)"
echo "files_in_folder=$(stat -L -c %d:%i "$(dirname "$folder")" 2>/dev/null)"
echo "has_files=$(find "$folder/" -name @eaDir -prune -o -type f -print 2>/dev/null | head -n1)"' 2>>"$LOG_FILE"
}
probed() { printf '%s\n' "$probe" | sed -n "s/^$1=//p"; }
identity() { stat -L -c %d:%i "$1" 2>/dev/null; }

# True if compose.yaml's backend has the database and the files folder that are in use ($database_file, $files_dir).
# Else a slip in compose.yaml would give the new backend an empty database beside the family's files, or an empty files
# folder beside its database. What differs is left in $differs
same_data() {
    local probe database
    if ! probe=$(compose_probe); then
        differs="a container of compose.yaml's backend can't be run to look at its data"
        return 1
    fi
    database=$(probed database)
    [ "$(probed database_is)" = "$(identity "$database_file")" ] \
        && [ "$(probed database_in)" = "$(identity "${database_file%/*}")" ] && [ "${database##*/}" = "${database_file##*/}" ] \
        && [ "$(probed files_are)" = "$(identity "$files_dir")" ] \
        && [ "$(probed files_in_folder)" = "$(identity "${files_dir%/*}")" ] && return 0
    differs="compose.yaml names other data: in use are $database_file and $files_dir, but its backend would use $database and $(probed files_dir) (in its container)"
    return 1
}

# --- the files -------------------------------------------------------------------------------------------------

# The app may write in the mounted folder that the files are in, and this script runs as root: a link in the place
# of the files folder, or of a folder between it and the mounted one, would lead it elsewhere. Links on the way to
# the mounted folder are the family's own. True if there is such a link, left in $link
linked_files() {
    local source mounted="" path=$files_dir
    link=""
    [ -n "$files_dir" ] || return 1
    while IFS= read -r source; do
        case "$files_dir/" in "$source"/*) [ ${#source} -le ${#mounted} ] || mounted=$source ;; esac
    done < <(docker inspect -f '{{range .Mounts}}{{println .Source}}{{end}}' "$backend_cid" 2>/dev/null)
    [ -n "$mounted" ] || mounted=${files_dir%/*}
    while [ -n "$path" ] && [ "$path" != "$mounted" ]; do
        [ ! -L "$path" ] || link=$path
        path=${path%/*}
    done
    [ -n "$link" ]
}
about_link() { echo "the files folder is reached through a link ($link): put a folder back in its place"; }

# The files of a folder, or with more arguments those that "find" picks, as names from inside it (@eaDir is Synology's)
files_in() { # <folder> [find test...]
    local folder=$1
    shift
    (cd "$folder" && find . -name @eaDir -prune -o -type f "$@" -print)
}

# The same of the files folder. One that isn't there yet holds none, but the folder it belongs in must be there
list_files() {
    if [ -z "$files_dir" ] || [ ! -d "${files_dir%/*}" ]; then
        echo "The files folder can't be reached: ${files_dir:-unknown}" >&2
        return 1
    fi
    if linked_files; then
        about_link >&2
        return 1
    fi
    [ -e "$files_dir" ] || return 0
    files_in "$files_dir" "$@"
}

# An undo reads the names of the files line by line: one with a line break would stop it half way, with the app down.
# True if there is such a file or folder; prints the folder it is in, never the name
odd_name() {
    local name
    IFS= read -r -d '' name < <(cd "$files_dir" 2>/dev/null \
        && find . -name @eaDir -prune -o -name $'*\n*' \( -type f -o -type d \) -print0) || return 1
    name=${name#.}
    while [[ "$name" == *$'\n'* ]]; do name=${name%/*}; done
    echo "$files_dir$name"
}

# The names on stdin that aren't among those in $1 (as a "file": thousands of names are too long for an argument)
not_among() { awk 'NR == FNR { there[$0] = 1; next } !($0 in there)' <(printf '%s\n' "$1") -; }
# And those that are
among() { awk 'NR == FNR { there[$0] = 1; next } $0 in there' <(printf '%s\n' "$1") -; }

# --- the snapshot ------------------------------------------------------------------------------------------------------

# One per update, beside its database backup and with its stamp
snapshot_of() { echo "${1%.sqlite.gz}.files"; }
# Under which name an undo keeps it
kept_snapshot() { local name=${1##*/jobs-}; echo "$BACKUP_DIR/$2-${name%.sqlite.gz}"; }

# The files as they are while the old backend is stopped. Hard links: a file is written once, then only moved or deleted,
# so a link keeps it, with its owner and rights, and takes no room. Where no link can be made, a copy (which takes as much
# room as the files)
take_snapshot() {
    local snapshot
    snapshot=$(snapshot_of "$backup")
    rm -rf "$SNAPSHOT_PARTIAL"
    # Before anything is copied from it. A link inside it is copied as a link, never what it leads to
    ! linked_files || { about_link >&2; return 1; }
    if [ -e "$files_dir" ]; then
        if ! cp -al "$files_dir/." "$SNAPSHOT_PARTIAL"; then
            log "No hard links can be made of the files: the snapshot beside this backup is a full copy, which takes as much room as they do"
            rm -rf "$SNAPSHOT_PARTIAL" && cp -a "$files_dir/." "$SNAPSHOT_PARTIAL" || return 1
        fi
    else
        # No file was ever stored. The snapshot stands for the folder too: with the data folder's owner and rights, not
        # root's, or an undo would leave a files folder the app can't write in
        local like
        list_files >/dev/null && like=$(stat -c '%u:%g %a' "${files_dir%/*}") && mkdir "$SNAPSHOT_PARTIAL" \
            && chown "${like% *}" "$SNAPSHOT_PARTIAL" && chmod "${like#* }" "$SNAPSHOT_PARTIAL" || return 1
    fi
    [ "$(list_files | sort)" = "$(files_in "$SNAPSHOT_PARTIAL" | sort)" ] || return 1
    [ ! -e "$snapshot" ] && sync && mv "$SNAPSHOT_PARTIAL" "$snapshot" && sync
}

# An undo keeps the snapshot it uses for good, under a name the age rule doesn't know
keep_snapshot() {
    snapshot=$(kept_snapshot "$backup" undone-before)
    [ -d "$snapshot" ] && return 0
    [ -d "$(snapshot_of "$backup")" ] && mv "$(snapshot_of "$backup")" "$snapshot" && sync
}

# Before the older database is put back: what it doesn't know, and what is about to be replaced, is copied to
# db-backups and compared. The former stay in the files folder too, but no page of the app would show them
files_to_keep() {
    local all newer before name
    all=$(list_files) || return 1
    # Newer than the backup, also if the clock went back since: then it wasn't there when the snapshot was taken
    newer=$(list_files -newer "$backup") || return 1
    before=$(files_in "$snapshot") || return 1
    {
        printf '%s\n' "$newer"
        printf '%s\n' "$all" | not_among "$before"
        # There at the time, but with another content now. Only what is a file on both sides, reached through folders
        # only: a comparison would follow a link
        while IFS= read -r name; do
            [ -n "$name" ] || continue
            [ "$files_dir/$name" -ef "$snapshot/$name" ] || cmp -s "$files_dir/$name" "$snapshot/$name" || printf '%s\n' "$name"
        done <<<"$(printf '%s\n' "$all" | among "$before")"
    } | sed '/^$/d' | sort -u
}

# Copies them. Time and owner are kept as far as this machine allows. The folder has its name only when the copy is
# whole and on the disk; this script never deletes it
keep_files() {
    local files name copy folder base number=1 count=0
    files=$(files_to_keep) || return 1
    if [ -z "$files" ]; then
        log "No files are newer than the backup"
        return 0
    fi
    rm -rf "$FILES_PARTIAL"
    while IFS= read -r name; do
        copy="$FILES_PARTIAL/${name#./}"
        # Plain "cp" where the machine refuses to carry over time, owner or rights
        if ! { mkdir -p "${copy%/*}" && { cp -p "$files_dir/$name" "$copy" || cp "$files_dir/$name" "$copy"; } \
            && cmp -s "$files_dir/$name" "$copy"; }; then
            echo "Cannot copy $files_dir/${name#./} whole to $BACKUP_DIR" >&2
            rm -rf "$FILES_PARTIAL"
            return 1
        fi
        count=$((count + 1))
    done <<<"$files" || return 1
    if [ "$(files_in "$FILES_PARTIAL" | wc -l)" -ne "$count" ]; then
        echo "The copy of the files doesn't have all $count of them" >&2
        rm -rf "$FILES_PARTIAL"
        return 1
    fi
    base="$BACKUP_DIR/undone-files-$(date '+%Y%m%d-%H%M%S')"
    folder=$base
    while [ -e "$folder" ]; do
        number=$((number + 1))
        folder="$base-$number"
    done
    sync && mv "$FILES_PARTIAL" "$folder" && sync || return 1
    log "Kept the files that are newer than the backup: $count in $folder. Nothing deletes that folder"
    find_copies
}

# A link that stands where the snapshot has a folder or a file is removed, not followed
remove_link() {
    [ -L "$1" ] || return 0
    rm -f "$1" || return 1
    log "Removed a link that stood in the place of ${1#"$files_dir"/}; what it led to is not touched"
}

# The folders of the snapshot, with their owner and rights: one the new version removed must not come back as root's
# only, or the app couldn't write there. A folder comes before those inside it
put_back_folders() {
    local folders name target like
    folders=$(cd "$snapshot" && find . -name @eaDir -prune -o -type d -print) || return 1
    while IFS= read -r name; do
        target="$files_dir/$name"
        like=$(stat -c '%u:%g %a' "$snapshot/$name") || return 1
        remove_link "$target" && mkdir -p "$target" || return 1
        [ "$(stat -c '%u:%g %a' "$target")" = "$like" ] \
            || { chown "${like% *}" "$target" && chmod "${like#* }" "$target"; } || return 1
    done <<<"$folders"
}

# Files the new version deleted, moved away or changed come back from the snapshot, before the old database is: linked, else copied.
# What is in their place was copied away by keep_files. Can be done again after a cut
put_back() {
    local files name from to count=0
    put_back_folders || return 1
    files=$(files_in "$snapshot") || return 1
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        from="$snapshot/$name" to="$files_dir/$name"
        remove_link "$to" || return 1
        [ -e "$to" ] && { [ "$from" -ef "$to" ] || cmp -s "$from" "$to"; } && continue
        # "cp" would write through a link of that name
        ln -f "$from" "$to" || { rm -f "$to.partial" && cp -p "$from" "$to.partial" && mv -f "$to.partial" "$to"; } || return 1
        count=$((count + 1))
    done <<<"$files" || return 1
    sync || return 1
    [ "$count" -eq 0 ] || log "Put back $count files that the new version had deleted, moved away or changed"
}

# How many files of the snapshot are nowhere in the files folder any more. One under another name is the same file still
# (the family assigns a mail, and its files move): it is found by its inode, which a hard link shares
count_gone() { # <snapshot> <names there now>
    local name there new candidate gone=0
    there=$(cd "$files_dir" 2>/dev/null && ! linked_files && find . -name @eaDir -prune -o -type f -exec stat -c %i {} +)
    # Where the snapshot is a full copy, a moved file has no inode in common with it: it is found by its content, among
    # the names that weren't there then
    new=$(printf '%s\n' "$2" | not_among "$(files_in "$1")")
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        ! grep -qx "$(stat -c %i "$1/$name")" <<<"$there" || continue
        while IFS= read -r candidate; do
            [ -z "$candidate" ] || ! cmp -s "$1/$name" "$files_dir/$candidate" || break
        done <<<"$new"
        if [ -n "$candidate" ]; then
            new=$(grep -vxF -- "$candidate" <<<"$new")    # it stands for one file only
        else
            gone=$((gone + 1))
        fi
    done < <(files_in "$1" | not_among "$2")
    echo "$gone"
}

# A new version that deletes files and is healthy all the same: say so while the snapshot still has them. Fails, so that
# a mail goes out, if they are more than the family would delete while an update runs
report_missing() {
    local snapshot now gone kept
    snapshot=$(snapshot_of "$backup")
    [ -n "$old_backend" ] && [ -d "$snapshot" ] || return 0
    # Behind a link in the folder's place, nothing of the app's is left
    if linked_files; then now=""; else now=$(list_files) || return 0; fi
    gone=$(count_gone "$snapshot" "$now")
    [ "$gone" -gt 0 ] || return 0
    if [ "$gone" -le "$MISSING_OK" ]; then
        log "$gone files from before the update are gone since; they are in $snapshot"
        return 0
    fi
    kept=$(kept_snapshot "$backup" kept-files)
    mv "$snapshot" "$kept" || kept=$snapshot
    log "$gone files from before the update are gone since. Is that right? They are all in $kept, which nothing deletes"
    return 1
}

# --- starting, undoing, finishing --------------------------------------------------------------------------------------

docker_is_there() { docker version >/dev/null 2>&1; }
# Without Docker nothing can be seen or done: the marker stays as it is, for the next run
without_docker() {
    fail "$1. Docker doesn't answer, so nothing more is done and nothing is known about the app: the next run finishes this"
}
# What can be said about the backend
backend_state() {
    local cid running
    cid=$(container_of backend) || { echo "it can't be seen whether the backend runs"; return; }
    [ -n "$cid" ] || { echo "there is no backend container"; return; }
    running=$(docker inspect -f '{{.State.Running}}' "$cid" 2>/dev/null) || { echo "it can't be seen whether the backend runs"; return; }
    if [ "$running" = true ]; then echo "THE BACKEND STILL RUNS"; else echo "the backend is stopped"; fi
}

is_running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }

find_containers() {
    backend_cid=$(container_of backend) || fail "cannot look up the containers, not updating"
    frontend_cid=$(container_of frontend) || fail "cannot look up the containers, not updating"
    database_url=""
    [ -z "$backend_cid" ] || database_url=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$backend_cid" \
        | sed -n 's/^DATABASE_URL=//p' | head -n1)
}

# Starts the containers as they are, without the compose file, which may name other images by now. The frontend's nginx
# looks up the backend's address only when it starts
start_app() {
    docker start "$backend_cid" >>"$LOG_FILE" 2>&1
    docker restart "$frontend_cid" >>"$LOG_FILE" 2>&1
    return 0    # whether it helped is for wait_healthy to say
}

# True if it was stopped, e.g. by a power cut while its containers were being replaced
start_if_stopped() {
    is_running "$backend_cid" && is_running "$frontend_cid" && return 1
    start_app
}

# The name in the compose file back to the image that a container runs
give_name_back() { # <container> <image in the compose file>
    [ -z "$1" ] || docker tag "$(docker inspect -f '{{.Image}}' "$1")" "$2" 2>>"$LOG_FILE" || log "FAILED: $2 can't be given back to the version that runs: don't run docker-compose up"
}

# Ends a run that has changed nothing. The app must be there all the same, also if it was down before (a power cut)
not_updating() {
    local note="the app runs as before"
    docker_is_there || without_docker "$1, not updating"
    if [ -n "$backend_cid" ] && [ -n "$frontend_cid" ]; then
        if start_if_stopped; then
            note="the app was stopped and is started again"
        fi
        wait_healthy || note="THE APP ISN'T HEALTHY ($status)"
    else
        note="the app isn't installed completely"
    fi
    marker=$STOPPING
    update_is_over
    fail "$1, not updating; $note (reasons in $LOG_FILE)"
}

# The update can't be undone. The backend stays stopped: an older version on a database that a newer one may have
# changed could do more harm, and what is in it now may still be needed
give_up() {
    local state
    docker_is_there || without_docker "$1"
    if [ -z "$old_backend" ]; then
        state="The frontend is not the one from before"
    else
        compose stop backend >>"$LOG_FILE" 2>&1
        state="The database may not be as it was before the update, and $(backend_state)"
    fi
    next_step "$UNDO_FAILED"
    fail "$1. THE ROLLBACK FAILED TOO. $state. $(by_hand). Reasons in $LOG_FILE"
}

# The undo stops before the database is changed, because what is needed for it can't be had. The marker stays, so the
# next run does the whole undo again
stop_undo() {
    docker_is_there || without_docker "$1"
    fail "$1. THE UNDO STOPPED: $2 (reason in $LOG_FILE). The database is not changed and no file is lost, but $(backend_state). Free disk space or remove the cause, then run nas-update.sh again: it finishes the undo (README_DOCKER.md, \"Rolling back an update\")"
}

# Keeps the database as the new version left it, before the backup replaces it: the family may have used it. A
# database no backup can be made of (damaged, or a transaction was cut off) is copied as it is, with the files that belong
# to it; the sizes tell whether the copies are whole. The copy is on the disk when this returns: what comes next overwrites
# the database
keep_database() {
    local stamp base number=1 suffix size file
    stamp="$BACKUP_DIR/undone-$(date '+%Y%m%d-%H%M%S')"
    base=$stamp
    # Never over an earlier copy
    while [ -e "$base.sqlite.gz" ] || [ -e "$base.raw.gz" ]; do
        number=$((number + 1))
        base="$stamp-$number"
    done
    if make_backup "$base.sqlite.gz"; then
        sync || return 1
        find_copies
        return 0
    fi
    # The database itself comes last: where its copy is, the files that belong to it are there, too
    for suffix in -wal -journal ""; do
        file="$base.raw$suffix.gz"
        # shellcheck disable=SC2016  # expanded by the container's sh
        size=$(backend_sh 'f="${DATABASE_URL#sqlite:///}$0"; if [ -e "$f" ]; then wc -c < "$f"; else echo none; fi' "$suffix" 2>>"$LOG_FILE")
        [ "$size" != none ] || [ -z "$suffix" ] || continue
        # shellcheck disable=SC2016
        if ! rm -f "$PARTIAL" || ! backend_sh 'cat "${DATABASE_URL#sqlite:///}$0"' "$suffix" 2>>"$LOG_FILE" | gzip > "$PARTIAL" \
            || [ -z "$size" ] || [ "$(gzip -dc "$PARTIAL" | wc -c)" -ne "$size" ] || ! mv "$PARTIAL" "$file"; then
            rm -f "$base".raw*
            return 1
        fi
    done
    sync || return 1
    find_copies
}

# The last step of a rollback: the old version starts. It fails in any case, so that the Task Scheduler's mail tells
start_old_version() {
    status="docker compose can't start it"
    if name_old_images && compose up -d $APP_SERVICES >>"$LOG_FILE" 2>&1 && compose restart frontend >>"$LOG_FILE" 2>&1 && wait_healthy; then
        update_is_over
        fail "$1; rolled back to the previous version, which is healthy (see $LOG_FILE)${copies:+. $(about_copies)}"
    fi
    docker_is_there || without_docker "$1"
    save_logs
    fail "$1; rolled back to the previous version, but the app isn't healthy with it either ($status); last logs in $LOG_FILE, database backup: $backup${copies:+. $(about_copies)}"
}

# Nothing may write to the database while it is put back. When the backend was stopped is noted in the marker: if it
# has been started since, somebody did that by hand
stop_backend() { # <why the update is undone>
    compose stop backend >>"$LOG_FILE" 2>&1
    backend_cid=$(container_of backend) || give_up "$1; the new backend can't be looked up"
    ! is_running "$backend_cid" || give_up "$1; the new backend can't be stopped"
    [ -z "$backend_cid" ] || note_stop
}
# Keeps the marker's time: what was copied since the update began is found by it
note() { # <line>: added to the marker, whose time stays
    { cp -p "$marker" "$BACKUP_DIR/.marker" && echo "$1" >> "$BACKUP_DIR/.marker" \
        && touch -r "$marker" "$BACKUP_DIR/.marker" && mv -f "$BACKUP_DIR/.marker" "$marker" && sync; } 2>>"$LOG_FILE" \
        || log "Cannot note in $marker: $1"
}
note_stop() { note "stopped_as=$(start_of "$backend_cid")"; }
start_of() { docker inspect -f '{{.Id}} {{.State.StartedAt}}' "$1" 2>/dev/null; }

# The database and the files back to what they were before the update. What the new version left is kept first
put_back_data() { # <why the update is undone>
    ! linked_files || stop_undo "$1" "$(about_link)"
    same_data || stop_undo "$1" "$differs"
    keep_snapshot 2>>"$LOG_FILE" || stop_undo "$1" "the snapshot of the files, $(snapshot_of "$backup"), is missing"
    keep_database || stop_undo "$1" "the database as the new version left it can't be copied"
    keep_files 2>>"$LOG_FILE" || stop_undo "$1" "the files of $files_dir that are newer than the backup can't be copied"
    put_back 2>>"$LOG_FILE" || stop_undo "$1" "the files that are gone can't be put back from $snapshot"
}

# A broken update is undone at once, so the family isn't left with a broken app until someone rolls back by hand. The
# previous images come back, and the database and files from just before the update
roll_back() {
    if [ -z "$marker" ]; then
        [ -n "$changed" ] || fail "$1; the images are the same as before, so look at $compose_file and .env (last logs in $LOG_FILE)"
        fail "$1; no previous version to go back to${backup:+ (database backup: $backup)}"
    fi
    docker_is_there || without_docker "$1"
    [ -z "$old_backend" ] || ! was_used \
        || keep_everything "$1" "$(why_used), which the backup from before doesn't have"
    log "$1: rolling back"
    # Not installed again the next night
    echo "$new_backend $new_frontend" > "$REFUSED"
    [ -z "$old_backend" ] || stop_backend "$1"
    # From here on it must be undone to the end, whatever runs
    [ "$marker" = "$UNDOING" ] || next_step "$UNDOING" || give_up "$1; $marker can't be renamed"
    [ -z "$old_backend" ] || put_back_data "$1"
    if [ -n "$old_backend" ]; then
        docker tag "$old_backend" "$backend_image" 2>>"$LOG_FILE" || give_up "$1; the old image can't be put back as $backend_image"
        log "$backend_image is the previous image again"
    fi
    if [ -n "$old_frontend" ]; then
        docker tag "$old_frontend" "$frontend_image" 2>>"$LOG_FILE" || give_up "$1; the old image can't be put back as $frontend_image"
        log "$frontend_image is the previous image again"
    fi
    if [ -n "$old_backend" ]; then
        restore_sqlite "$backup" >>"$LOG_FILE" 2>&1 || give_up "$1; the database can't be restored"
        log "Database restored from $backup. The files as they were then are kept in $snapshot"
    fi
    # From here on the family may write to the old database again: it must not be restored a second time
    next_step "$UNDONE" || give_up "$1; $marker can't be renamed"
    start_old_version "$1"
}

# True if something was written through the frontend, the only way in, since the backup: its log has a request that
# changes something and was answered with success. Then the backup is no longer all there is. So it is, too, when that
# log can't be read: nobody knows then
entries_since_backup() {
    local cid since codes
    [ -n "$old_backend" ] && [ -n "$backup" ] || return 1
    cid=$(container_of frontend) && [ -n "$cid" ] || return 1
    since=$(stat -c %Y "$backup" 2>/dev/null) || return 1
    docker logs --since "$since" "$cid" 2>/dev/null \
        | grep -E '"(POST|PUT|PATCH|DELETE) /api/[^"]*" 2[0-9][0-9] ' >/dev/null
    codes=("${PIPESTATUS[@]}")
    if [ "${codes[1]}" = 0 ]; then
        note_used
    elif [ "${codes[0]}" != 0 ]; then
        log "The frontend's log can't be read (docker logs $PREFIX-frontend): whether something was entered since the backup is not known"
        # If Docker is gone the next run asks again
        ! docker_is_there || note "entered=unknown"
        entered=unknown
    else
        return 1
    fi
}

# Once seen, it is noted in the marker: a frontend that is made anew has an empty log, and the backend may not answer later
note_used() {
    [ "$entered" = yes ] || note "entered=yes"
    entered=yes
}
why_used() {
    if [ "$entered" = unknown ]; then
        echo "something may have been entered since the update began (the frontend's log couldn't be read)"
    else
        echo "something was entered since the update began (the frontend's log shows it)"
    fi
}
# True if the new version may have been used
was_used() {
    [ -n "$entered" ] || entries_since_backup
}

# Nothing is undone, so that nothing is lost: all stays as it is, with its marker, and someone has to look
keep_everything() { # <why the update was to be undone> <why nothing is restored>
    docker_is_there || without_docker "$1"
    save_logs
    fail "$1. NOTHING IS RESTORED: $2. The database and the files stay as they are, with everything entered since; $(backend_state). $(about_update). Look at $LOG_FILE and README_DOCKER.md, \"If the log says NOTHING IS RESTORED\""
}

# The new backend is healthy, only the app isn't: it may have been used, so its database is not touched. The frontend
# from before, if the update changed it, may lead to it
keep_new_backend() { # <why the update was to be undone>
    note_used
    if [ -n "$old_frontend" ] && docker tag "$old_frontend" "$frontend_image" 2>>"$LOG_FILE" \
        && compose up -d --no-deps frontend >>"$LOG_FILE" 2>&1 && wait_healthy; then
        echo "$new_backend $new_frontend" > "$REFUSED"
        keep_snapshot 2>>"$LOG_FILE"
        update_is_over
        fail "$1, but the backend is healthy, so it may have been used: Nothing is restored. The new backend stays, with the frontend from before, and they work together. $(about_update)"
    fi
    keep_everything "$1" "the backend is healthy, so it may have been used, and the frontend doesn't lead to it ($status)"
}

# True if the backend's container has the image that the update installs, in place of another
new_backend_is_there() {
    [ -n "$old_backend" ] && [ -n "$backend_cid" ] && [ "$(docker inspect -f '{{.Image}}' "$backend_cid" 2>/dev/null)" = "$new_backend" ]
}

# True if the backend from before is in use after the update stopped it: the update only ever starts the new one, so a
# person has started it, and may have used it
old_version_used() {
    [ "$old_backend" != "$new_backend" ] && started_since_the_stop \
        && [ "$(docker inspect -f '{{.Image}}' "$backend_cid" 2>/dev/null)" = "$old_backend" ]
}

# True if the backend runs, or has run, since an undo stopped it: only a person starts it then
started_since_the_stop() {
    [ -n "$old_backend" ] && [ -n "$backend_cid" ] || return 1
    is_running "$backend_cid" || { [ -n "$stopped_as" ] && [ "$(start_of "$backend_cid")" != "$stopped_as" ]; }
}

# A backend somebody has started and that works may have been used: its database is never written over
leave_as_it_is() {
    local version="the new version"
    [ "$(docker inspect -f '{{.Image}}' "$backend_cid")" != "$old_backend" ] || version="the version from before"
    find_copies
    keeping="Backup from before the update: $backup. ${copies:+$(about_copies). }"
    # What the new version deleted is not put back, so the snapshot must not age out
    ! keep_snapshot 2>>"$LOG_FILE" || keeping="$keeping The files as they were before the update: $snapshot."
    update_is_over
    [ "$version" != "the new version" ] || rm -f "$REFUSED"
    fail "An update was cut off while it was being undone. The backend was started since then and is healthy. Nothing is restored, so what was entered since stays. Running now: $version ($(docker inspect -f '{{.Config.Image}}' "$backend_cid")). $keeping"
}

# Starts the new version of an update that was cut off: by the compose file if its names still stand for that version (the
# update may not have come that far), else the containers as they are
start_new_version() {
    if [ "$(image_id "$backend_image")" = "$new_backend" ] && [ "$(image_id "$frontend_image")" = "$new_frontend" ] \
        && { [ -z "$database_file" ] || same_data || { log "$differs: the containers are started as they are"; false; }; }; then
        compose up -d $APP_SERVICES >>"$LOG_FILE" 2>&1 && compose restart frontend >>"$LOG_FILE" 2>&1
    else
        start_app
    fi
}

# Finishes an update that was cut off (a power cut, a kill). Before any pull: the images' names must still be those of that
# update, and a newer version must not take a database that a broken one may have changed
finish_cut_off_update() {
    local image up healthy="" cid why="An update was cut off, and the new version isn't healthy"
    if [ -e "$STOPPING" ]; then
        read_marker "$STOPPING"
        log "An update was cut off before the new version started, so nothing was changed: starting the app again"
        start_app
        update_is_over
        return
    fi
    if [ -e "$UNDONE" ]; then
        read_marker "$UNDONE"
        log "An update was undone, but the run was cut off or the app not healthy: starting the previous version"
        [ -z "$database_file" ] || same_data || fail "$differs. Put that right and run nas-update.sh again"
        # If that doesn't help, only a newer version can, so the next run may install one: nothing is left to undo
        (start_old_version "An update was cut off while it was being undone")
        docker_is_there && update_is_over
        exit 1
    fi
    if [ -e "$UNDOING" ]; then
        # Whatever runs now, also if someone started it by hand: its database may not be put back yet
        read_marker "$UNDOING"
        why="An update was cut off while it was being undone"
        if started_since_the_stop; then
            start_app
            ! wait_healthy || leave_as_it_is
            # Only the backend's own health says whether it may have been used
            if backend_answers; then
                note_used
                # So that the command below starts the frontend from before, not perhaps the new one that doesn't work
                [ -z "$old_frontend" ] || docker tag "$old_frontend" "$frontend_image" 2>>"$LOG_FILE" \
                    || log "FAILED: $frontend_image can't be given back to the version from before"
                fail "$why. It was started since then: the backend works, the frontend doesn't ($status). Nothing is restored. Start the frontend (sudo docker-compose up -d --no-deps frontend), then run nas-update.sh again"
            fi
        fi
    else
        read_marker "$STARTED"
        if old_version_used; then
            keep_snapshot 2>>"$LOG_FILE"
            update_is_over || exit 1
            log "An update was cut off, and the version from before was started since then: it stays, with what was entered. Nothing is restored (the backup from just before the cut: $backup). The update is made anew"
            return 0
        fi
        # Asked now: "compose up" may make a new frontend, whose log is empty
        was_used
        log "An update was cut off while the new version was being started: starting it and waiting for it"
        up=yes
        start_new_version || up=""
        find_containers    # they may have been made just now
        # "compose up" may fail while the new backend is there already: it is started and asked all the same
        if [ -z "$up" ] && new_backend_is_there; then start_app; fi
        status="docker compose can't start it"
        if { [ -n "$up" ] || new_backend_is_there; } && wait_healthy; then healthy=yes; fi
        if [ -n "$healthy" ]; then
            cid=$backend_cid
            [ -n "$old_backend" ] || cid=$frontend_cid    # the update was only for the frontend
            if [ "$(docker inspect -f '{{.Image}}' "$cid")" = "${old_backend:-$old_frontend}" ]; then
                log "The update was cut off, and the version from before runs and is healthy: nothing to undo"
            else
                log "The update was cut off, but the new version is healthy: the update had succeeded, and nothing is undone"
                rm -f "$REFUSED"
            fi
            local over=0
            update_is_over || over=1
            report_missing || exit 1
            return "$over"
        fi
        save_logs
        ! { new_backend_is_there && backend_answers; } || keep_new_backend "$why"
    fi
    for image in $old_backend $old_frontend; do
        image_id "$image" >/dev/null || give_up "$why; the image from before is gone"
    done
    if [ -n "$old_backend" ]; then
        backup_is_good "$backup" 2>>"$LOG_FILE" || give_up "$why; its backup is gone or damaged"
    fi
    # An undo that touches no data still recreates containers
    [ -n "$old_backend" ] || [ -z "$database_file" ] || same_data || fail "$differs. Put that right and run nas-update.sh again"
    roll_back "$why"
}

# Installs what $changed names
install_update() {
    if [ -n "$old_backend$old_frontend" ] && { [ -z "$backend_changes" ] || [ -n "$old_backend" ]; }; then
        write_marker || not_updating "cannot write to $BACKUP_DIR (disk full?)"
    fi
    if [ -n "$old_backend" ]; then
        # The backup so far was made while the old backend ran. What was written since then would be lost by a rollback,
        # so the backend is stopped first and the backup made once more, from the old image
        log "Stopping the backend; don't switch anything off now (up to $(( HEALTH_TIMEOUT / 30 + 1 )) minutes)"
        docker stop "$backend_cid" >>"$LOG_FILE" 2>&1 || not_updating "the backend can't be stopped"
        # A backend from before that is started after this was started by hand, and may have been used
        [ -z "$marker" ] || note_stop
        make_backup "$backup" || { about_journal; not_updating "database backup failed"; }
        take_snapshot 2>>"$LOG_FILE" || not_updating "no snapshot of the files in $files_dir can be made"
    fi
    if [ -n "$marker" ]; then
        next_step "$STARTED" || not_updating "$marker can't be renamed"
    fi
    compose up -d $APP_SERVICES >>"$LOG_FILE" 2>&1 || roll_back "docker compose up failed"
    # nginx resolves the backend's address once at startup; a recreated backend may have a new one
    # (also without a new image: after an edit of the compose file)
    if [ "$(container_of backend)" != "$backend_cid" ]; then
        compose restart frontend >>"$LOG_FILE" 2>&1 || roll_back "restarting frontend failed"
    fi
    if ! wait_healthy; then
        save_logs
        roll_back "app not healthy after ${HEALTH_TIMEOUT}s ($status)"
    fi
    local over=0
    update_is_over || over=1
    rm -f "$REFUSED"
    report_missing || fail "Update complete, backend healthy, but look at the files (above)"
    return "$over"
}

# Runs one of the two functions above so that Ctrl-C, a closed terminal or a "stop" can't end it half way, with the app
# down: in a process group of its own ("set -m"), as Ctrl-C goes to a terminal's whole group, with it to every docker
# command, and those don't ignore it
protected() {
    trap '' HUP INT TERM
    set -m
    { ln -sfn "$BASHPID" "$LOCK"; "$@"; } </dev/null &
    set +m
    wait $! || exit 1
    ln -sfn $$ "$LOCK"
    trap - HUP INT TERM
}

# The end of a run in which all went well
finished() {
    log "$1"
    exit 0
}

# --- the run -----------------------------------------------------------------------------------------------------------

log "Checking for updates in $APP_DIR (project: ${COMPOSE_PROJECT_NAME:-default})"
if ! compose config >/dev/null 2>>"$LOG_FILE"; then
    # An update cut off before the new version started: the app must not stay stopped for this
    if [ -e "$STOPPING" ]; then
        read_marker "$STOPPING"
        # shellcheck disable=SC2086  # ids, split on purpose
        docker start $containers >>"$LOG_FILE" 2>&1
    fi
    fail "there is a mistake in $APP_DIR/$compose_file or .env, not updating (reason in $LOG_FILE, or run: ${COMPOSE[*]} config)"
fi
backend_image=$(wanted_image backend)
frontend_image=$(wanted_image frontend)
if [ -z "$backend_image" ] || [ -z "$frontend_image" ]; then
    fail "$APP_DIR/$compose_file names no image for the backend or the frontend, not updating"
fi
find_containers
if [ -e "$STOPPING" ] || [ -e "$STARTED" ] || [ -e "$UNDOING" ] || [ -e "$UNDONE" ]; then
    protected finish_cut_off_update
    find_containers
fi

compose pull --quiet $APP_SERVICES >>"$LOG_FILE" 2>&1 || not_updating "docker pull failed (network or registry login?)"
# A pull can end well without an image, e.g. one that isn't public and has a "build:" line: then nothing is stopped
for image in "$backend_image" "$frontend_image"; do
    image_id "$image" >/dev/null || not_updating "$image isn't there after the pull (the image's name in $compose_file, or a package that isn't public)"
done
changed=""
needs_update backend "$backend_image" && changed="$changed backend"
needs_update frontend "$frontend_image" && changed="$changed frontend"
case "$changed" in *backend*) backend_changes=yes ;; *) backend_changes="" ;; esac

# Back up the database: every night when it changed since the last backup, and always before an update
if [ -n "$backend_cid" ]; then
    has_database=yes
else
    # A first installation, or a database whose container was removed ("docker-compose down")
    probe=$(compose_probe) || fail "cannot look for a database, not updating (reason in $LOG_FILE)"
    database_url=$(probed url)
    has_database=yes
    if [ -z "$(probed database_is)" ]; then
        has_database=no
        # Then files without a database are a slip in compose.yaml: the app would start anew, and show none of them
        if [ -n "$(probed has_files)" ] || [ -n "$(find data/files -name @eaDir -prune -o -type f -print 2>/dev/null | head -n1)" ]; then
            fail "there are files but no database at $(probed database) (as compose.yaml's backend sees it): look at $compose_file, nothing is started"
        fi
    fi
fi
case "$database_url" in
    sqlite:///*) ;;
    *) fail "the backend's DATABASE_URL is not a sqlite:/// URL, so its database can't be backed up; not updating" ;;
esac
stamp=$(date '+%Y%m%d-%H%M%S')
previous_backup=$(ls -1t "$BACKUP_DIR"/jobs-*.gz 2>/dev/null | head -n1)
backup="$BACKUP_DIR/jobs-$stamp.sqlite.gz"
if [ "$has_database" = no ]; then
    log "No database to back up yet (first installation)"
    backup=""
elif ! make_backup "$backup"; then
    about_journal
    not_updating "database backup failed"
elif [ -z "$changed" ] && [ "$FORCE" -eq 0 ] && [ -n "$previous_backup" ] \
    && cmp -s <(gzip -dc "$backup") <(gzip -dc "$previous_backup"); then
    # Nothing changed since the last backup, and no update follows
    rm -f "$backup"
    backup="$previous_backup"
else
    log "Database backup: $backup"
    # Delete a backup only if it is beyond the newest $BACKUP_KEEP and older than $BACKUP_MIN_DAYS days
    ls -1t "$BACKUP_DIR"/jobs-*.gz 2>/dev/null | tail -n +$((BACKUP_KEEP + 1)) | while read -r old; do
        if [ -n "$(find "$old" -mmin +$((BACKUP_MIN_DAYS * 24 * 60)))" ]; then
            rm -f "$old" && log "Removed old backup $(basename "$old")"
        fi
    done
    # A snapshot of the files goes with its database backup (none of an update that is still open)
    for old in "$BACKUP_DIR"/jobs-*.files; do
        [ ! -d "$old" ] || [ -e "${old%.files}.sqlite.gz" ] || [ -e "$STARTED" ] || [ -e "$UNDOING" ] || rm -rf "$old"
    done
fi

if [ -z "$changed" ] && [ "$FORCE" -eq 0 ]; then
    # Nothing to install, but report a broken app (e.g. a backend crash-looping
    # after a change to .env) instead of calling it up to date
    ! start_if_stopped || log "The app was stopped and is started again"
    if ! wait_healthy; then
        save_logs
        fail "up to date, but the app is not healthy ($status); last logs in $LOG_FILE"
    fi
    finished "Up to date"
fi
if [ -n "$changed" ] && [ "$FORCE" -eq 0 ] \
    && [ "$(image_id "$backend_image") $(image_id "$frontend_image")" = "$(cat "$REFUSED" 2>/dev/null)" ]; then
    # The pull has given the names to the refused images: "docker-compose up -d" must not install them
    give_name_back "$backend_cid" "$backend_image"
    give_name_back "$frontend_cid" "$frontend_image"
    not_updating "this version (new:$changed) was tried before and undone, so it isn't tried again until another is published, or with nas-update.sh --force"
fi
# Before anything is stopped or made anew: the backend to come must have the data that the present one has
if [ -n "$backend_cid" ]; then
    find_data || not_updating "the database or the files folder of the backend can't be found on this machine"
    ! linked_files || not_updating "$(about_link)"
    same_data || not_updating "$differs"
fi
log "Updating:${changed:- (forced)}"

# Keep the running images as :previous, so pruning can't remove them and a
# rollback stays possible (see "Rolling back an update" in README_DOCKER.md).
# Named after the image in the compose file: that name leads back to them
keep_image() { # <service> <image in the compose file> <container>; leaves the id in $kept
    local previous
    kept=""
    case "$changed" in *"$1"*) ;; *) return 0 ;; esac
    [ -n "$3" ] || return 0
    case "$2" in
        *@*|*:previous|*:previous-*) not_updating "$2 ($1 in $compose_file) couldn't be undone if it is broken (name the image with a tag like :latest)" ;;
    esac
    previous=$(previous_name "$2")
    if ! kept=$(docker inspect -f '{{.Image}}' "$3") || ! docker tag "$kept" "$previous" 2>>"$LOG_FILE"; then
        not_updating "the current $1 image can't be kept"
    fi
    log "Kept current $1 image as $previous"
}
keep_image backend "$backend_image" "$backend_cid"
old_backend=$kept
keep_image frontend "$frontend_image" "$frontend_cid"
old_frontend=$kept

# A rollback must be able to reach the files; better not to update than to find out then
if [ -n "$old_backend" ]; then
    list_files >/dev/null 2>>"$LOG_FILE" || not_updating "the files folder of the backend can't be read"
    ! odd=$(odd_name) || not_updating "a file or folder in $odd has a line break in its name, which an undo couldn't bring back: rename it there (\"ls -l\" shows such a name on two lines), then run nas-update.sh again"
fi

protected install_update

# Remove superseded (dangling) images to save disk space
docker image prune -f >/dev/null 2>&1

finished "Update complete, backend healthy"

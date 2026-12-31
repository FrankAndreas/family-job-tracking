#!/usr/bin/env bash
# Says whether a change touches what scripts/test-nas-update.sh tests: exit code 0 if it does, 1 if not. That test takes
# half an hour, so pull requests run it only then; main always does, before images are built (.github/workflows).
#   scripts/update-test-needed.sh <commit before> <commit after>
# When in doubt, e.g. for a commit that isn't there, it is needed.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.." || exit 0
before=${1:?} after=${2:?}

needed() { echo "needed: $1"; exit 0; }

changed=$(git diff --name-only --no-renames "$before" "$after") || needed "the change can't be read"
while IFS= read -r file; do
    case "$file" in
        # The queries of the app's pages, and Go's own tests
        backend/internal/db/q/* | backend/internal/db/queries/* | *_test.go) ;;
        # The scripts, the containers they start, and this decision
        scripts/nas-update.sh | scripts/test-nas-update.sh | scripts/update-test-needed.sh | docker-compose.yml | \
            backend/Dockerfile | backend/.dockerignore | frontend/Dockerfile | frontend/nginx.conf | \
            .github/workflows/pr-checks.yml) needed "$file" ;;
        # The backend's commands (backup, restore, healthcheck), its database, its files, and the libraries for them
        backend/go.mod | backend/go.sum | backend/cmd/* | backend/internal/db/* | backend/internal/config/* | \
            backend/internal/files/*) needed "$file" ;;
    esac
done <<<"$changed"

# The test runs commands of the README: its code blocks count, not its text
code() { git show "$1:README_DOCKER.md" | awk '/^ *```/ { inside = !inside } inside || /^#/'; }
old=$(code "$before") && new=$(code "$after") || needed "README_DOCKER.md can't be read"
[ "$old" = "$new" ] || needed "commands in README_DOCKER.md"
echo "not needed"
exit 1

# Family Job Tracking

A small self-hosted app to keep track of job and apprenticeship applications: every company, and a
timeline of everything that happened (sent, followed up, reply, interview, offer, …), including the
e-mails and their attachments. Built for a family: the applicant and a parent both log in through the family hub
(FrankAndreas/family-hub) and see everything.

- **Overview**: counts per status, the applications that need a follow-up, search and filters.
- **Timeline per application**: events with notes and files; files are stored on the NAS with
  readable names (`files/migros/2026-10-15_migros_Lebenslauf.pdf`).
- **E-mails into the timeline**: each application has its own address
  (`bewerbungen+a7k2@your-domain`); put it in BCC or forward mails there and they appear in the
  timeline. Mails without such an address land in the inbox for one-click assignment.
- **Vorschläge:** anyone posts a link to an open apprenticeship (in the app, or by mailing it to
  `bewerbungen+vorschlag@your-domain`); the page title fills in the position, duplicates are
  flagged, and "Bewerben" turns a suggestion into an application.
- **Unterlagen:** school reports, certificates and tests, CV and cover letter in one place, by
  category; one click builds the application dossier as a single PDF in the usual order (photos
  from the phone become A4 pages).
- **Calendar feed:** each person can subscribe to the interviews and trial days on their phone, by a secret link.
- **Daily reminder** by e-mail (via Resend) when a follow-up is due, a suggestion is new or its
  deadline is near.

The UI is German. Stack: Go + SQLite, React + Vite + Tailwind, nginx, a Cloudflare Email
Worker; runs as two Docker containers next to family-budget-dashboard and family-chore.

## Install
See [README_DOCKER.md](README_DOCKER.md) for the NAS setup, Cloudflare and Resend.

## Development

Go only runs in Docker (nothing to install):

```bash
scripts/go-dev.sh go test ./...                   # backend tests (the first run builds the dev image)
scripts/go-dev.sh go vet ./...
scripts/go-dev.sh sqlc generate                   # after changing a query

mkdir -p data/dev
# Logins come from a family hub on the network (family-hub: scripts/dev-backend.sh, port 8086)
docker build -t family-jobs backend
docker run --rm -p 127.0.0.1:8000:8000 --user "$(id -u):$(id -g)" -v "$PWD/data/dev:/app/data" \
  -e DATABASE_URL=sqlite:////app/data/dev.db -e DATA_DIR=/app/data -e HUB_URL=http://<hub address>:8086 family-jobs

cd frontend && npm install && npm run dev         # http://localhost:5173, proxies /api to :8000
cd cloudflare/email-worker && npm install && npm test
```

Browser tests (`e2e/`): the pages in Chromium, desktop and phone, with axe checking every page for accessibility.
They start the frontend themselves (port 3120) and answer its API requests from `e2e/tests/api.ts`, typed with the
frontend's types: no backend or hub needed.

```bash
cd e2e && npm install && npx playwright install chromium
npm test                                          # npm run type-check: the answers still match the types
```

Asking the hub who is logged in, and the tests' fake hub, come from family-hub's Go module
(`github.com/frankandreas/family-hub/go` in `backend/go.mod`).

The design is in `docs/superpowers/specs/2026-10-15-family-job-tracking-design.md`.

The backend was written in Python until December 2026. Comments in `backend/` that name a `.py` file mean that code, which
is in the history up to commit `fb158ac`, and so are the scripts that made the tables in the `testdata/` folders: what
Python answered, which the tests still compare with.

After changing `scripts/nas-update.sh` or `docker-compose.yml`, run `scripts/test-nas-update.sh`: it runs
real containers, also of the last Python image, breaks updates, cuts the power, and checks that no data is lost. It takes a while;
`PART=1/3 PORT=8142`, `PART=2/3 PORT=8152` and `PART=3/3 PORT=8162` can run side by side.

## Pre-commit checks

`.githooks/pre-commit` runs the fast checks CI runs (lint, types) for the parts a commit touches. `npm install` in `frontend/` enables it; or once per clone: `git config core.hooksPath .githooks`. Skip once with `git commit --no-verify`.

## License

MIT, see [LICENSE](LICENSE).

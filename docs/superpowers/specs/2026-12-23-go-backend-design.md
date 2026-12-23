# The job tracking backend in Go — design

Date: 2026-12-23 · Size: **medium** (go-migration skill) · Status: approved (2026-12-23)

## Why

The NAS has 1.75 GB RAM and swaps. The family's apps move from Python to Go one by one, because the same work takes a
fraction of the memory (inventory 76 → 9 MiB, hub ~100 → 22, brightville ~58 → 12.5 at rest). This app has about 3,500
lines and 235 Python test functions, with mails, PDFs, photos and a daily reminder.

## Goals

- A **drop-in** Go backend in `backend-go/`. It keeps:
  - the same API: routes, JSON values, refusals (status and `detail`) and German texts;
  - the same database file and schema, and the same `files/` folder with the same file names;
  - the same frontend, nginx configuration and Cloudflare email worker;
  - the same environment variables: `DATABASE_URL`, `DATA_DIR`, `TZ`, `HUB_URL`, `HUB_PUBLIC_URL`, `HUB_APP_KEY`,
    `APP_URL`, `INBOUND_SECRET`, `RESEND_API_KEY`, `MAIL_FROM`.
- **The way back stays open:** Python can take over the database and the files at any time.
- `scripts/nas-update.sh` switches Python ↔ Go, with a backup and an automatic way back.

## Non-goals

- New features, API clean-ups or a schema change. The backend is frozen from this design until the NAS switch;
  dependency updates and urgent fixes go on, and a fix is made in both backends.
- A migration runner in Go. It comes with the first schema change after the switch.
- Types generated from the API: the frontend's are written by hand and stay so.
- Moving the mail reader into the shared family-hub module. That can follow once this app and the budget run on Go.

## Anti-goals (a failure even if it "works")

- A mail lost, or filed under the wrong company.
- A document or attachment lost, or a row that points to a file which isn't there.
- A dossier that silently lacks a page.
- A reminder sent twice a day, or not at all.
- A suggested link that reaches into the home network.
- Real data touched: the NAS database, `data/`, `.env` files, real keys.

## Approaches

**The backend:** a complete Go port beside Python, switched by the image name, as in the earlier apps. Go in front of
Python would need more memory during the move; rewriting in place loses the reference and the way back.

**Merging PDFs for the dossier**

1. **`qpdf`, one short process at a time (picked).** From Debian; its memory is returned when it ends, and a broken PDF
   can't take the backend down. It takes PDFs that are locked only against editing.
2. Poppler's `pdfunite`, whose sibling tools the budget uses to read receipts. Tried on invented PDFs: it refuses
   the ones locked against editing, which Python takes.
3. `pdfcpu`, a Go library: no extra package, but expected to be stricter with odd scans (not tried), and large PDFs
   would use the backend's own memory.

**Code from the budget's port:** copied, with the commit it came from (picked). Sharing it as a module now would tie this
port to an unmerged branch and a new hub release.

## How

### Stack

Huma on `net/http`, sqlc, `mattn/go-sqlite3`, slog and the shared module `github.com/frankandreas/family-hub/go` v0.3.0
(hub client, fake hub, pictures), in the budget port's versions. Built in `golang:…-trixie`, run in
`debian:trixie-slim` with `libvips42t64`, `qpdf` and `ca-certificates`, `MALLOC_ARENA_MAX=2` and
`VIPS_BLOCK_UNTRUSTED=1`. Binary: `family-jobs`; image: `ghcr.io/frankandreas/family-job-tracking/backend-go`; user
999:999; port 8000. Commands: `serve`, `healthcheck`, `backup <path|->`, `restore <path|->`.

| From the budget's `backend-go` (seen at `6022392`) | Here |
|---|---|
| `mail`, `pytext`, `memtrim`, `apierr` | copied, extended where needed |
| `pdf` | its process runner, with `qpdf` |
| `db` (backup, restore), `auth`, uploads, CSV/ZIP, `apitest` | templates |
| parity, contract and memory scripts; `nas-update.sh` and its test | adapted |

### Database

- There is no schema version in this database. Go compares its tables and columns with today's schema and refuses to
  start, naming what is missing. Databases made fresh and ones upgraded over time differ in column order and in how
  `hub_id` is unique; both are accepted.
- An empty database gets today's schema and the settings row.
- **Not ported:** the upgrade from the PIN days and linking old people by name. An older backup is first started with the
  last Python image **and someone logs in there once**, because Python links the people at the first login;
  README_DOCKER.md says so. Go refuses a database that has people but none linked to the hub: it would hide them all and
  lose their addresses and reminders. The Python tests of these become exceptions.
- Stored values are as Python writes them: times as `YYYY-MM-DD HH:MM:SS.ffffff` in UTC, dates as `YYYY-MM-DD`,
  booleans as 0/1.
- One connection, foreign keys on. **No hub, Resend or web request, and no picture, PDF or large file work while it is
  held.** A write finishes when the client hangs up.

### Logins

As in `auth.py` and `hub_people.py`, on the shared hub client:

- from outside (`Cf-Connecting-Ip`) only Cloudflare Access's login counts; at home `Authorization: Bearer`, else the
  `hub_session` cookie;
- changes with the cookie, and all from outside, need `X-Requested-With: jobs`;
- `not_logged_in`, `csrf`, `no_access`, `admins_only`, `hub_unavailable`, and `X-Hub-Renew`;
- refreshing the people: once a minute, one at a time, forced for a new person, role or theme, with the waiting rules
  of today; swapped names, removed people, addresses shared by the hub.

Open without a login: `/health`, `GET /api/hub`, and `POST /api/inbound`, which has its own secret. A test lists all
routes that answer without a login.

### Incoming mails (the riskiest part)

- `mail` is the budget's reader. Added: attachments as `iter_attachments` finds them, a forwarded mail as `.eml`, names
  for unnamed attachments (Python's own type table), several addresses in a header, links of the HTML part, and this
  app's HTML-to-text rules.
- **Nothing is lost:** a mail that can't be read is kept as `.eml` in the inbox and shown as an error, as today. If saving
  fails, the worker gets an error and its own rules apply.
- The `.eml` is stored byte for byte.
- The rules for tags, forwards, senders, duplicates and suggestion links are ported 1:1.
- Both readers get the same invented mails (Outlook, Gmail, Apple and GMX shapes, encoded words, charsets, nested parts,
  broken ones); every field is compared. Outcomes made by Python are kept as test data.

### Files

- Names and folders as `files.py` makes them, including umlauts, counters and the 40/80 character limits. No path leaves
  the files folder.
- Files are written before their row; if the row isn't saved, they are removed. Moves are undone when saving fails.
- Uploads: at most 25 MB each. The types allowed for documents come from the extension, never from the browser.

### Dossier

- Order, parts, skipped documents and their German reasons as today. Each PDF is checked by itself first, so one that
  fails leaves nothing behind.
- `qpdf` runs with 30 s, 512 MiB of memory, a limit on its output, a small environment without the app's secrets, and
  one at a time. It stops with the app. Success with warnings counts as success.
- **Photos:** the shared `pictures.Fit` (at most 1240 × 1754 px, quality 80, upright, never enlarged), centred on an A4
  page that Go writes itself. At most 178,956,970 pixels, where Pillow refuses.
- *My call:* converted photo pages and the finished PDF are temporary files, not memory. Pages are kept while the
  photo is unchanged (at most 64) and removed at the start.

### Reminders

- Checked at the start and every 15 minutes; "today" is the local day of `TZ`. The digest, subjects, texts and retry
  after a failure are 1:1. Tested across midnight and both clock changes.
- Resend: same request, 20 s, no redirects followed.

### Page titles of suggested links

Same limits: http(s) on ports 80 and 443, 5 s in all, 1 MB, 3 redirects. The host is looked up once, every address must
be public, and the connection goes to the address that was checked, also after a redirect. No proxy settings are used.
"Public" is Python's `is_global` as an explicit list, compared with Python on a table of addresses.

### Export

The CSV files are identical byte for byte (BOM, semicolons, line ends, quoting, `True`/`False`), and the files folder is
in it as today. The ZIP container itself may differ. It is written to a temporary file, not to memory.

### Errors

`detail` is a text or code, or for a 422 a list with `msg`, which the frontend shows. The app's own German messages
(`Value error, Firma fehlt`) stay as they are.

## Tests and proof

- Each Python test gets a Go test with the same assertions, or a written reason in an exceptions list; CI checks it.
- **Contract check:** one scripted session against both backends compares values, refusals, stored rows and file names,
  with a parent, a child, a removed person, and access from outside. Every allowed difference is named.
- **Crossing over:** the same data folder Python → Go → Python, with mails, uploads and documents at each step.
- **PDFs:** normal, locked against editing, locked with a password, cut off, broken, endless.
- **Memory:** at rest, and 30 s after a 25 MB upload, a 20 MB mail, a dossier with ten photos and an export.
- The browser tests answer for the API themselves, so they don't test the backend and stay as they are.
- Reviews after the data, login, mail and file tasks, and one of the whole branch with a security part.

All data is invented. Go runs only in Docker. Before building images, `/home` needs at least 3 GB free.

## The switch

- `nas-update.sh` becomes the budget's version with its test, taken over once its open edits are committed there: it
  switches both ways, backs up through either backend, returns to the old image and database if the new backend doesn't
  get healthy, and survives a power cut. Before it puts an older database back, it copies files changed since that backup
  aside and says so in the log.
- Going back by hand never restores a database: only the image name changes.
- `docker-compose.yml`: a healthcheck that works with both backends, and `GOMEMLIMIT=64MiB`.
- `README_DOCKER.md`, "Trying the Go backend": the steps, the way back, and a checklist: log in at home and outside, add
  an event with a file, send in a mail and forward one, build the dossier, send a test reminder, export, memory, next
  morning's log.
- CI publishes `backend-go` beside `backend`, after the same tests.

**Pull requests:** 1. this move (merging it changes nothing on the NAS); 2. after the trial, on Andreas's word: Go
becomes `backend/`, Python goes, both image names are published; 3. once the NAS names `backend`: `backend-go` leaves
the CI.

**Andreas's alone:** approving design and plan, merging, making the package public, everything on the NAS.

## Deliberate differences

The list grows with the port; each one is checked against the frontend.

- **Requests are read strictly:** no `"5"` for a number, no `1` for true. Pydantic's own English texts of a 422 may differ.
- **`qpdf` repairs some damaged PDFs** that Python skips as "PDF nicht lesbar".
- **Photos aren't byte-identical** to Pillow's; transparency becomes white.
- **The technical text of an unreadable mail** (`parse_error`) is worded differently.
- **A database that isn't on today's schema** stops the start; Python upgraded it.
- `/docs`, `/redoc` and a slash at a path's end don't exist.

## Python's faults, copied and fixed later

Each gets its own PR after the port:

1. A **test reminder** counts as the daily one (`last_reminder_sent_at`): suggestions made before it are no longer "new" in
   the next real reminder.
2. Deleting an application, event, attachment or document removes its **files before the database is saved**; if saving
   fails, the row points to nothing.
3. **Attachments deeper inside a mail aren't listed:** a PDF in a formatted mail from Apple Mail or an iPhone, and one in a
   signed mail (which shows an empty `anhang-1` instead). The `.eml` is kept whole and holds them.
4. A **suggested link to the home's own public address** reaches the NAS or router on ports 80 and 443; only the page's
   title comes back, and only to somebody logged in.

## Left to the builder

Packages inside `backend-go/`, how queries are split between sqlc and hand-written SQL, commits, test helpers, and how
the tasks are cut (expected: 8 to 10).

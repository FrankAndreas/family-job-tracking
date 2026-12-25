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

The list grows with the port; each one is checked against the frontend. After each line: what somebody would notice.

**Requests and answers**

- **Requests are read strictly:** no `"5"` for a number, no `"yes"` for true, dates only as `YYYY-MM-DD`, no number and no
  lower-case `z` as an event's time, no `1.0` as an id. The page sends none of these; only hand-made requests do.
- **The English text of a 422** for a wrong or too long value is Huma's ("expected length <= 200"); a wrong date may
  appear twice and a wrong time says "Invalid value". The app's own German texts are the same. The page shows the text.
- **A JSON body over 1 MiB** is refused with 413: somebody pasting a book into a note.
- **The guards answer before the body is read:** a broken request without a login is 401, not 422 or 400.
- **Broken multipart forms** are judged differently (accepted with bare line ends or text before the first boundary,
  400 for one cut off inside a part's headers, where Python saved without that part); a body that breaks off is 400,
  not 500. Browsers send none of these.
- **HTTP details:** `HEAD` answers like `GET` (on the dossier it builds it), `//health` redirects, `Allow` lists more, a
  broken `Range` is 416 and not 400, a 204 names no content type, long answers come in chunks, files have other `ETag`s,
  a refusal that didn't read the body closes the connection. Nothing to notice.
- `/docs`, `/redoc` and a slash at a path's end don't exist; `/openapi.json` stays, with Huma's content.

**Start, database and files**

- **A database that isn't on today's schema** stops the start, one with unknown tables or columns too, and one whose
  people were never linked to the hub; Python upgraded or ignored it. A missing database folder and an invalid `TZ`
  also stop the start. Noticed as a backend that doesn't come up, with the reason in the log.
- **A move never overwrites a file,** and is undone when saving fails; files of rows that can't be saved are removed. A
  company folder mounted on its own would make a move fail. New files are fsynced.
- **Invalid bytes in a mail's fields** are stored as `U+FFFD`.

**Mails**

- **A mail attached to a mail** is kept byte for byte; Python writes it anew, so its size differs, and Python can't read
  some of them at all.
- **Limits make the whole mail unreadable** (it is kept in the inbox): parts nested over 100, over 500 parts, over
  20,000 header lines, very long headers, a uuencoded part that grows when decoded.
- **Rare charsets** (utf-7, EBCDIC and a few more) make a mail unreadable; broken East Asian text shows other
  replacement signs.
- **The technical text of an unreadable mail** (`parse_error`) may be worded differently.
- **Small rules:** a sender's domain is compared literally (`_` and `%` are no wildcards); a date whose local day is in
  the year 10000 is stored, not a 500; an application deleted while its mail is stored files the mail as if it never
  existed. The log names no address, subject or file name.

**Suggested links**

- **A link Python fails on with a 500** (broken brackets and the like) is compared as text and accepted.
- **An IPv6 address that carries an IPv4 one** (NAT64, IPv4-compatible) is only public if that one is too.
- **A page from a server that closes the connection after it** gives a title; Python shows none (found by the proof).
- **Titles of odd pages** may differ (a repeated meta attribute, rare charsets, non-ASCII host names).
- **A link without a title** is logged by the kind of failure only; Python logs the link.

**Dossier**

- **`qpdf` puts it together,** so bookmarks and document information aren't carried over.
- **Damaged PDFs:** `qpdf` takes some that Python skips as "PDF nicht lesbar", and refuses some that Python takes
  (damaged object streams, a broken object even if unused, a reference to nothing, a page tree using a part twice, a cut
  `%%EOF`, badly written document information, a PDF without pages). The preview names a refused one; print it to a new
  PDF.
- **Limits are new:** a PDF that takes over 30 s, 512 MiB or too much output is listed as skipped in the preview, and
  the download is refused with the document's name rather than made without it; a full or failing disk is an error too.
  The page only says "Dossier konnte nicht erstellt werden"; the preview shows which document.
- **Photos aren't byte-identical** to Pillow's; transparency becomes white (Python: black), 16-bit grey stays readable,
  CMYK photos have other colours. TIFF, BMP or AVIF under a photo's name are refused.
- **The preview's size** is that of another PDF.

**Reminders and export**

- **Resend's redirects aren't followed** (Python followed them and counted the mail as sent), no proxy is used, 20 s
  is the time in all, and the key is masked in a stored refusal. A network failure's reason is worded differently (the
  settings page shows it). A database error during a test mail is a 500, not a 502. In the log, an e-mail address in
  Resend's reason is masked.
- **The export:** the ZIP container differs and has no `Range` or cache headers; a link leading out of the files folder
  is left out; a folder that can't be read is an error, not a shorter ZIP; a file from before 1980 is dated 1980.

## Python's faults, copied and fixed later

Each gets its own PR after the port. They are fixed in Go only, which runs on the NAS since 2026-12-24; Python keeps them
until it is deleted. So `scripts/proof.sh` reports every fixed one as a difference: it was the proof of the port.

Fixed: 3 (PR 98); 1, 5, 6 and 11 (PR 99); 2, 7, 8, 9 and 10 (PR 101). Left as it is: 4, because the app can't know the
home's public address.

1. A **test reminder** counts as the daily one (`last_reminder_sent_at`): suggestions made before it are no longer "new" in
   the next real reminder.
2. Deleting an application, event, attachment or document removes its **files before the database is saved**; if saving
   fails, the row points to nothing.
3. **Attachments deeper inside a mail aren't listed:** a PDF in a formatted mail from Apple Mail or an iPhone, and one in a
   signed mail (which shows an empty `anhang-1` instead). The `.eml` is kept whole and holds them. **Fixed:** files are found
   at any depth, and a mail that is nothing but a file shows it; pictures that belong to the formatted text (logos) stay out.
4. A **suggested link to the home's own public address** reaches the NAS or router on ports 80 and 443; only the page's
   title comes back, and only to somebody logged in.
5. If the **reminder went out but its result can't be saved**, it is sent again every 15 minutes.
6. An accepted **answer of Resend that breaks off** counts as not sent, so the mail goes again.
7. **CSV cells aren't guarded** against spreadsheet formulas (a company or subject starting with `=`).
8. A file **moved or deleted while an export runs** can be missing from the ZIP.
9. `wants_reminders: null` in one's own account is a **500** (the page never sends it).
10. A **form that ends inside a file** but has the announced length is saved without that file and without an error.
11. A **reminder time from 23:46 on** can be skipped every day: the check runs every 15 minutes and "due" ends at midnight.

## Results of the proof (2026-12-23)

`scripts/proof.sh` repeats all of it in about 5 minutes; both backends run as their images with `docker-compose.yml`'s
settings, in a Docker network without a way out, with stand-ins for the hub, Resend and the linked pages.

- **Parity:** all 235 Python tests have a Go test of their name, but 4 with a reason (the upgrade from the PIN days and
  the linking of old people by name).
- **Contract:** 0 differences beyond those named one by one in `scripts/contract_stack.py`. All 47 routes met with a
  success, all 227 refusals (route, status, text) answered alike; answers, all table rows and all paths and file
  contents compared after every request; the 111 mails of `mail-values.py` posted twice to both.
- **Crossing over:** each backend goes on with the other's database and files, and one folder went Python → Go → Python
  and Go → Python → Go: same answers for everything made before, same logins, and a start changes no row and no file.
- **Deliberate fault:** an attachment's size one too high and a dismiss answering 200 instead of 204, in a copy of Go:
  both found, the check fails.
- **Memory** in MiB. "Own" is the container's anonymous memory and swap, RSS the app's process with the code of its
  libraries (the part named), cgroup counts the file cache too. 30 s after each step:

| Step | Go own | Go RSS (of it libraries) | Go cgroup | Python own | Python RSS | Python cgroup |
|---|---|---|---|---|---|---|
| At rest, fresh start | 10.6 | 39.8 (29.2) | 14.6 | 75.3 | 98.8 | 82.3 |
| 25 MB upload | 9.3 | 38.6 (29.3) | 38.5 | 78.4 | 102.9 | 110.5 |
| 20 MB mail | 11.4 | 40.9 (29.5) | 75.0 | 117.0 | 141.5 | 183.6 |
| Dossier, ten 12-megapixel photos | 14.0 | 51.2 (37.1) | 131.9 | 152.8 | 178.8 | 267.1 |
| Export | 14.9 | 52.0 (37.1) | 132.7 | 153.7 | 179.7 | 268.0 |

  Most during a step: Go own 63.1 (mail), 37.9 (dossier); Python own 259.1 (mail), 244.0 (dossier). The goal (under
  40 MiB 30 s after each) holds for the memory that is the app's own. The process's RSS is above it after the mail, the
  dossier and the export, by the code of libvips and the other libraries, which the kernel can drop.

## Left to the builder

Packages inside `backend-go/`, how queries are split between sqlc and hand-written SQL, commits, test helpers, and how
the tasks are cut (expected: 8 to 10).

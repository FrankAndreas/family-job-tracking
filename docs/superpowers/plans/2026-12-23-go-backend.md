# Job Tracking Backend in Go — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan
> task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A drop-in Go backend in `backend-go/` that answers exactly as the Python one does, on the same database, files and
environment, so the NAS can switch either way by the image name.

**Architecture:** `backend-go/` sits next to the untouched Python backend: Huma on `net/http`, sqlc over SQLite with one
connection. Rules live in plain packages; only `internal/api` and `internal/auth` know HTTP. PDFs are merged by `qpdf` in
short processes, photos go through the shared pictures module (libvips), logins through its hub client.

**Tech Stack:** Go and library versions exactly as the budget's `backend-go/go.mod` (Huma v2.41.0, go-sqlite3 v1.14.55,
`github.com/frankandreas/family-hub/go` v0.3.0, `golang.org/x/net`, `golang.org/x/text`), sqlc v2, `log/slog`, `time/tzdata`.

**Spec:** `docs/superpowers/specs/2026-12-23-go-backend-design.md`

## Global Constraints

- **Python is the reference.** No task changes `backend/`, `tests/`, `frontend/`, `cloudflare/` or `e2e/`. Where this plan and
  the Python code disagree, Python wins, except for the spec's "Deliberate differences". A new difference goes into the
  task's report, never silently into the code. The spec's "Python's faults" are copied, not fixed.
- **No new features, no schema change.**
- **Names:** module `github.com/frankandreas/family-job-tracking/backend-go`, binary `family-jobs`, image
  `ghcr.io/frankandreas/family-job-tracking/backend-go`.
- **"Budget"** is `git -C ~/work/family-budget-dashboard show c6e67bc:<path>`, always that commit, read-only. A copied file
  names it in its package comment ("From the budget's backend-go, c6e67bc"). Nothing about money or receipts stays in it.
- **Refusals:** `{"detail": "<German text or code>"}`; a 422 of a body is `{"detail": [{"msg": …}]}`, with
  `Value error, <text>` for the app's own rules (`Firma fehlt`, `Titel fehlt`, `Name fehlt`, `Ungültige E-Mail-Adresse`,
  `Der Link muss mit http:// oder https:// beginnen`). It never repeats what was sent.
- **Guard order,** before the body is read: no login → 401 `not_logged_in` with `WWW-Authenticate: Bearer`; a change with the
  cookie or from outside without `X-Requested-With: jobs` → 403 `csrf`; hub down → 503 `hub_unavailable`; no access → 403
  `no_access`; then `admins_only`.
- **One database connection.** The writes of one change run in one `db.InTx`, using only its `tx`. No hub, Resend or web
  request, no `qpdf`, picture, mail parsing, or reading or writing of file contents while it is held.
- **Files and rows:** a new file is written first (created exclusively, so two uploads never share a name), then its row;
  if the row fails, the file is removed. Moves are undone if saving fails.
- **Stored values byte-identical to Python's:** times `YYYY-MM-DD HH:MM:SS.ffffff` (naive UTC), dates `YYYY-MM-DD`, booleans 0/1.
- **Writes finish when the client hangs up** (detached context).
- **Limits:** 25 MiB (`25 * 1024 * 1024`) per upload and per mail; photos 1240 × 1754 px at quality 80, at most 178,956,970
  pixels; `qpdf` 30 s and 512 MiB, one at a time; page titles 5 s, 1 MiB, 3 redirects, 200 characters; Resend 20 s.
- **Porting a test file** means every test, same assertions, `test_foo_bar` → `TestFooBar`. A test that needs a route of a
  later task goes into `backend-go/pending-tests.txt` (`file::test — task N`); task N ports it and removes the line. A test
  that can't apply goes into `backend-go/parity-exceptions.txt` with its reason. Skipping silently is a defect.
- **Tables made by Python** come from `scripts/python-values.py` (run with the repo's `venv/bin/python`), committed as JSON in
  the package's `testdata/`.
- **Tooling:** `GO_DIR=backend-go scripts/go-dev.sh <cmd>`; nothing is installed on the host. Check `df -h /home` before
  building images, stop under 3 GB. Never `docker prune`; never touch containers this work didn't start.
- **Invented data only.** Never read `data/`, a real database, keys, `.env` or `.deploy.env`.
- **Every task ends with** gofmt, `go vet ./...`, `go test -race ./...` and `sqlc generate` without a diff, then a commit staged
  by path (`git add <files>`, never `-A`/`-a`) with the session's trailers.
- **Reviews** by `migration-reviewer` after tasks 1, 2, 3, 6 (with 5) and 7, and on the whole branch in task 10. Critical and
  Important findings are fixed before the next task.

## Review Focus

1. **The worker delivers the same mail twice at the same moment:** it is stored once, the other answer is `duplicate`, and no
   second `.eml` is left in the folder. → Task 6 (`TestSameMailTwiceAtOnce`).
2. **The disk is full, or the folder can't be written, when a mail or upload arrives:** the answer is an error 500, so the
   worker's own rule for refused mails applies; no row and no half file is left. → Tasks 3 and 6 (`TestUploadThatCannotBeStored`,
   `TestMailThatCannotBeStored`).
3. **Ticking several documents quickly rebuilds the preview each time, while a PDF is slow:** other pages answer within a
   second, and a preview nobody waits for any more stops. → Task 7 (`TestAppAnswersWhileADossierIsBuilt`,
   `TestAbandonedPreviewStops`).
4. **The backend restarts around the reminder time:** the reminder goes out once, after a restart too, and a failed one is
   tried again. → Task 8 (`TestRestartAtReminderTime`).
5. **A file name with umlauts, quotes or line breaks is downloaded:** it arrives with its name and can't add a header. → Task 3
   (`TestDownloadNames`).

## Files

Paths are in `backend-go/` unless they start with `scripts/`, `.github/` or `docs/`.

| Where | What (Python module) |
|---|---|
| `cmd/family-jobs` | `serve`, `healthcheck`, `backup <path\|->`, `restore <path\|->` |
| `internal/{config,db,apierr,pytext,memtrim}` | from Budget, adapted |
| `internal/localtime` | `timeutil` |
| `internal/auth`, `internal/people` | `auth`, `hub_people` |
| `internal/files`, `internal/status` | `files`, `status` |
| `internal/suggestions`, `internal/pagetitle` | same names |
| `internal/mail`, `internal/mailparse`, `internal/inbound` | Budget's reader; `mailparse`; `inbound` |
| `internal/qpdf`, `internal/dossier` | Budget's `pdf` runner; `dossier` |
| `internal/reminders`, `internal/integrations`, `internal/export` | same names |
| `internal/api`, `internal/apitest` | routes and JSON types, one file per area; the tests' world |

---

### Task 1: Skeleton, database, commands and CI

**Files:**
- Create: `go.mod`, `sqlc.yaml`, `Dockerfile`, `dev.Dockerfile`, `.dockerignore`, `parity-exceptions.txt`, `pending-tests.txt`,
  `cmd/family-jobs/{main,main_test}.go`, `internal/{config,db,apierr,pytext,memtrim,localtime}/*`,
  `internal/api/{api,health_test}.go`, `scripts/{go-dev.sh,python-values.py}`
- Modify: `.github/workflows/{pr-checks,ci-cd}.yml`, `.github/dependabot.yml`

**Interfaces — Produces:**
- `config.FromEnv(getenv func(string) (string, bool)) (Settings, error)`; `Settings{DatabaseURL, DataDir, InboundSecret,
  ResendAPIKey, MailFrom, AppURL string; Zone *time.Location}`, values stripped, Python's defaults (`sqlite:///./data/jobs.db`,
  `./data`, `Europe/Zurich`); `Settings.FilesDir() string`, `Settings.RemindersConfigured() bool`.
- `db.Open(url) (*sql.DB, error)`, `db.Setup(*sql.DB) error`, `db.InTx(ctx, *sql.DB, func(*q.Queries) error) error`, `db.Backup`,
  `db.Restore` with Budget's signatures; `stored.Time`, `stored.Date`.
- `localtime.ToUTC(wall time.Time, zone) time.Time` (a wall time, Python's `fold=0`), `localtime.Day(t, zone) stored.Date`,
  `localtime.ISO(t) string` (`2026-07-01T08:00:00Z`, microseconds only when there are any).
- `api.Deps{DB *sql.DB; Settings config.Settings; Now func() time.Time}` (later tasks add fields), `api.New(Deps) http.Handler`.

- [ ] **Step 1:** Copy packages and tooling from Budget. Make `internal/db/create.sql` from what SQLAlchemy's `create_all` gives an
  empty temporary database.
- [ ] **Step 2: failing tests.** Port `test_health.py`. Add:
  - `TestFreshSchemaMatchesPython`; `TestOpensAnUpgradedDatabase` (columns in the order `upgrade.py` leaves them, `hub_id` unique
    by index);
  - `TestSetupRefusesAnotherSchema`: a `users` table with `pin_hash`, one without `theme`, a missing table; the error names it.
    Unknown extra tables and columns are refused too;
  - `TestStoredLikePython`: `2026-12-20 07:05:03.000400`; a relative `sqlite:///./data/jobs.db`;
  - `TestBackupRestore`, `TestRestoreRefusesWhatIsNoJobsDatabase` (text file, damaged file, another app's database);
  - `TestLocalTime` in Europe/Zurich at `2026-03-29` and `2026-10-25`, against a table made by Python;
  - `TestUnknownPathsAndMethods` (404 `{"detail":"Not Found"}`, 405 `{"detail":"Method Not Allowed"}`).
- [ ] **Step 3:** Implement. `serve` listens on port 8000, waits for `Shutdown` at most 8 s, and logs Python's three lines
  (`Family hub: …`, `Inbound e-mail: …`, `Reminder e-mails: …`). `Dockerfile` as Budget's, with `qpdf` instead of `poppler-utils`.
- [ ] **Step 4:** Build the image; `qpdf --version` answers in it, and `family-jobs healthcheck` exits 0 in a running container, also
  as user 1031:100.
- [ ] **Step 5:** CI: job "Go backend tests" (gofmt, vet, test -race, sqlc diff); `backend-go` in the image matrix of `ci-cd.yml`, for
  the same platform as today; Dependabot `gomod` and `docker` for `/backend-go` with the repo's cooldown and groups.
- [ ] **Step 6:** Commit `feat(go): skeleton, database, commands and CI job`. Review.

### Task 2: Logins and people

**Files:**
- Create: `internal/{auth,people,apitest}/*`, `internal/api/{users,routes_test}.go`
- Test: `test_hub_login.py`

**Interfaces — Produces:**
- `auth.User` (the row: `ID`, `Name`, `IsAdmin`, `Email *string`, `WantsReminders`, `EmailFromHub`, `Theme`), middlewares
  `auth.LoggedIn(api)` and `auth.Admin(api)`, `auth.From(ctx) *auth.User`.
- `people.Refresher` with `Refresh(ctx, login hub.Login, force bool) (ran bool, err error)`, `WaitForRunning(ctx, max)`, `Forget()`.
- `apitest.New(t, ...Option) *World` with `Client(headers)`, `Login(name)`, `CreateUser(name, isAdmin, extra)`, `RemoveFromHub(name)`,
  `CreateApplication`, `AddEvent` (as `tests/helpers.py`), `Hub`, `Clock`, `DB`, `FilesDir`.

- [ ] **Step 1: failing tests.** Port the file. Into the exceptions, as linking by name and the old upgrade aren't ported:
  `test_existing_admin_linked_at_the_switch`, `test_linking_needs_the_matching_role`,
  `test_old_rows_linked_by_name_only_at_the_switch`, `test_upgrade_of_an_old_database`. Add:
  - `TestRoutesWithoutALogin`: exactly `/health`, `GET /api/hub`, `POST /api/inbound`; every other route answers 401;
  - `TestGuardComesBeforeTheBody`: a broken body without a login is 401;
  - `TestSwappedNames`: two people swap names in the hub.
- [ ] **Step 2:** Implement `/api/hub`, `/api/me`, `/api/users`, `/api/users/removed`, `/api/users/{id}` from `users_api.py`, `auth.py` and
  `hub_people.py`. The hub is asked before the database is held.
- [ ] **Step 3:** Commit `feat(go): logins and people`. Review.

### Task 3: Applications, events, files and settings

**Files:**
- Create: `internal/{files,status}/*`, `internal/api/{applications,events,attachments,dashboard,settings,upload,views}.go`
- Test: `test_files.py`, `test_status.py`, `test_applications.py`, `test_settings.py` (the two on `/settings`)

**Interfaces — Produces:**
- `files.Store{Dir string}` with `ForCompany(company string, day stored.Date, name string, r io.Reader) (path string, size int64, err error)`,
  `InInbox(domain string, day, name, r)`, `Document(category string, day, title, name string, r)`,
  `MoveToCompany(path, company) (string, error)`, `MoveToInbox(path, domain)`, `MoveDocument(path, category)`, `Rename(from, to) error`,
  `Delete(path) error`, `Absolute(path) (string, error)`; `files.Slugify(text string, lower bool, max int, fallback string) string`.
- `status.Derive([]status.Event) string`, `Latest`, `Closing`, `DaysSince`, `IsDue` with Python's arguments.
- `api.readUploads(r *http.Request, fields …)`: streams the form's files to temporary files, 25 MiB each; `memtrim.Soon()` at the end.
- `api.serveFile(w, r, path, contentType, name string, inline bool)`.

- [ ] **Step 1:** `python-values.py`: `slugify` and `safe_filename` for 60 names (umlauts, accents, `株式会社`, dots, slashes, 200
  characters, emoji), and the `Content-Disposition` Starlette makes for 20 file names.
- [ ] **Step 2: failing tests.** Port the files. Add:
  - `TestNamesAsPython` over the tables;
  - `TestDownloadNames`: `Müller "neu".pdf`, a name with `\r\nX-Bad: 1`; the name arrives, no header is added;
  - `TestUploadThatCannotBeStored`: folder not writable → 500, no row, no file; with two files, the first is gone too;
  - `TestTwoUploadsOfTheSameNameAtOnce`: two files, two rows;
  - `TestWriteFinishesWhenTheClientHangsUp`.
- [ ] **Step 3:** Implement `/api/applications…`, `/api/events/{id}`, `/api/attachments/{id}`, `/api/dashboard`, `/api/settings`.
  `occurred_at` is read by `pytext.FromISO`, without a zone as local time. Deleting the event of a mail comes in task 6.
- [ ] **Step 4:** Commit `feat(go): applications, events, files and settings`. Review.

### Task 4: Suggestions and page titles

**Files:**
- Create: `internal/{suggestions,pagetitle}/*`, `internal/api/suggestions.go`
- Test: `test_suggestions.py` (the six mail tests: pending, task 6), `test_pagetitle.py`

**Interfaces — Produces:**
- `suggestions.NormalizeURL(string) string`, `Label(company, position, url string) string`, `ExtractLinks(texts ...string) []string`,
  `CleanSubject(string) string`, `suggestions.CreateFromMail(ctx, tx *q.Queries, userID int64, links []string, subject string, now) ([]int64, error)`,
  `suggestions.Tag = "vorschlag"`.
- `pagetitle.Fetcher{Resolve func(ctx, host string) ([]netip.Addr, error); Dial func(ctx, network, addr string) (net.Conn, error)}` with
  `Title(ctx, url string) *string`; `pagetitle.IsPublic(netip.Addr) bool`.

- [ ] **Step 1:** `python-values.py`: `normalize_url` for 60 links (ports, `www.`, `utm_`, `%C3%BC`, `+`, empty values, free text), `extract_links`
  for 15 texts, `is_global and not is_multicast` for 80 addresses (both ends of every special range, IPv4-mapped IPv6, NAT64, 6to4).
- [ ] **Step 2: failing tests.** Port the files. Add the table tests and `TestRedirectToTheHomeNetwork` (a second host resolves to
  `192.168.1.10` → no title, no connection), `TestOneLookupPerHost` (the connection goes to the checked address),
  `TestNoProxyIsUsed` (`HTTP_PROXY` set).
- [ ] **Step 3:** Implement. Redirects are followed by the app itself, each with the full check.
- [ ] **Step 4:** Commit `feat(go): suggestions and page titles`.

### Task 5: The mail reader

**Files:**
- Create: `internal/{mail,mailparse}/*` with `testdata/`

**Interfaces — Produces:**
- `mailparse.Parse(raw []byte, envelopeTo string, zone *time.Location) (*mailparse.Mail, error)`; `Mail{MessageID, From string; To, Recipients []string;
  Subject, Body string; Date *time.Time; Attachments []Attachment; HTMLLinks []string}`, `Attachment{Filename, ContentType string; Content []byte}`.
  An error is a `*mailparse.Error`, its text German or technical.
- `mailparse.FallbackMessageID(raw) string`, `SenderDomain(string) string`, `FindTag(recipients []string, known func(string) bool) (string, bool)`.

- [ ] **Step 1:** Copy Budget's `mail` with its tests. `python-values.py`: 80 invented mails and what `mailparse.parse` makes of each, every
  field, attachments as SHA-256. They cover the shapes of Outlook, Gmail, Apple Mail and GMX; plain, HTML-only and both; `related` with
  pictures; forwarded inline and as attachment; encoded words in names and subjects; RFC 2231 names; latin1, windows-1252, utf-8,
  unknown charset; no `Message-ID`, no date, odd dates; several `To`/`Cc`/`Delivered-To`; groups and quoted commas; unnamed
  attachments of ten types; missing end boundary; empty.
- [ ] **Step 2: failing tests.** Port `test_mailparse.py`. Add `TestMailsAsPython` over the table, `TestAttachedMailKeepsItsBytes`, and
  `TestHostileMails` (100,000 parts, nesting of 10,000, one header of 20 MB: no panic, under 5 s) and a fuzz target with the table as seeds.
- [ ] **Step 3:** Implement: `iter_attachments`, `get_body`, `getaddresses`, `parseaddr`, `guess_extension` (Python's built-in table), `html_to_text`
  and `_LinkCollector` as in `mailparse.py`. Where an attached mail can't be rebuilt byte for byte as Python does, it keeps its original
  bytes: a deliberate difference for the report.
- [ ] **Step 4:** Commit `feat(go): the mail reader`.

### Task 6: Incoming mails and the inbox

**Files:**
- Create: `internal/inbound/*`, `internal/api/{inbound,inbox,emails}.go`
- Modify: `internal/api/events.go` (an event with a mail)
- Test: `test_inbound.py`, `test_inbox.py`, the pending mail tests of `test_suggestions.py` and `test_hub_login.py`

**Interfaces — Consumes:** `mailparse.Parse`, `files.Store`, `suggestions.CreateFromMail`.
**Produces:** `inbound.Service{DB, Files, Now, Zone}` with `Process(ctx, raw []byte, envelopeTo string) (Result, error)`,
`Assign(ctx, emailID, applicationID int64, eventType string) error`, `Unassign(ctx, emailID int64) error`, `Suggest(ctx, sender string)`.
One lock in the service covers mails and moves: one at a time, never waiting for the lock with the database held.

- [ ] **Step 1: failing tests.** Port the files. Add:
  - `TestSameMailTwiceAtOnce`: one `stored`, one `duplicate`, one `.eml`;
  - `TestMailThatCannotBeStored`: folder not writable, and a row that fails → 500, no row, no file;
  - `TestInboundRefusalsInOrder`: 503 without a secret configured, 401, then 413, also without `Content-Length`;
  - `TestRawMailIsKeptByteForByte`; `TestRacingAssigns`: two people assign the same mail → 201/200 once, 409 once, files in one folder.
- [ ] **Step 2:** Implement from `inbound.py` and `inbox_api.py`. The secret is compared in constant time. `memtrim.Soon()` after a mail.
- [ ] **Step 3:** Commit `feat(go): incoming mails and the inbox`. Review, together with task 5.

### Task 7: Documents and the dossier

**Files:**
- Create: `internal/{qpdf,dossier}/*`, `internal/api/documents.go`
- Test: `test_documents.py`, `test_dossier.py`

**Interfaces — Produces:**
- `qpdf.Runner{Timeout time.Duration; MaxOutput int64}`: `Prepare(ctx, src, dst string) (pages int, err error)` (decrypted copy),
  `Merge(ctx, dst string, parts []string) error`, `Stop()`; `qpdf.ErrPassword`, `qpdf.ErrUnreadable`. Exit code 3 is success.
- `dossier.Kind(contentType, filename string) string` (`pdf`, `image`, `""`), `dossier.Builder{Files, Runner, TempDir}` with
  `Build(ctx, []dossier.Document) (*Result, error)`; `Result{Path string; Size int64; Parts, Skipped; Pages int}` and `Close()`.

- [ ] **Step 1: failing tests.** Port both files; `test_a_pdf_failing_half_way_leaves_no_pages_behind` with a stand-in `qpdf`. PDFs and photos
  are made in the tests. Add:
  - `TestHostilePDFs`: locked, cut off, `%PDF-1.4 kaputt`, a stand-in that sleeps, one that writes endlessly → skipped within the limits;
  - `TestQpdfGetsNoSecrets`: its environment has only `PATH`, `LANG`, `HOME`;
  - `TestFileNamesAreNoOptions`: a document stored as `--help.pdf` or `@x.pdf` is merged as a file;
  - `TestAppAnswersWhileADossierIsBuilt` (another route answers within 1 s), `TestAbandonedPreviewStops`;
  - `TestPhotoPage`: 400 × 300 is centred and not enlarged, 4000 × 3000 is 1240 wide, EXIF 6 upright, grey and CMYK JPEG, transparent PNG
    on white; page 595.2 × 841.92 pt;
  - `TestTemporaryFilesAreRemoved`: after success, a failure and a hang-up; at most 64 photo pages are kept.
- [ ] **Step 2:** Implement. The PDF page around a JPEG is written by hand (`/DCTDecode`, colour space from the JPEG's components).
  Routes as in `documents_api.py`; the preview's `size` is the size of the PDF that is then downloaded.
- [ ] **Step 3:** Commit `feat(go): documents and the dossier`. Review.

### Task 8: Reminders, integrations and export

**Files:**
- Create: `internal/{reminders,integrations,export}/*`, `internal/api/{integrations,export}.go`
- Modify: `cmd/family-jobs/main.go` (the reminder loop, stopped and waited for at shutdown)
- Test: `test_reminders.py`, the rest of `test_settings.py`, whatever is left in `pending-tests.txt`

**Interfaces — Produces:** `reminders.Service{DB, Settings, Now, Send}` with `RunOnce(ctx) (string, error)`, `SendTest(ctx, user *auth.User) error`,
`NextRun(…)`, `Loop(ctx)`; `reminders.Send func(ctx, from string, to []string, subject, text, html string) error`;
`export.Write(ctx, w io.Writer) error`.

- [ ] **Step 1:** `python-values.py`: `render` for 12 digests (each subject, one and several, with and without links, `<&"'>` in names), and the
  export's CSV files of an invented database with quotes, semicolons, line breaks and empty values.
- [ ] **Step 2: failing tests.** Port the files. Add the table tests (byte for byte) and:
  - `TestRestartAtReminderTime`: sent, restarted, not sent again; failed, restarted, sent;
  - `TestReminderDays`: 07:00 on `2026-03-29` and `2026-10-25`, a time of `02:30` on both, 23:59 and 00:01;
  - `TestNoDatabaseWhileSending`: another route answers while Resend hangs;
  - `TestNoSecretsInLogs`: the Resend key and inbound secret appear in no log line or answer;
  - `TestExportLeavesNoTemporaryFile`, also when the client hangs up.
- [ ] **Step 3:** Implement. The test reminder keeps Python's fault 1 of the spec. `pending-tests.txt` is empty and removed.
- [ ] **Step 4:** Commit `feat(go): reminders, integrations and export`.

### Task 9: Proof against Python

Done by `migration-verifier`.

**Files:**
- Create: `scripts/{test-parity.sh,contract-check.sh,contract_session.py,contract_stack.py,proof-setup.sh,measure-memory.sh}` from Budget
- Modify: `.github/workflows/pr-checks.yml` (parity), the spec's "Deliberate differences"

- [ ] **Step 1:** Adapt the tools: `test: the Go backend's proof tools`.
- [ ] **Step 2: Parity:** every one of the Python tests has a Go test or a reason.
- [ ] **Step 3: Contract:** one session with a parent, a child, a removed person and access from outside, through every route and refusal;
  the mails of task 5 posted to both. Compared: answers, headers that matter, every table, every path and SHA-256 under `files/`
  except photos in a dossier.
- [ ] **Step 4: Crossing over:** Python → Go → Python on one data folder, with mails, uploads, documents, a reminder and an export at each step.
- [ ] **Step 5: Deliberate fault:** one wrong status and one changed field in Go are found; undo.
- [ ] **Step 6: Memory** of both images with `GOMEMLIMIT=64MiB`: at rest, and during and 30 s after a 25 MB upload, a 20 MB mail, a dossier with
  ten 12-megapixel photos, and an export. Goal: under 40 MiB 30 s after each.
- [ ] **Step 7:** Bugs found go back to a `go-porter` and the check runs again. Commit the results in the spec.

### Task 10: The switch files and the final review

**Files:**
- Create: `scripts/test-nas-update.sh`
- Modify: `scripts/nas-update.sh`, `docker-compose.yml`, `README.md`, `README_DOCKER.md`, `.github/workflows/pr-checks.yml`

- [ ] **Step 1:** Take `nas-update.sh` and its test from Budget. Adapt names (`jobs`, `family-jobs`, `jobs.db`, `CONTAINER_PREFIX`, port), and copy
  `data/files` aside where the budget copies receipts. Keep today's backup names (`jobs-<stamp>.sqlite.gz`) and the stale-lock rule.
- [ ] **Step 2:** The test covers Python → Go, Go → Python, a Go image that never gets healthy (old image and database are back, files that
  arrived since are kept), a cut-off run, and a second instance with its own prefix. CI job `test-nas-update`.
- [ ] **Step 3:** `docker-compose.yml`: `GOMEMLIMIT=64MiB`, and the healthcheck
  `family-jobs healthcheck 2>/dev/null || python3 -c '…/health…' 2>/dev/null || exit 1`.
- [ ] **Step 4:** `README_DOCKER.md`, "Trying the Go backend": the new script goes to the NAS first; always the script, never
  `docker compose up`; the way back; old backups; the spec's checklist. `README.md`: running and testing the Go backend.
- [ ] **Step 5:** Commit `feat: the NAS can switch between the Python and the Go backend`.
- [ ] **Step 6:** `migration-reviewer` on the whole branch, with a security part: logins, inbound secret, uploads and paths, `qpdf`, page
  titles, logs. Fix Critical and Important findings.
- [ ] **Step 7:** Push and open the PR `feat: a Go backend beside the Python one`. Merging is Andreas's.

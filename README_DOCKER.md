# Running Family Job Tracking on a Synology NAS

The app runs as two containers from images on GitHub Container Registry (GHCR):

- **backend** (`ghcr.io/frankandreas/family-job-tracking/backend`): the API; the database and all
  attachments live in `./data`
- **frontend** (`ghcr.io/frankandreas/family-job-tracking/frontend`): nginx serving the app on port
  8080 inside the container, forwarding `/api` to the backend

It is set up like family-budget-dashboard and family-chore, so all three run side by side
(family-chore on 8080, family-budget on 8081, this app on **8082**). A second, fully separate
instance, e.g. for a parent's own applications, can run next to it on 8083 (see the section at the end).

Two integrations are optional and can be added later; the app runs fine without them:

- **Incoming e-mails** through Cloudflare Email Routing and a small Email Worker
- **Daily reminders** through Resend

## Installation

1. **Choose the user the app runs as.** Reuse the DSM user of the other family apps (e.g.
   `familyapps`), or create one in **Control Panel → User & Group** with no application permissions.
   Look up its IDs over SSH:
   ```bash
   id familyapps    # e.g. uid=1031(familyapps) gid=100(users)
   ```
2. **Prepare the folder.** Create `/volume1/docker/family-jobs` and upload `docker-compose.yml` into
   it **renamed to `compose.yaml`**. Then create the data folder, owned by the app's user:
   ```bash
   cd /volume1/docker/family-jobs
   sudo mkdir -p data
   sudo chown -R 1031:100 data    # the IDs from step 1
   ```
3. **Create `.env`** (all settings are explained in `.env.example`):
   ```bash
   printf 'PUID=1031\nPGID=100\nPORT=8082\nTZ=Europe/Zurich\nHUB_URL=http://<NAS_IP>:8086\nHUB_PUBLIC_URL=https://home.local.<domain>\nAPP_URL=https://jobs.local.<domain>\n' \
     | sudo tee .env
   sudo chmod 600 .env
   ```
4. **Start** it:
   ```bash
   sudo docker-compose pull
   sudo docker-compose up -d
   ```
5. **Open** `https://jobs.local.<domain>` once the [address at home](#at-home-https-and-the-family-login) is set
   up: the family hub's login cookie only reaches addresses under `local.<domain>`.

### At home: HTTPS and the family login
The app has no PINs of its own: the family logs in at the family hub (FrankAndreas/family-hub), which runs on the same
NAS. From outside, Cloudflare Access is the login (see [From outside](#from-outside-cloudflare-tunnel-and-access)).

1. **Reverse proxy.** DSM: **Control Panel → Login Portal → Advanced → Reverse Proxy → Create**: source HTTPS,
   `jobs.local.<domain>`, port 443; destination HTTP, `localhost`, port 8082. Pick the `*.local.<domain>`
   certificate for it (**Control Panel → Security → Certificate → Settings**).
2. **In the hub's Einstellungen → Apps**, give the app's tile the app key `jobs`, tick who uses it, and switch on
   **"The app may see their confirmed e-mail addresses"**: the addresses (for reminders, and to tell the family's own
   mails apart) then come from the hub, where each person confirms theirs; without it, each sets one here under
   **Mein Konto**. Names come from the hub; a parent there is **Admin** here (settings, people). "Abmelden" logs out
   in the hub, and so in every family app.

Everyone sees and edits all applications. Someone the hub no longer gives the app is hidden (no reminders, no
suggestions by mail) until an admin deletes their data under **Einstellungen → Benutzer**.

**Switching an existing installation** to the hub: add `HUB_URL`, `HUB_PUBLIC_URL` and `HUB_APP_KEY` to the backend's
`environment:` in the NAS's `compose.yaml` (as in `docker-compose.yml`), remove `SECRET_KEY` and `INITIAL_ADMIN_PIN`,
set the values in `.env` and `APP_URL=https://jobs.local.<domain>`, then update. Before the first login, make sure
every user exists in the hub with the same name, as a parent if they're admin here, and is ticked: each is linked to
that hub person at the first login, and only then. The database gets its new columns on start.

### Where the data is
Everything worth keeping is in `data/`:
- `jobs.db`: the database
- `files/<firma>/`: attachments and the original e-mails (`.eml`), named
  `<date>_<firma>_<original name>`
- `files/_posteingang/`: files of e-mails that are not assigned yet
- `files/_unterlagen/<kategorie>/`: the documents of the page **Unterlagen** (reports, certificates,
  CV, cover letter), named `<date>_<kategorie>_<title>`

Include `data/` in your Hyper Backup task. **Einstellungen → Daten exportieren** downloads everything
as a ZIP: `uebersicht.csv` (one row per application with status and dates), `zeitleiste.csv` (all
events with German labels), the raw tables as CSV and the `files/` folder. The CSVs use semicolons and a
UTF-8 BOM, so Excel opens them directly. The export is an archive, not a restore format: back up
`data/` for that.

## From outside: Cloudflare Tunnel and Access

Away from home the family logs in with Cloudflare Access (an e-mail code); the app passes that login on to the family
hub, which knows each person by their **confirmed** e-mail address there. A hub cookie arriving through the tunnel
counts for nothing. The tunnel also carries the incoming e-mails (the worker, below), behind its own Access application.

1. **Tunnel route.** In **Zero Trust → Networks → Connectors → Cloudflare Tunnels**, the tunnel's **Published
   application routes**: subdomain `bewerbungen`, your domain, **path empty**, service `HTTP`, URL `<NAS_IP>:<PORT>`
   (the app's port from `.env`). Use the NAS's LAN IP if `cloudflared` runs as a container in a bridge network. A
   **502 Bad Gateway** means `cloudflared` can't reach the port.
2. **Access application for people.** **Access controls → Applications → Create new application → Public DNS**:
   subdomain `bewerbungen`, your domain, path empty, with a policy that allows the family's e-mail addresses. Note its
   **Application Audience (AUD) Tag**. (The worker's application below, with the path `api/inbound`, is more specific
   and keeps `/api/inbound` for the worker.)
3. **The hub:** add that AUD tag to `CF_AUDIENCE` in the hub's `.env` (comma-separated, next to the hub's own) and
   restart the hub; give the app's tile the outside address `https://bewerbungen.<domain>`.
4. Everyone who uses it from outside needs a **confirmed** e-mail address in the hub (the one Cloudflare's code is sent
   to). Unknown addresses see "Kein Zugang".

From outside there are two logins, Cloudflare's code and then the family hub. To be asked for the code less often, give
the application from step 2 a longer **Session Duration**, e.g. **1 month** (**Access controls → Applications**, open it).
On a lost phone that login then lasts as long, too, until someone ends it in Zero Trust (revoke the user's sessions).

"Abmelden" from outside ends the Cloudflare login (`/cdn-cgi/access/logout`), for every family app at once.

Never publish step 1 without step 2: the Access application for people is what keeps strangers out. Without it the API
refuses everyone (no Cloudflare login), but the page and its login screen are open to anyone. The worker's own Access
application (path `api/inbound`, service token) stays as it is.

## Interviews and trial days in the phone's calendar

Under **Einstellungen → Termine im Kalender** each person makes a secret link and subscribes to it. At home that works as
it is, for a phone in the home network. Away from home calendar apps can't get through Cloudflare's login, so the path of
these links needs an exception:

1. **Access controls → Applications → Create new application → Public DNS**: name `family-jobs-calendar`, subdomain
   `bewerbungen`, your domain, **path `api/calendar`** (exactly this: an empty path would open the whole app).
2. Give it a policy with the action **Bypass** that includes **Everyone**.
3. Check it, from anywhere. The first must say `404` (let through, but no such link), the second must not say `200`
   (Cloudflare's login):
   ```bash
   curl -s -o /dev/null -w "%{http_code}\n" https://bewerbungen.<domain>/api/calendar/x.ics
   curl -s -o /dev/null -w "%{http_code}\n" https://bewerbungen.<domain>/api/me
   ```
4. Open the app at `https://bewerbungen.<domain>` and subscribe from there. A link made at home has the address at home;
   the same link opened from outside has the other.

Whoever has a link sees the company, kind, place and time of the appointments, without logging in: no notes, contacts or
e-mails. **Neuer Link** or **Ausschalten** ends the old one at once. The links' secrets are in the database and so in the
backups, but not in the export or nginx's log. The calendar app decides how often it asks: an iPhone as set under its
calendar accounts, Google about once a day, so a new appointment can take that long. Archived applications are left
out, and so is what would come after a rejection or a withdrawal.

A [second instance](#a-second-separate-instance) has only `api/inbound` in the tunnel: for its calendar add a route and an
Access application with the path `api/calendar` there, too, and put the outside address into the link by hand.

## Incoming e-mails (Cloudflare Email Worker)

Each application has its own address `bewerbungen+<tag>@<domain>`. A mail sent, CC'd, BCC'd or
forwarded to it lands in that application's timeline, including attachments. A mail to plain
`bewerbungen@<domain>` lands in the timeline too if its sender's domain fits exactly one active
application (its contact address or earlier mails, not for gmail.com and the like, not for your own
addresses). Everything else lands in the **Posteingang**, with a suggestion where one fits.

Links mailed to `bewerbungen+vorschlag@<domain>` from a user's saved address become suggestions on
the page **Vorschläge** (one per link, at most 10 per mail). This needs no extra Email Routing rule.
Links in a signature don't count; a site's home page and profiles (Instagram, LinkedIn, …) count only when
the mail has no other link. If all links were suggested before, the sender gets a short answer (through Resend,
if it is set up).
A mail that also goes to an application's address lands in that timeline as well.
From any other sender, or without a link, the mail lands in the Posteingang. So does a mail whose sender
Cloudflare could not confirm, because anyone can write a family member's address into `From`: the first
`Authentication-Results` header of its `.eml` must come from `mx.cloudflare.net` and say `dmarc=pass` (or
`dmarc=none`, with SPF or DKIM passed for the sender's own domain).

`bewerbungen` is only the mailbox name in front of the `@`; mail is received on your main domain.
Check first that the domain doesn't already receive mail elsewhere:

```bash
dig +short MX <domain>
```

No output or only `route*.mx.cloudflare.net` is fine. If another provider is listed (Google,
Microsoft, Infomaniak, …), enabling Email Routing would take mail away from those mailboxes: use an
e-mail subdomain instead (**Email Routing → Settings → Subdomains**, e.g. `jobs.<domain>`) and
replace `<domain>` below with it. Otherwise do **not** add a subdomain there.

1. **Secret for the app.** Add it to `.env`, then restart:
   ```bash
   echo "INBOUND_SECRET=$(openssl rand -hex 32)" | sudo tee -a .env
   sudo docker-compose up -d
   ```
2. **Service token for the worker.** In **Zero Trust → Access controls → Service credentials →
   Service Tokens → Create Service Token** (Access → Service Auth), name it `family-jobs-inbound`,
   choose **Non-expiring** and note the Client ID and Client Secret. The secret is shown only once.
3. **Policy for the token.** In **Access controls → Policies → Add a policy**:
   - name `family-jobs-inbound-token`
   - action **Service Auth** (not Allow)
   - include rule: selector **Service Token**, value `family-jobs-inbound`
4. **Access application for the worker.** In **Access controls → Applications → Create new
   application → Public DNS**:
   - name `family-jobs-inbound`
   - subdomain `bewerbungen`, your domain, path `api/inbound` (no leading slash, no `*`)
   - under the policies, **Select existing policies** → `family-jobs-inbound-token`
   - leave the login methods as they are; optionally turn on **401 Response for Service Auth
     policies**, so a wrong token gives a 401 instead of a redirect

   You now have two applications on the same hostname. The one with the path is more specific and
   takes precedence for `/api/inbound`; everything else stays behind the one from above. Only the
   worker gets through to `/api/inbound`, and the app checks `INBOUND_SECRET` on top of that.
   Check both layers:
   ```bash
   # without token: 302 or 401 from Cloudflare
   curl -s -o /dev/null -w "%{http_code}\n" -X POST https://bewerbungen.<domain>/api/inbound
   # with token: 401 from the app, because INBOUND_SECRET is missing
   curl -s -o /dev/null -w "%{http_code}\n" -X POST -H "CF-Access-Client-Id: <id>" \
     -H "CF-Access-Client-Secret: <secret>" https://bewerbungen.<domain>/api/inbound
   ```
   A 302 on the second call means the policy doesn't apply: check its action and token.
5. **Deploy the worker** from a checkout of this repository. Deploy first, so the worker exists,
   then set its secrets. Put the values in environment variables first, so they stay out of the
   shell history:
   ```bash
   cd cloudflare/email-worker
   npm ci
   npx wrangler login
   npx wrangler deploy
   # APP_URL=https://bewerbungen.<domain>, INBOUND_SECRET from step 1,
   # CF_ACCESS_CLIENT_ID and CF_ACCESS_CLIENT_SECRET from step 2
   for name in APP_URL INBOUND_SECRET CF_ACCESS_CLIENT_ID CF_ACCESS_CLIENT_SECRET; do
     printf %s "${!name}" | npx wrangler secret put "$name"
   done
   npx wrangler secret list    # shows the names, not the values
   ```
   `printf %s` keeps a trailing newline out of the secret. The app URL is a secret too, so
   `wrangler.toml` holds no personal data. Until all four are set, the worker rejects mails.
6. **Route the address to the worker.** This is in the regular dashboard
   (**dash.cloudflare.com**), not in Zero Trust: open your domain, then **Email → Email Routing**:
   - enable it if it isn't, and let Cloudflare add the MX, SPF and DKIM records. They show as
     "Locked". Resend is unaffected, as it sends from its own subdomain.
   - in **Settings**, enable **Subaddressing**, so `bewerbungen+tag@` reaches the same rule
   - under **Routing rules → Custom addresses → Create address**, enter `bewerbungen`, set the action
     to **Send to a Worker** and choose `family-jobs-inbound`. The address shown must be
     `bewerbungen@<domain>`. If the worker isn't in the list, it isn't deployed yet.
7. **Fallback address (recommended).** While the app is unreachable (an update, a NAS restart, a
   tunnel outage), the worker can't deliver. Without a fallback it rejects the mail and the sender,
   e.g. a company's HR, gets a bounce. With one, the worker forwards the mail there instead, with a
   header `X-Family-Jobs-Error` saying why, and sends a short note next to it ("Bewerbungen: Mail
   weitergeleitet, App nicht erreichbar") with the reason, sender and subject. Forward the mail to
   `bewerbungen@<domain>` once the app runs again. The note uses the worker's `send_email` binding
   `NOTIFY`; if Cloudflare refuses to send it, the mail is forwarded all the same.
   - In **Email Routing → Destination addresses → Add destination address**, add an address
     outside this domain (e.g. your own mailbox) and confirm the verification mail.
   - Set it on the worker:
     ```bash
     printf %s "$FALLBACK_ADDRESS" | npx wrangler secret put FALLBACK_ADDRESS
     ```
   - Test it: stop the app (`sudo docker stop jobs-backend`), send a mail to `bewerbungen@<domain>`,
     check that it arrives at the fallback address, then start the app again
     (`sudo docker start jobs-backend`).

   If forwarding fails too (e.g. the address isn't verified), the worker rejects the mail.
8. **In the app**, open **Einstellungen → App-Einstellungen** (admins only):
   - set the **Eingangsadresse** to `bewerbungen@<domain>`. This is an app setting, not a `.env`
     variable.
   - check that the card **Eingehende Mails** says "Wartet"
   - send a test mail to `bewerbungen@<domain>`

   The card turns "OK" and the mail appears in the Posteingang. Then send one with an attachment to
   an application's `+tag` address: it lands in that application's timeline.

If the app is unreachable or refuses the mail, the worker rejects it, so the sender gets a bounce and
nothing is lost silently. The bounce only says that the mail couldn't be delivered (or is too large); the
reason is in the worker's log (see [Troubleshooting](#troubleshooting)). Mails the app cannot read are kept as `.eml` in the Posteingang. Delivering
the same mail twice is detected by its Message-ID.

**Mails from you count as sent:** save your own address under **Einstellungen → Mein Konto** (the card
**Eingehende Mails** warns about users without one). Your first mail to an application, i.e. the
application itself with its address in BCC, becomes "Bewerbung gesendet", so the status turns "Offen"
and the follow-up reminder starts; later ones become "Mail gesendet". A company's reply that you
forward (subject starting with `WG:`, `Fw:` or `Fwd:`) becomes "Antwort erhalten", filed under the
sender named in the forwarded text, so it also finds its application by that sender's domain.

**Catching replies that go to a private mailbox.** Companies usually answer the address the
application was sent from, not the `+tag` address. Let that mailbox forward them automatically: in
Gmail, for example, add `bewerbungen@<domain>` under **Settings → Forwarding and POP/IMAP → Add a
forwarding address** (Gmail sends a confirmation code there; it shows up in the Posteingang), then
create a filter such as `from:(@migros.ch OR @coop.ch)` with **Forward it to** that address.
Automatic forwarding keeps the company as the sender, so the app assigns the mail by its domain.
A mail forwarded by hand comes from you instead and lands in the Posteingang.

## Daily reminders (Resend)

1. In Resend, verify the domain (or a subdomain) you want to send from. If Papra already sends through
   Resend with this domain, it is verified already.
2. Create an API key with **Sending access** for that domain.
3. Add it to `.env` and restart:
   ```bash
   printf 'RESEND_API_KEY=re_...\nMAIL_FROM=Bewerbungen <bewerbungen@example.ch>\n' | sudo tee -a .env
   sudo docker-compose up -d
   ```
4. In **Einstellungen**, do the following:
   - every user who wants reminders saves their e-mail address and ticks **Tägliche Erinnerung**
   - an admin sets **Nachfragen nach (Tagen)** (default 10) and **Erinnerung um** (default 07:00)
   - press **Test-Erinnerung senden** on the **Erinnerungen** card

Once a day, after the set time, everyone who opted in gets their own e-mail. It lists the applications
with no news for longer than the follow-up period, new suggestions and those whose deadline is within
7 days, and the number of unassigned inbox mails. If a
company asks for patience, set **Nachfassen erst ab** on the application's page: until that day it is not due. Nothing
is sent on days without anything due. If sending to someone fails, the card turns red with their name and
the error, and the app retries every 15 minutes, only for them.

## Automatic updates

`scripts/nas-update.sh` checks for new images and installs them. Run nightly by DSM's Task Scheduler, it:

1. backs up the database to `db-backups/` when it changed since the last backup (a consistent copy while the app
   runs, checked before it counts as a backup; it keeps at least the newest 5 and everything from the last 7 days),
2. pulls the backend and frontend images; if nothing is new, it only checks that the app is healthy and stops,
3. keeps the running images tagged as `:previous`, stops the old backend, backs up once more and takes a snapshot
   of the files,
4. restarts the app and waits until the backend is healthy and the frontend leads to it,
5. if it isn't within 5 minutes, [puts the old images, the database and deleted or moved files
   back](#rolling-back-an-update),

logging to `logs/update.log`. An update that was cut off (a power cut) is finished or undone by the next run. A run
that had to undo something ends as failed, so the Task Scheduler's mail tells you. A version that was undone isn't
installed again until another one is published, or you run the script with `--force`.

Before anything is stopped it checks that `compose.yaml` still names the database and the files folder that are in
use: a slip there would give the app an empty database, or none of its files.

1. Copy `scripts/nas-update.sh` into `/volume1/docker/family-jobs` and make it executable (or let
   `scripts/deploy-nas.sh` upload it):
   ```bash
   sudo chmod +x /volume1/docker/family-jobs/nas-update.sh
   sudo /volume1/docker/family-jobs/nas-update.sh     # should end with "Up to date" or "Update complete"
   ```
2. In **Control Panel → Task Scheduler → Create → Scheduled Task → User-defined script**:
   - user **root**
   - daily, a few minutes apart from the other apps' updates (e.g. 04:00)
   - command `bash /volume1/docker/family-jobs/nas-update.sh`

It finds the compose file by its usual names (`compose.yaml`, `docker-compose.yml`, ...) and never changes it or
`.env`. It also removes dangling (untagged) Docker images to save space, including those of other projects on the NAS.
`db-backups/` and `logs/` are readable by root only: read the log with `sudo cat logs/update.log`, list the copies with
`sudo ls db-backups`.

If the images are private, log in to the registry once as root:
`sudo docker login ghcr.io -u <github-user>` with a token that has `read:packages`.

To deploy right away from your computer:
```bash
cp .deploy.env.example .deploy.env   # once; then set NAS_HOST and NAS_DIR
scripts/deploy-nas.sh
```

It shows how the NAS's `nas-update.sh` and `compose.yaml` differ from this repository's files, replaces each only after
you confirm, and runs the update. The old compose file stays beside the new one as `compose.yaml.before-<time>`.

**Keep what is special about your installation in the NAS's `.env`** (ports, folders, keys): the script never copies or
shows that file. A change made by hand in `compose.yaml` shows up in the differences as a line with `-` and is gone once
you confirm; answer `N` to keep the file as it is. `--yes` asks nothing and leaves a `compose.yaml` that differs alone;
`--force` restarts the app even without a new version, e.g. after editing `.env`.

Don't update with `docker-compose pull` and `up -d`: that makes no backup and can't go back.
`sudo docker-compose up -d` on its own is for a changed setting in `.env` or `compose.yaml` (but not for the image's
name), and never while `db-backups/` has a file starting with `UPDATE-` or `UNDO-`.

### What the backups hold, and the room they take

The database backups (`db-backups/jobs-<time>.sqlite.gz`) don't hold the files in `data/files/`: your Hyper Backup task
for `data/` must cover them. The script doesn't copy them each night. Only an update of the backend takes a snapshot
(`db-backups/jobs-<time>.files/`), made of hard links: it takes no room, is only there to undo that update, and goes
when its backup goes. So:

- a file you delete in the app stays on the disk for about a week longer (in the snapshot);
- a backup of the NAS that includes `db-backups/` may store the files several times: leave it out, or expect that;
- a file that is edited in place over the network (opened in `data/files` through a share and saved there) changes in
  the hard-linked copies too, the one from before Go included;
- where the NAS can't make hard links (`data/` on another volume than the app folder), each snapshot is a **full
  copy**, and at least five are kept: keep free five times what `data/files` takes (`sudo du -sh data/files`). The log
  says so when it happens;
- an update that is undone also copies the files that are newer than the backup, and keeps those copies.

An update also needs room for the new image beside the old one: keep at least 1 GB free where Docker stores images.

### Rolling back an update

**A broken update undoes itself.** `nas-update.sh` puts the old images and the database from just before the update
back, brings back files the new version had deleted or moved, and the app runs as before. What the new version had left
is kept in `db-backups/`:

- `undone-<time>.sqlite.gz`: the database as the new version left it. Is something missing in the app that was entered
  before the undo? It is in this copy: see [Putting a copy back](#putting-a-copy-back).
- `undone-files-<time>/`: the files that are newer than the backup. The old database doesn't know them, so no page of
  the app shows them; they also stay in `data/files/`.
- `undone-before-<time>/`: the files as they were before the update.

Nothing deletes `undone-…` folders and files: delete them yourself once you don't need them.

To get such a file into the app again, copy it out of `db-backups/` (root only) to one of your shares, then upload it
from your computer: `sudo cp db-backups/undone-files-<time>/<folder>/<name> /volume1/<your share>/` and
`sudo chmod 644 /volume1/<your share>/<name>`.

**It never puts an older database over one that was used.** If something was saved through the new version before the
app failed, or the new backend is healthy and only the app around it isn't, nothing is restored: see [If the log says
`NOTHING IS RESTORED`](#if-the-log-says-nothing-is-restored).

**If the log says `THE UNDO STOPPED`** (the copies couldn't be made, e.g. the disk is full, `compose.yaml` names other
data, or the files folder was replaced by a link): the database is not changed and nothing is lost, but the app is
stopped. Remove the cause, then run the script again; it finishes the undo. Don't start the app yourself: a healthy app
that someone has started is left as it is, and nothing is restored.

**If it says `Docker doesn't answer`**, nothing needs doing: the next run finishes.

**If it says `There is a journal beside the database`**: a write was cut off (a power cut). The backend cleans it up
when it starts, which the script sees to; the next run makes the backup. If it says so night after night, the backend
doesn't start: look at `sudo docker logs jobs-backend`.

#### If the log says `THE ROLLBACK FAILED TOO`

Also for `an earlier update couldn't be undone`. The message names the backup from just before the update, the files
as they were then (`db-backups/…`, if a snapshot of them was made) and the images from before. Do these steps in this order, and delete nothing else. (For a second instance, use its folder and
container names.)

1. **Turn off** the nightly task.
2. Copy the whole app folder:
   ```bash
   sudo cp -a /volume1/docker/family-jobs /volume1/docker/family-jobs-copy-$(date +%Y%m%d-%H%M)
   ```
3. Give each image named in the message its name back (once for each, with the id and the name from the message):
   ```bash
   sudo docker tag ID_FROM_THE_MESSAGE IMAGE_NAME_IN_COMPOSE_YAML
   ```
4. Put the database back. The backup is unpacked beside it and replaces it only if it is whole:
   ```bash
   cd /volume1/docker/family-jobs
   sudo docker stop jobs-backend
   sudo sh -c 'cp -p data/jobs.db data/restored.db &&
       gunzip -c db-backups/BACKUP_FROM_THE_MESSAGE.sqlite.gz > data/restored.db &&
       rm -f data/jobs.db-journal data/jobs.db-wal data/jobs.db-shm &&
       mv data/restored.db data/jobs.db'
   ```
5. Start the previous version:
   ```bash
   cd /volume1/docker/family-jobs
   sudo docker-compose up -d
   sudo docker restart jobs-frontend
   ```
6. Check the app. If files are missing and the message names the files as they were then, put them back as in [Putting
   a copy back](#putting-a-copy-back). Then delete the file that holds the updates back:
   ```bash
   cd /volume1/docker/family-jobs
   sudo rm db-backups/UNDO-FAILED.txt
   ```
7. **Turn on** the nightly task again.

#### If the log says `NOTHING IS RESTORED`

The update failed, but the new version may have been used since the backup, so putting that backup back could lose what
was entered. So it is, too, when the frontend's log, which shows that, can't be read: to see whether it can, run
`sudo docker logs --since 1h jobs-frontend`. The script notes that in its file of this update and keeps to it. Everything stays as it is, and each nightly run looks again: once the backend is healthy and the frontend
leads to it, the run finishes by itself. **Until then no new version is pulled**, so a published fix doesn't arrive by
waiting.

1. Look why: `sudo cat logs/update.log`, `sudo docker logs jobs-backend`, `sudo docker logs jobs-frontend`.
2. If the cause can be removed (a full disk, a setting in `.env` or `compose.yaml`), remove it and run the script again.
3. If the backend works and only the frontend doesn't, make the frontend anew, then run the script again:
   ```bash
   cd /volume1/docker/family-jobs
   sudo docker-compose up -d --no-deps --force-recreate frontend
   ```
4. To go back to the previous version instead, turn off the nightly task and do steps 2 and 3 of [the failed
   rollback](#if-the-log-says-the-rollback-failed-too). Then there are two ways:
   - **Keep everything that was entered** (try this first): leave the database and the files as they are. The previous
     version can usually go on with them.
   - **Give up what was entered since the update began**, only if the previous version can't work with the database: put
     the database and the files that the message names back as in [Putting a copy back](#putting-a-copy-back), but
     **leave out the last two lines of both blocks there** (`docker start` and `docker restart`). They would start the
     failed new version on the database just put back.

   For both ways, start the previous version now:
   ```bash
   cd /volume1/docker/family-jobs
   sudo docker-compose up -d
   sudo docker restart jobs-frontend
   sudo sh -c 'rm -f db-backups/UPDATE-*.txt'
   ```
   Check the app. Turn the task on again once a fixed version is published: the next run would install the same one.

#### Putting a copy back

For a database copy (`db-backups/….sqlite.gz`: the backup `jobs-<time>`, `undone-<time>` or `before-go`) and, if there
is one, the folder with the files of the same moment (`jobs-<time>.files`, `undone-before-<time>` or `before-go-files`).
It **replaces** what the app has now; what is replaced is kept in `db-backups/replaced-<time>.db` (after a crash with a
`-journal` or `-wal` beside it, which belongs to it: without that file the copy may be damaged) and
`db-backups/replaced-files-<time>/`. For `undone-<time>.sqlite.gz`, the database as a new version left it, put only the
database back: its files are still in `data/files`. Everything entered since that copy was made, so also since the undo,
is then gone from the app and only in `replaced-<time>.db`.

The database (write the copy's name in the second line):
```bash
cd /volume1/docker/family-jobs
copy=db-backups/COPY_OF_THE_DATABASE.sqlite.gz
sudo docker stop jobs-backend
sudo sh -c "at=\$(date +%Y%m%d-%H%M%S) &&
    for part in '' -journal -wal; do
        [ ! -e data/jobs.db\$part ] || cp -p data/jobs.db\$part db-backups/replaced-\$at.db\$part || exit 1
    done &&
    cp -p data/jobs.db data/restored.db &&
    gunzip -c '$copy' > data/restored.db &&
    rm -f data/jobs.db-journal data/jobs.db-wal data/jobs.db-shm &&
    mv data/restored.db data/jobs.db"
sudo docker start jobs-backend
sudo docker restart jobs-frontend
```

The files (write the folder's name in the second line):
```bash
cd /volume1/docker/family-jobs
folder=db-backups/FOLDER_WITH_THE_FILES
sudo docker stop jobs-backend
sudo sh -c "test -d '$folder' &&
    { [ ! -e data/files ] || mv data/files db-backups/replaced-files-$(date +%Y%m%d-%H%M%S); } &&
    cp -a '$folder' data/files"
sudo docker start jobs-backend
sudo docker restart jobs-frontend
```

## The backend image is Go

The backend was written in Python until December 2026. Since then `…/backend:latest` is the Go backend, which needs much
less memory and uses the same database, files and `.env`.

- **`compose.yaml` names `…/backend-go:latest`** (the Go backend's name while both existed): that name gets no more
  updates. Run `scripts/deploy-nas.sh` and answer **y** when it shows the repository's `compose.yaml`,
  or change the line by hand and run it with `--force`:
  ```yaml
      image: ghcr.io/frankandreas/family-job-tracking/backend:latest
  ```
  *You see:* `Update complete, backend healthy`.
- **`compose.yaml` is from before the Go backend:** run `scripts/deploy-nas.sh` and answer **y**, too. By hand, it needs
  these two in the `backend:` part:
  ```yaml
      environment:
        - GOMEMLIMIT=64MiB        # a new line beside the others
  ```
  ```yaml
      healthcheck:
        test: [ "CMD-SHELL", "family-jobs healthcheck 2>/dev/null || python3 -c 'import urllib.request; urllib.request.urlopen(\"http://localhost:8000/health\")' 2>/dev/null || exit 1" ]
  ```

**Never switch with `docker-compose up` or in Container Manager.** Change the image's name, then run the script. Only the
script backs up first and can go back.

**Memory:** at rest and freshly started, `sudo docker stats --no-stream jobs-backend` shows about 15 MiB. After a dossier
or a large mail it can show well over 100: that includes files the system keeps in memory as long as nothing else wants
it, so it is no leak. Worry if it stays above 40 at rest the next morning **and** keeps growing from day to day.

**A database that doesn't fit** stops the backend from starting instead of being changed; the script then goes back.

### The way back to Python

The last Python image stays available and uses the same database. Set this line in `compose.yaml` on the NAS and run
`nas-update.sh` there (`scripts/deploy-nas.sh` would offer to replace the file again: answer **N**):

```yaml
    image: ghcr.io/frankandreas/family-job-tracking/backend:sha-fb158ac
```

It goes on with everything entered with Go: changing the image's name **puts no older database in**. This image gets no
more updates, security fixes included, so it is for an emergency only.

### Old backups

A database from before the family hub (PINs, no logins at the hub) can't be used by the Go backend: it refuses to start
(`none of the database's people is linked to the family hub`). To use such a backup, give it to the **Python** image
first:

1. Turn off the nightly task, and switch to [the last Python image](#the-way-back-to-python).
2. Put the old database back as in [Putting a copy back](#putting-a-copy-back). The Python backend updates it when it
   starts.
3. **Log in there once**, which links the people to the hub. Then change the image's name back to `…/backend:latest`, run
   the script, and turn the task on again.

## A second, separate instance

To track applications that only one person may see, e.g. a parent's own job search, run the app a
second time. The two instances share nothing: separate folder, database, files, users, URL and
inbound address, so nobody in one instance can see the other's data. The images and the code are
the same. The examples use the suffix `papa`; pick your own.

| | First instance | Second instance |
|---|---|---|
| NAS folder | `/volume1/docker/family-jobs` | `/volume1/docker/family-jobs-papa` |
| `.env`: `PORT` / `CONTAINER_PREFIX` | `8082` / `jobs` | `8083` / `jobs-papa` |
| Containers | `jobs-backend`, `jobs-frontend` | `jobs-papa-backend`, `jobs-papa-frontend` |
| Address at home | `jobs.local.<domain>` | `jobs-papa.local.<domain>` |
| App key in the hub | `jobs` | `jobs-papa` |
| Tunnel hostname (worker only) | `bewerbungen.<domain>` | `bewerbungen-papa.<domain>` |
| Inbound address | `bewerbungen@<domain>` | `bewerbungen-papa@<domain>` |
| Email Worker | `family-jobs-inbound` | `family-jobs-inbound-papa` |

1. **Install it** as in [Installation](#installation), with the second folder. Use a new
   `INBOUND_SECRET`, and add to its `.env`:
   ```
   PORT=8083
   CONTAINER_PREFIX=jobs-papa
   HUB_APP_KEY=jobs-papa
   APP_URL=https://jobs-papa.local.<domain>
   ```
   `RESEND_API_KEY` and `MAIL_FROM` can be the same as in the first instance. In the Container
   Manager, give the project its own name (e.g. `family-jobs-papa`). In the hub, add a tile with the app key
   `jobs-papa` and tick **only yourself**; add a reverse proxy entry for `jobs-papa.local.<domain>` → port 8083.
2. **Tunnel route (worker only):** add a second published application route `bewerbungen-papa`, path `api/inbound`
   → `HTTP`, `<NAS_IP>:8083`.
3. **Who sees it** is the hub's tile `jobs-papa`: only the people ticked there get in, at home.
4. **Access for the worker:** open the existing application `family-jobs-inbound` and add a second
   public hostname: `bewerbungen-papa`, your domain, path `api/inbound`. The same service token
   and policy then cover both instances.
5. **Deploy the worker a second time** under its own name. `--name` overrides the name in
   `wrangler.toml`, for the deployment and for each secret:
   ```bash
   cd cloudflare/email-worker
   npx wrangler deploy --name family-jobs-inbound-papa
   # APP_URL=https://bewerbungen-papa.<domain>, INBOUND_SECRET of the second instance,
   # CF_ACCESS_CLIENT_ID and CF_ACCESS_CLIENT_SECRET as for the first worker
   for name in APP_URL INBOUND_SECRET CF_ACCESS_CLIENT_ID CF_ACCESS_CLIENT_SECRET FALLBACK_ADDRESS; do
     printf %s "${!name}" | npx wrangler secret put "$name" --name family-jobs-inbound-papa
   done
   ```
   Drop `FALLBACK_ADDRESS` from the list if you don't use one. Later updates of the worker code
   need both deployments: `npx wrangler deploy` and
   `npx wrangler deploy --name family-jobs-inbound-papa`.
6. **Email Routing:** create the custom address `bewerbungen-papa` → **Send to a Worker** →
   `family-jobs-inbound-papa`. Subaddressing is already on, so `bewerbungen-papa+<tag>@` works too.
7. **In the second app:** set the **Eingangsadresse** to `bewerbungen-papa@<domain>` and send a test
   mail.
8. **Updates and backups:** copy `nas-update.sh` into the second folder too and schedule it as a
   second task, some minutes after the first (it reads `CONTAINER_PREFIX` from that folder's `.env`). Add the second
   `data/` folder to Hyper Backup.

   Each instance has its own lock, log, backups and containers. They run the same image names, so each keeps its old
   image under a tag of its own: `:previous` for `jobs`, `:previous-<prefix>` for the second (e.g.
   `:previous-jobs-papa`). An undo in one gives the image name back to the older image on the whole NAS until the next
   pull, the other instance's included; its running containers don't change.

## Troubleshooting

| Symptom | Check |
|---|---|
| Card "Eingehende Mails" is red | the error shown on the card; the mail is still in the Posteingang as `.eml` |
| Mails bounce | the reason is in the worker's log: run `npx wrangler tail family-jobs-inbound` and send the mail again |
| The worker's log says "nicht angenommen (HTTP 302)" | the Access service token or the `api/inbound` Access application |
| It says "HTTP 401" | `INBOUND_SECRET` differs between `.env` and the worker secret |
| It says "APP_URL ist im Worker nicht gesetzt" | the worker secret `APP_URL` (`npx wrangler secret list`) |
| It says "nicht erreichbar" | `APP_URL` in the worker and the tunnel's published application route |
| Mails arrive at the fallback address | the header `X-Family-Jobs-Error` of the forwarded mail says why |
| Card "Erinnerungen" is red | the Resend error shown on the card (unverified domain, wrong key) |
| Reminder e-mails have no links | `APP_URL` in `.env` |
| The app keeps sending you to the family hub | open it at `https://jobs.local.<domain>`; check the hub's `COOKIE_DOMAIN=local.<domain>` |
| "Kein Zugang" after logging in at the hub | the hub tile's app key `jobs`, and that the person is ticked there |

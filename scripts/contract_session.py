"""The contract check's sessions (scripts/contract-check.sh makes the images and the network, then runs this):

  session    one long session on an app database as Python makes it from scratch: every route and every refusal, as a
             parent, a child, a removed person, without a login, at home and from outside; the invented mails of
             scripts/mail-values.py posted twice; documents and the dossier; reminders; the export
  swapped    each backend goes on with the database and files the other one wrote
  crossover  one data folder, Python -> Go -> Python and Go -> Python -> Go: at each change the other backend shows the
             same answers for everything made so far and changes nothing by starting

contract_stack.py says what is compared and which differences are allowed. All people and data are invented. Exit
status 3: something differs, or a route or refusal was not met.
From the budget's backend-go, c6e67bc.
"""

import argparse
import importlib.util
import io
import json
import re
import sqlite3
import sys
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path
from zoneinfo import ZoneInfo

from contract_stack import (ALLOWED, INBOUND, PAGE_HOST, PRIVATE_HOST, ROOT, Compare, Stack, copy_data, files,
                            rows)

sys.path.insert(0, str(ROOT / "tests"))
from mails import build_mail  # noqa: E402  (tests/mails.py: invented mails)

# name: (hub id, role, access)
PEOPLE = {"Anna": (1, "PARENT", True), "Ben": (2, "PARENT", True), "Lia": (3, "CHILD", True),
          "Rudi": (4, "CHILD", True), "Vera": (5, "CHILD", False)}
MB = 1024 * 1024
TODAY = datetime.now(ZoneInfo("Europe/Zurich")).date()


def ago(days, clock="09:30"):
    return f"{TODAY - timedelta(days=days)}T{clock}"


# --- invented files ----------------------------------------------------------------------------------------------------


def picture(kind="PNG", size=(320, 200), seed=0, turn=None, alpha=False):
    from PIL import Image, ImageDraw

    image = Image.new("RGBA" if alpha else "RGB", size, (200, (seed * 37) % 256, 120, 0)[: 4 if alpha else 3])
    draw = ImageDraw.Draw(image)
    for i in range(0, size[0], max(size[0] // 8, 1)):
        draw.rectangle((i, i % size[1], i + size[0] // 16, size[1]), fill=(i * 255 // size[0], 90, (seed * 11) % 256))
    out = io.BytesIO()
    extra = {}
    if turn:
        exif = Image.Exif()
        exif[0x0112] = turn
        extra["exif"] = exif
    if kind == "HEIF":
        import pillow_heif

        pillow_heif.register_heif_opener()
    image.save(out, format=kind, **extra)
    return out.getvalue()


def pdf(*pages):
    """A small PDF with a line of text per page."""
    objects = ["<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"]
    kids = []
    for line in pages:
        content = f"BT /F1 14 Tf 50 780 Td ({line}) Tj ET".encode("latin-1")
        objects.append((f"<< /Length {len(content)} >>", content))
        objects.append(f"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >> >> "
                       f"/Contents {len(objects)} 0 R >>")
        kids.append(len(objects))
    objects[1] = f"<< /Type /Pages /Count {len(kids)} /Kids [{' '.join(f'{k} 0 R' for k in kids)}] >>"
    out = io.BytesIO()
    out.write(b"%PDF-1.4\n")
    offsets = []
    for number, obj in enumerate(objects, 1):
        offsets.append(out.tell())
        out.write(f"{number} 0 obj\n".encode())
        if isinstance(obj, tuple):
            out.write(obj[0].encode() + b"\nstream\n" + obj[1] + b"\nendstream")
        else:
            out.write(obj.encode())
        out.write(b"\nendobj\n")
    xref = out.tell()
    out.write(f"xref\n0 {len(objects) + 1}\n0000000000 65535 f \n".encode())
    for offset in offsets:
        out.write(f"{offset:010} 00000 n \n".encode())
    out.write(f"trailer\n<< /Size {len(objects) + 1} /Root 1 0 R >>\nstartxref\n{xref}\n%%EOF\n".encode())
    return out.getvalue()


def locked(data, user="", owner="owner-invented"):
    from pypdf import PdfReader, PdfWriter

    writer = PdfWriter(clone_from=PdfReader(io.BytesIO(data)))
    writer.encrypt(user_password=user, owner_password=owner)
    out = io.BytesIO()
    writer.write(out)
    return out.getvalue()


def mail_values():
    """The invented mails the Go reader's tests are made of (scripts/mail-values.py)."""
    spec = importlib.util.spec_from_file_location("mail_values", ROOT / "scripts/mail-values.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.MAILS


# --- the routes and refusals that must be met --------------------------------------------------------------------------

ADMIN = {("GET", "/api/users"), ("GET", "/api/users/removed"), ("PATCH", "/api/users/{user_id}"),
         ("DELETE", "/api/users/{user_id}"), ("PATCH", "/api/settings")}
OPEN = {("GET", "/health"), ("GET", "/api/hub"), ("POST", "/api/inbound")}

_APP, _EVENT, _FILE = "Bewerbung nicht gefunden", "Ereignis nicht gefunden", "Datei nicht gefunden"
_MAIL, _DOC, _SUGG = "Mail nicht gefunden", "Unterlage nicht gefunden", "Vorschlag nicht gefunden"
_GONE, _VALUE = "Datei fehlt auf dem NAS", "Value error, "
_LINK = _VALUE + "Der Link muss mit http:// oder https:// beginnen"
_A, _S, _D, _I = "/api/applications", "/api/suggestions", "/api/documents", "/api/inbox/{email_id}"
# (method, route, status, detail) besides the guards', from the code of backend/app
REFUSALS = [
    ("PATCH", "/api/me", 400, "from_hub"), ("PATCH", "/api/me", 422, _VALUE + "Ungültige E-Mail-Adresse"),
    ("PATCH", "/api/users/{user_id}", 400, "from_hub"),
    ("PATCH", "/api/users/{user_id}", 404, "Benutzer nicht gefunden"),
    ("PATCH", "/api/users/{user_id}", 422, _VALUE + "Name fehlt"),
    ("PATCH", "/api/users/{user_id}", 422, _VALUE + "Ungültige E-Mail-Adresse"),
    ("DELETE", "/api/users/{user_id}", 404, "Benutzer nicht gefunden"),
    ("DELETE", "/api/users/{user_id}", 409, "still_in_hub"),
    ("POST", _A, 422, _VALUE + "Firma fehlt"), ("GET", _A + "/{application_id}", 404, _APP),
    ("PATCH", _A + "/{application_id}", 404, _APP), ("PATCH", _A + "/{application_id}", 422, _VALUE + "Firma fehlt"),
    ("DELETE", _A + "/{application_id}", 404, _APP), ("POST", _A + "/{application_id}/events", 404, _APP),
    ("POST", _A + "/{application_id}/events", 422, "Ungültiges Datum"),
    ("POST", _A + "/{application_id}/events", 413, "gross.pdf ist grösser als 25 MB"),
    ("PATCH", "/api/events/{event_id}", 404, _EVENT), ("DELETE", "/api/events/{event_id}", 404, _EVENT),
    ("GET", "/api/attachments/{attachment_id}", 404, _FILE), ("GET", "/api/attachments/{attachment_id}", 404, _GONE),
    ("DELETE", "/api/attachments/{attachment_id}", 404, _FILE),
    ("POST", _D, 422, "Unbekannte Kategorie"), ("POST", _D, 422, "Ungültiges Datum"),
    ("POST", _D, 422, "Erlaubt sind PDF, Word-Dateien (doc, docx, odt, rtf) und Fotos (jpg, png, heic)"),
    ("POST", _D, 422, "Die Datei ist leer"), ("POST", _D, 413, "gross.pdf ist grösser als 25 MB"),
    ("PATCH", _D + "/{document_id}", 404, _DOC), ("PATCH", _D + "/{document_id}", 422, _VALUE + "Titel fehlt"),
    ("POST", _D + "/{document_id}/move", 404, _DOC), ("DELETE", _D + "/{document_id}", 404, _DOC),
    ("GET", _D + "/{document_id}/file", 404, _DOC), ("GET", _D + "/{document_id}/file", 404, _GONE),
    ("GET", _D + "/dossier.pdf", 404, "Keine Unterlage kann ins Dossier"),
    ("POST", "/api/inbound", 503, "Eingehende Mails sind nicht konfiguriert"),
    ("POST", "/api/inbound", 401, "Falsches Inbound-Secret"),
    ("POST", "/api/inbound", 413, "Mail ist grösser als 25 MB"),
    ("POST", _I + "/assign", 404, _MAIL), ("POST", _I + "/assign", 404, _APP),
    ("POST", _I + "/assign", 409, "Mail ist schon zugeordnet"),
    ("POST", _I + "/create-application", 404, _MAIL),
    ("POST", _I + "/create-application", 409, "Mail ist schon zugeordnet"),
    ("POST", _I + "/create-application", 422, _VALUE + "Firma fehlt"),
    ("POST", _I + "/dismiss", 404, _MAIL), ("POST", _I + "/dismiss", 409, "Mail ist schon zugeordnet"),
    ("GET", "/api/emails/{email_id}", 404, _MAIL), ("GET", "/api/emails/{email_id}/raw", 404, _MAIL),
    ("GET", "/api/emails/{email_id}/raw", 404, "Originalmail fehlt auf dem NAS"),
    ("POST", "/api/integrations/reminders/test", 400,
     "Erinnerungen sind nicht konfiguriert (RESEND_API_KEY und MAIL_FROM fehlen)"),
    ("POST", "/api/integrations/reminders/test", 400, "Bitte zuerst eine E-Mail-Adresse speichern"),
    ("POST", "/api/integrations/reminders/test", 502, "Versand fehlgeschlagen: "),
    ("POST", _S, 422, _LINK), ("POST", _S + "/check", 422, _LINK), ("PATCH", _S + "/{suggestion_id}", 422, _LINK),
    ("PATCH", _S + "/{suggestion_id}", 404, _SUGG), ("DELETE", _S + "/{suggestion_id}", 404, _SUGG),
    ("POST", _S + "/{suggestion_id}/apply", 404, _SUGG),
    ("POST", _S + "/{suggestion_id}/apply", 409, "Über diesen Vorschlag ist schon entschieden"),
    ("POST", _S + "/{suggestion_id}/apply", 422, "Firma fehlt"),
    ("POST", _S + "/{suggestion_id}/decline", 404, _SUGG),
    ("POST", _S + "/{suggestion_id}/decline", 409, "Über diesen Vorschlag ist schon entschieden"),
    ("POST", _S + "/{suggestion_id}/reopen", 404, _SUGG),
    ("POST", _S + "/{suggestion_id}/reopen", 409, "Der Vorschlag ist schon offen"),
    # A people list asks the hub at once: down then, also for a login kept
    ("GET", "/api/users", 503, "hub_unavailable"), ("GET", "/api/users/removed", 503, "hub_unavailable"),
]


def guard_refusals(routes):
    out = []
    for method, route, _ in routes:
        if (method, route) in OPEN:
            continue
        out += [(method, route, 401, "not_logged_in"), (method, route, 403, "no_access"),
                (method, route, 503, "hub_unavailable")]
        if method != "GET":
            out.append((method, route, 403, "csrf"))
        if (method, route) in ADMIN:
            out.append((method, route, 403, "admins_only"))
    return out


# --- a session ---------------------------------------------------------------------------------------------------------


class Session(Compare):
    def __init__(self, stack, routes, started, sides=("py", "go"), tags=None):
        super().__init__(started)
        self.stack, self.routes, self.sides = stack, routes, list(sides)
        self.tags = dict(tags or {})
        self.met = set()  # (method, route, status, detail)
        self.last = {}
        self.sizes = {}  # the dossier preview's size per side, until its download

    # -- requests

    def route_of(self, method, path):
        bare = path.split("?")[0]
        return next((t for m, t, r in self.routes if m == method and r.fullmatch(bare)), "")

    def req(self, who, method, path, json_=None, data=None, files_=None, content=None, headers=None, how="home",
            expect=None, compare=True):
        """The same request to each of self.sides. how: home (Bearer), cookie, cookie-bare (no X-Requested-With),
        outside, outside-bare. Returns the first side's JSON (or bytes); the answers are in self.last."""
        head = {}
        if how.startswith("cookie"):
            head["Cookie"] = f"hub_session=tok-{who}"
        elif how.startswith("outside"):
            head["Cf-Connecting-Ip"] = "203.0.113.7"
            if who:
                head["Cf-Access-Jwt-Assertion"] = f"cf-{who}"
        elif who:
            head["Authorization"] = f"Bearer tok-{who}"
        if how in ("cookie", "outside") or (how == "home" and method != "GET"):
            head["X-Requested-With"] = "jobs"  # as the page sends it
        head.update(headers or {})
        route = self.route_of(method, path)
        self.last = {}
        for side in self.sides:
            go = side == "go" and len(self.sides) > 1
            kw = {}
            if json_ is not None:
                body = json.dumps(json_)
                kw["content"] = self.to_go(body) if go else body
                head.setdefault("Content-Type", "application/json")
            if callable(content):  # sent in pieces, without a length
                kw["content"] = content()
            elif content is not None:
                kw["content"] = self.to_go(content) if go else content
            if files_ is not None:
                kw["files"] = files_
            if data is not None:
                kw["data"] = data
            send = {k: (self.to_go(v) if go and isinstance(v, (str, bytes)) else v) for k, v in head.items()}
            url = self.stack.base[side] + (self.to_go(path) if go else path)
            self.last[side] = self.stack.http.request(method, url, headers=send, **kw)
        self.stats["requests"] += 1
        if route == "/api/documents/dossier.pdf" and self.sizes:
            for side, size in self.sizes.items():
                got = self.last[side]
                length = len(got.content) if got.status_code == 200 else 0
                if size != length:
                    self.fail(f"dossier size of {side}", f"the preview says {size}, the download has {length} bytes")
                self.stats["dossier sizes checked against the download"] += 1
        self.sizes = {}
        if route == "/api/documents/dossier":
            self.sizes = {side: got.json()["size"] for side, got in self.last.items() if got.status_code == 200}
        first = self.last[self.sides[0]]
        what = f"{who or 'nobody'} {how} {method} {path} {json.dumps(json_)[:200] if json_ is not None else ''}"
        if expect is not None and first.status_code != expect:
            self.fail("SCRIPT " + what, f"expected {expect}, {self.sides[0]} answered {first.status_code} "
                                        f"{first.text[:300]}")
        body = first.content
        if first.headers.get("content-type", "").startswith("application/json") and first.content:
            body = first.json()
        if len(self.sides) == 2:
            alike = self.answers(what, self.last["py"], self.last["go"], route) if compare else True
            # A route counts as met with a status only when both answered it
            if alike:
                detail = body.get("detail") if isinstance(body, dict) else None
                if isinstance(detail, list):
                    detail = detail[0]["msg"]
                self.met.add((method, route, first.status_code, detail))
            self.data(what, self.stack.folder["py"], self.stack.folder["go"])
        return body

    def select(self, sql, *args):
        con = sqlite3.connect(f"file:{self.stack.folder[self.sides[0]]}/jobs.db?mode=ro", uri=True, timeout=30)
        try:
            return [r[0] for r in con.execute(sql, args)]
        finally:
            con.close()

    def last_id(self, table):
        return self.select(f"select max(id) from {table}")[0]

    def change_database(self, sql):
        """The same change in both databases, past the backends (which must be stopped, or idle)."""
        for side in self.sides:
            con = sqlite3.connect(f"{self.stack.folder[side]}/jobs.db", timeout=30)
            with con:
                con.execute(sql)
            con.close()

    def remove_file(self, relative):
        for side in self.sides:
            (self.stack.folder[side] / "files" / relative).unlink()

    def stop(self):
        for side in self.sides:
            self.stack.stop(side)

    def start(self, **settings):
        for side in self.sides:
            folder = self.stack.started[side][0]
            self.stack.start(side, folder, **settings)

    def restart(self, **settings):
        """Forgets what the backends keep (logins and people for a minute): after a change in the hub."""
        self.stop()
        self.start(**settings)

    # -- reminders

    def mails_sent(self, wait=0):
        for _ in range(int(wait * 20)):
            found = self.stack.ctl("mails")
            if found:
                return found
            time.sleep(0.05)
        return self.stack.ctl("mails")

    def same_mails(self, what, p, g):
        try:
            if len(p) != len(g):
                self.fail(what, f"{len(p)} / {len(g)} mails to Resend")
                return
            self.stats["mails to Resend compared"] += len(p)
            for a, b in zip(p, g):
                x, y = json.loads(a["body"]), json.loads(b["body"])
                self.value(x, y, "mail")
                if a["path"] != b["path"]:
                    raise ValueError(f"path {a['path']} / {b['path']}")
                if a["body"] != b["body"]:
                    self.allow("Resend request bytes")
                for name in sorted(set(a["headers"]) | set(b["headers"])):
                    m, n = a["headers"].get(name), b["headers"].get(name)
                    if m == n or name == "content-length" and a["body"] != b["body"]:
                        continue
                    raise ValueError(f"header {name}: {m!r} / {n!r}")
        except Exception as error:  # Diff, or what isn't JSON
            self.fail(what, f"{error}")

    def test_reminder(self, who="Anna", expect=204, **mode):
        self.stack.ctl("resend", **(mode or {"status": 200}))
        sent = {}
        path = "/api/integrations/reminders/test"
        head = {"Authorization": f"Bearer tok-{who}", "X-Requested-With": "jobs"}
        self.last = {}
        for side in self.sides:
            self.stack.ctl("mails")
            self.last[side] = self.stack.http.post(self.stack.base[side] + path, headers=head)
            sent[side] = self.stack.ctl("mails")
        self.stats["requests"] += 1
        first = self.last[self.sides[0]]
        if expect is not None and first.status_code != expect:
            self.fail(f"SCRIPT test reminder {mode}", f"expected {expect}, answered {first.status_code} {first.text}")
        if len(self.sides) == 2:
            what = f"{who} POST {path} with Resend {mode}"
            if self.answers(what, self.last["py"], self.last["go"], path):
                detail = first.json().get("detail") if first.content else None
                self.met.add(("POST", path, first.status_code, detail))
            self.same_mails(what, sent["py"], sent["go"])
            self.data(what, self.stack.folder["py"], self.stack.folder["go"])
        self.stack.ctl("resend", status=200)
        return sent

    def daily_reminder(self, **mode):
        """The loop's own reminder: it runs at the start, so the day is set back while the backends are stopped."""
        self.stop()
        self.change_database("update settings set reminder_time='00:00', last_reminder_date='2000-01-01'")
        self.stack.ctl("resend", **(mode or {"status": 200}))
        sent = {}
        for side in self.sides:
            self.stack.ctl("mails")
            self.stack.start(side, self.stack.started[side][0])
            sent[side] = self.mails_sent(wait=10)
            time.sleep(1.0)  # the result is stored after the answer
        self.stack.ctl("resend", status=200)
        if len(self.sides) == 2:
            if not sent["py"]:
                self.fail("daily reminder", "Python sent none")
            self.same_mails(f"daily reminder {mode}", sent["py"], sent["go"])
            self.data(f"daily reminder {mode}", self.stack.folder["py"], self.stack.folder["go"])
        elif not sent[self.sides[0]]:
            self.fail("daily reminder", f"{self.sides[0]} sent none")
        self.change_database("update settings set reminder_time='23:59'")
        return sent

    # -- every GET for every person

    def gets(self):
        """(person, how, path) of everything there is to read, for what is in the database now."""
        out = [(None, "home", "/health"), (None, "home", "/api/hub"), (None, "outside", "/api/hub")]
        paths = ["/api/me", "/api/dashboard", "/api/applications", "/api/applications?include_archived=true",
                 "/api/applications?status=open", "/api/applications?q=Z%C3%9CR", "/api/inbox", "/api/suggestions",
                 "/api/documents", "/api/settings", "/api/integrations"]
        paths += [f"/api/applications/{i}" for i in self.select("select id from applications")]
        paths += [f"/api/emails/{i}" for i in self.select("select id from emails")]
        out += [(who, "home", p) for who in ("Anna", "Lia") for p in paths]
        downloads = [f"/api/attachments/{i}" for i in self.select("select id from attachments")]
        downloads += [f"/api/emails/{i}/raw" for i in self.select("select id from emails")]
        downloads += [f"/api/documents/{i}/file" for i in self.select("select id from documents")]
        out += [("Ben", "cookie", p) for p in downloads]
        out += [("Anna", "home", "/api/users"), ("Anna", "home", "/api/users/removed"),
                ("Anna", "outside", "/api/me"), ("Lia", "home", "/api/export"),
                ("Anna", "home", "/api/documents/dossier"), ("Anna", "home", "/api/documents/dossier.pdf")]
        return out

    def read_all(self):
        answers = {}
        for who, how, path in self.gets():
            self.req(who, "GET", path, how=how)
            answers[(who, how, path)] = self.last[self.sides[0]]
        return answers


# --- the long session --------------------------------------------------------------------------------------------------


def people(stack):
    stack.ctl("clear")
    for name, (hub_id, role, access) in PEOPLE.items():
        stack.ctl("add", name=name, role=role, access=int(access), id=hub_id)


def start_of_run(stack, base):
    """Both folders with the app database Python's image makes from scratch."""
    stack.start("py", base / "py")
    time.sleep(1.0)  # its first reminder check
    stack.stop("py")
    # The day's reminder is done, and the next one is late: the loop sends only when the session asks for it
    con = sqlite3.connect(base / "py" / "jobs.db")
    with con:
        con.execute("update settings set reminder_time='23:59', last_reminder_date=?", (TODAY.isoformat(),))
    con.close()
    copy_data(base / "py", base / "go")
    stack.start("py", base / "py")
    stack.start("go", base / "go")


def guards(s):
    s.step = "guards and people"
    s.req(None, "GET", "/health", expect=200)
    s.req(None, "GET", "/api/hub", expect=200)
    s.req(None, "GET", "/api/hub", how="outside", expect=200)
    s.req(None, "GET", "/api/me", expect=401)
    s.req(None, "GET", "/api/me", headers={"Authorization": "Bearer nope"}, expect=401)
    s.req(None, "GET", "/api/me", headers={"Authorization": "Basic abc"}, expect=401)
    s.req("Anna", "GET", "/api/me", expect=200)
    for name in ("Ben", "Lia", "Rudi"):
        s.req(name, "GET", "/api/me", expect=200)
    s.req("Vera", "GET", "/api/me", expect=403)
    s.req("Ben", "GET", "/api/me", how="cookie", expect=200)
    s.req("Ben", "GET", "/api/me", headers={"Cookie": "a=1; hub_session=tok-Anna; hub_session=tok-Ben",
                                            "Authorization": ""}, expect=200)
    s.req("Anna", "GET", "/api/me", how="outside", expect=200)
    s.req(None, "GET", "/api/me", how="outside", expect=401)
    s.req("Nobody", "GET", "/api/me", how="outside", expect=403)
    s.req("Anna", "GET", "/api/me", headers={"Cf-Connecting-Ip": "203.0.113.7"}, expect=401)  # a home token outside
    s.req("Anna", "GET", "/api/nothing", expect=404)
    s.req("Anna", "PUT", "/api/me", expect=405)


def users(s):
    s.step = "users"
    s.req("Anna", "PATCH", "/api/me", {"email": " Anna@Example.CH ", "wants_reminders": True}, expect=200)
    s.req("Ben", "PATCH", "/api/me", {"email": "ben@example.ch"}, how="cookie", expect=200)
    s.req("Lia", "PATCH", "/api/me", {"email": "lia@example.ch", "wants_reminders": False}, how="outside", expect=200)
    s.req("Anna", "PATCH", "/api/me", {"email": "no-address"}, expect=422)
    s.req("Anna", "PATCH", "/api/me", {"email": 5}, expect=422)
    s.req("Anna", "PATCH", "/api/me", {}, expect=200)
    s.req("Anna", "PATCH", "/api/me", {"wants_reminders": None}, expect=500)
    s.req("Anna", "PATCH", "/api/me", content="{", headers={"Content-Type": "application/json"}, expect=422)
    s.req("Anna", "GET", "/api/users", expect=200)
    s.req("Anna", "GET", "/api/users/removed", expect=200)
    lia, rudi, anna = (s.select("select id from users where name=?", n)[0] for n in ("Lia", "Rudi", "Anna"))
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"email": "rudi@example.ch", "wants_reminders": True}, expect=200)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"wants_reminders": None, "email": ""}, expect=200)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"email": "rudi@example.ch", "name": "Rudi", "is_admin": False},
          expect=200)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"name": "Rolf"}, expect=400)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"is_admin": True}, expect=400)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"name": "  "}, expect=422)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"name": "x" * 51}, expect=422)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"email": "@example.ch"}, expect=422)
    s.req("Anna", "PATCH", "/api/users/999", {"email": "x@example.ch"}, expect=404)
    s.req("Anna", "PATCH", "/api/users/abc", {}, expect=422)
    s.req("Lia", "PATCH", f"/api/users/{lia}", {}, expect=403)
    s.req("Anna", "DELETE", f"/api/users/{anna}", expect=409)
    s.req("Anna", "DELETE", "/api/users/999", expect=404)
    # The hub shares the addresses: they are changed there
    s.stack.ctl("share", on=1, emails="Anna:anna@example.ch,Ben:ben@example.ch,Lia:lia@example.ch,"
                                      "Rudi:rudi@example.ch")
    s.restart()
    s.req("Anna", "GET", "/api/users", expect=200)
    s.req("Anna", "PATCH", "/api/me", {"email": "other@example.ch"}, expect=400)
    s.req("Anna", "PATCH", "/api/me", {"email": "anna@example.ch"}, expect=200)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"email": "other@example.ch"}, expect=400)
    s.stack.ctl("share", on=0, emails="")
    # Names, roles and looks follow the hub
    s.stack.ctl("rename", name="Ben", to="Benno")
    s.stack.ctl("role", name="Lia", role="PARENT")
    s.stack.ctl("theme", name="Anna", theme="pastel")
    s.restart()
    s.req("Anna", "GET", "/api/me", expect=200)
    s.req("Anna", "GET", "/api/users", expect=200)
    s.req("Lia", "GET", "/api/users", expect=200)
    s.stack.ctl("rename", name="Benno", to="Ben")
    s.stack.ctl("role", name="Lia", role="CHILD")
    s.stack.ctl("renew", names="Ben")
    s.restart()
    s.req("Ben", "GET", "/api/me", how="cookie", expect=200)
    s.req("Ben", "GET", "/api/me", how="outside", expect=200)
    s.req("Anna", "GET", "/api/users", expect=200)


def settings(s):
    s.step = "settings"
    s.req("Lia", "GET", "/api/settings", expect=200)
    s.req("Lia", "GET", "/api/integrations", expect=200)
    s.req("Lia", "PATCH", "/api/settings", {"followup_days": 3}, expect=403)
    for bad in ({"followup_days": 0}, {"followup_days": 366}, {"followup_days": "x"}, {"followup_days": 7.5},
                {"reminder_time": "24:00"}, {"reminder_time": "7:00"}, {"inbound_address": "nichts"}):
        s.req("Anna", "PATCH", "/api/settings", bad, expect=422)
    s.req("Anna", "PATCH", "/api/settings", {"followup_days": 7, "reminder_time": "23:58"}, expect=200)
    s.req("Anna", "PATCH", "/api/settings", {"followup_days": None, "reminder_time": None,
                                             "inbound_address": " Bewerbungen@Example.CH "}, expect=200)
    strict(s, "PATCH", "/api/settings", {"followup_days": "7"})
    strict(s, "PATCH", "/api/me", {"wants_reminders": "yes"})
    s.req("Anna", "PATCH", "/api/settings", {"inbound_address": ""}, expect=200)
    s.req("Anna", "PATCH", "/api/settings", {"inbound_address": "bewerbungen@example.ch",
                                             "reminder_time": "23:59"}, expect=200)


def strict(s, method, path, body):
    """The spec's "Requests are read strictly": Python takes a text for a number or yes for a boolean, Go refuses. Each
    body here changes nothing, so the two go on alike."""
    s.req("Anna", method, path, body, compare=False)
    got = (s.last["py"].status_code, s.last["go"].status_code)
    if got != (200, 422):
        s.fail(f"strict {path} {body}", f"expected 200 / 422, got {got}")
    s.stats["strict requests shown (200 / 422)"] += 1


def applications(s):
    s.step = "applications"
    made = [
        {"company": " Zürcher Kantonalbank ", "position": "Lehrstelle KV", "location": "Zürich",
         "contact_name": "Frau Muster", "contact_email": " HR@ZKB.example.com ", "contact_phone": "044 000 00 00",
         "posting_url": f"https://{PAGE_HOST}/job?utm_source=x", "channel": "portal", "notes": "Notiz; \"mit\"\nZeile"},
        {"company": "Alpenwerk AG", "position": "Informatik", "contact_email": "hr@alpenwerk.example.com"},
        {"company": "Migros", "contact_email": "hr@migros.example.com", "channel": "post"},
        {"company": "=SUMME(1)", "position": "ß und Straße", "posting_url": "nur Text"},
        {"company": "Ohne Ereignis"},
    ]
    for body in made:
        s.req("Anna" if body["company"] != "Migros" else "Lia", "POST", "/api/applications", body, expect=201)
    for bad in ({}, {"company": 5}, {"company": "x" * 201}, {"company": "x", "channel": "fax"},
                {"company": "x", "contact_phone": "1" * 51}, {"company": "x", "notes": None}):
        s.req("Anna", "POST", "/api/applications", bad, expect=422)
    s.req("Anna", "POST", "/api/applications", {"company": "  "}, expect=422)
    first, alpen, migros, formula, empty = s.select("select id from applications order by id")
    s.req("Anna", "GET", f"/api/applications/{first}", expect=200)
    s.req("Anna", "GET", "/api/applications/999", expect=404)
    s.req("Anna", "GET", "/api/applications/x", expect=422)
    s.req("Lia", "PATCH", f"/api/applications/{first}", {
        "position": "Lehrstelle Kauffrau", "location": None, "contact_email": " NEU@zkb.example.com",
        "channel": "email", "archived": False}, expect=200)
    s.req("Anna", "PATCH", f"/api/applications/{first}", {"company": "Zürcher Kantonalbank", "notes": ""}, expect=200)
    s.req("Anna", "PATCH", f"/api/applications/{first}", {"company": " "}, expect=422)
    s.req("Anna", "PATCH", f"/api/applications/{first}", {"archived": "maybe"}, expect=422)
    s.req("Anna", "PATCH", "/api/applications/999", {"notes": "x"}, expect=404)

    s.step = "events"
    events = f"/api/applications/{first}/events"
    two = [("files", ("Lebenslauf für Zürich (neu).PDF", pdf("CV"), "application/pdf")),
           ("files", ("../../etc/pass wd", b"abc", "text/x-invented")),
           ("files", ('Zitat "eins".png', picture(), "image/png"))]
    s.req("Anna", "POST", events, data={"type": "sent", "occurred_at": ago(40), "note": "  abgeschickt "},
          files_=two, expect=201)
    s.req("Lia", "POST", events, data={"type": "mail_sent", "occurred_at": "2026-10-01T09:30:00+02:00"},
          files_=[("files", ("Lebenslauf für Zürich (neu).PDF", pdf("CV 2"), "application/pdf"))], expect=201)
    for i, when in enumerate(("2026-10-01T07:30:00Z", "2026-10-02", "2026-03-29T02:30", "2025-10-26T02:30",
                              "2026-10-03 10:00:00.123456", " 2026-10-04T10:00 ")):
        s.req("Anna", "POST", events, data={"type": "note", "occurred_at": when, "note": f"n{i}"}, expect=201)
    s.req("Anna", "POST", events, data={"type": "note", "occurred_at": "gestern"}, expect=422)
    s.req("Anna", "POST", events, data={"type": "party", "occurred_at": ago(1)}, expect=422)
    s.req("Anna", "POST", events, data={"type": "note"}, expect=422)
    s.req("Anna", "POST", "/api/applications/999/events", data={"type": "note", "occurred_at": ago(1)}, expect=404)
    big = [("files", ("klein.pdf", b"x", "application/pdf")),
           ("files", ("gross.pdf", b"x" * (25 * MB + 1), "application/pdf"))]
    s.req("Anna", "POST", events, data={"type": "note", "occurred_at": ago(1)}, files_=big, expect=413)
    s.req("Anna", "POST", f"/api/applications/{alpen}/events", data={"type": "sent", "occurred_at": ago(30)},
          expect=201)
    s.req("Anna", "POST", f"/api/applications/{migros}/events", data={"type": "interview", "occurred_at": ago(2)},
          expect=201)
    for kind in ("sent", "position_filled"):
        s.req("Anna", "POST", f"/api/applications/{formula}/events",
              data={"type": kind, "occurred_at": ago(20 if kind == "sent" else 10), "note": "=1+1"}, expect=201)
    # Two closing events at one moment: which one names the status must be the same
    for kind in ("offer", "rejection", "note"):
        s.req("Anna", "POST", f"/api/applications/{empty}/events",
              data={"type": kind, "occurred_at": ago(5), "note": kind}, expect=201)
    s.req("Anna", "GET", f"/api/applications/{empty}", expect=200)
    event = s.select("select id from events where note='n0'")[0]
    s.req("Anna", "PATCH", f"/api/events/{event}", {"type": "call", "note": " geändert ",
                                                    "occurred_at": "2026-10-05T12:00:00"}, expect=200)
    s.req("Anna", "PATCH", f"/api/events/{event}", {"occurred_at": "2026-10-05T12:00:00+05:00"}, expect=200)
    s.req("Anna", "PATCH", f"/api/events/{event}", {"type": None, "note": None, "occurred_at": None}, expect=200)
    s.req("Anna", "PATCH", f"/api/events/{event}", {"type": "party"}, expect=422)
    s.req("Anna", "PATCH", f"/api/events/{event}", {"occurred_at": "gestern"}, expect=422)
    s.req("Anna", "PATCH", "/api/events/999", {"note": "x"}, expect=404)
    s.req("Anna", "DELETE", f"/api/events/{event}", expect=204)
    s.req("Anna", "DELETE", "/api/events/999", expect=404)

    s.step = "attachments"
    ids = s.select("select id from attachments order by id")
    for i in ids:
        s.req("Anna", "GET", f"/api/attachments/{i}", expect=200)
    s.req("Anna", "GET", f"/api/attachments/{ids[0]}", headers={"Range": "bytes=0-9"}, expect=206)
    s.req("Ben", "GET", f"/api/attachments/{ids[0]}", how="cookie", expect=200)  # Ben's login wants renewing
    s.req("Anna", "GET", "/api/attachments/999", expect=404)
    s.remove_file(s.select("select path from attachments where id=?", ids[2])[0])
    s.req("Anna", "GET", f"/api/attachments/{ids[2]}", expect=404)
    s.req("Anna", "DELETE", f"/api/attachments/{ids[2]}", expect=204)
    s.req("Anna", "DELETE", f"/api/attachments/{ids[1]}", expect=204)
    s.req("Anna", "DELETE", "/api/attachments/999", expect=404)

    s.step = "lists"
    for query in ("", "?include_archived=true", "?status=open", "?status=closed_rejection", "?status=nonsense",
                  "?q=z%C3%BCR", "?q=STRASSE", "?include_archived=yes",
                  "?include_archived=1", "?include_archived=off", "?status=", "?q=", "?q=%20", "?q=ag&q=migros",
                  "?status=open&status=draft", "?unknown=1"):
        s.req("Anna", "GET", "/api/applications" + query, expect=200)
    s.req("Anna", "GET", "/api/applications?include_archived=maybe", expect=422)
    s.req("Anna", "PATCH", f"/api/applications/{empty}", {"archived": True}, expect=200)
    s.req("Anna", "GET", "/api/applications", expect=200)
    s.req("Anna", "GET", "/api/applications?include_archived=true", expect=200)
    s.req("Lia", "GET", "/api/dashboard", expect=200)


def documents(s):
    s.step = "documents"
    docs = "/api/documents"
    s.req("Anna", "GET", docs, expect=200)
    s.req("Anna", "GET", docs + "/dossier", expect=200)
    s.req("Anna", "GET", docs + "/dossier.pdf", expect=404)

    def add(name, content, category="report", expect=201, **fields):
        return s.req("Lia", "POST", docs, data={"category": category, **fields},
                     files_=[("file", (name, content, "application/x-whatever"))], expect=expect)

    add("Brief.pdf", pdf("Motivationsschreiben eins", "Seite zwei"), "letter", title="Brief an Zürich")
    add("cv.pdf", locked(pdf("Lebenslauf gesperrt")), "cv", issued_on="2026-09-01", note="nur gegen Ändern gesperrt")
    add("Zeugnis 1.pdf", pdf("Zeugnis eins"), title="Zeugnis  1. Semester", issued_on="2026-07-10")
    add("Zeugnis 2.pdf", pdf("Zeugnis zwei"), issued_on=" ")
    add("geheim.pdf", locked(pdf("geheim"), user="invented"), "certificate")
    add("kaputt.pdf", b"%PDF-1.4\ngarbage that is no PDF\n%%EOF\n", "certificate")
    add("halb.pdf", pdf("abgeschnitten")[:120], "certificate")
    add("foto.JPG", picture("JPEG", (3000, 2000), 1, turn=6), "other", title="Foto quer")
    add("klein.png", picture("PNG", (200, 120), 2, alpha=True), "other")
    add("bild.webp", picture("WEBP", (900, 1800), 3), "other")
    add("handy.heic", picture("HEIF", (1200, 900), 4), "other")
    add("kein-bild.jpg", b"not a picture", "other")
    add("Lebenslauf.docx", b"PK\x03\x04 invented", "cv")
    add("x" * 120 + ".pdf", pdf("lang"), title="y" * 250)
    add("ohne-titel.tar.PDF", pdf("Titel aus dem Namen"), title="   ")
    add("a.pdf", pdf("x"), "diary", expect=422)
    add("a.pdf", pdf("x"), expect=422, issued_on="10.10.2026")
    add("a.exe", b"x", expect=422)
    add("a.pdf", b"", expect=422)
    add("gross.pdf", b"x" * (25 * MB + 1), expect=413)
    s.req("Lia", "POST", docs, data={"category": "cv"}, expect=422)
    ids = {name: i for i, name in zip(s.select("select id from documents order by id"),
                                      s.select("select filename from documents order by id"))}
    for i in ids.values():
        s.req("Anna", "GET", f"{docs}/{i}/file", expect=200)
    s.req("Anna", "GET", docs, expect=200)
    s.req("Anna", "GET", docs + "/dossier", expect=200)
    s.req("Anna", "GET", docs + "/dossier.pdf", expect=200)

    s.step = "documents changed"
    brief, z1, z2, word = ids["Brief.pdf"], ids["Zeugnis 1.pdf"], ids["Zeugnis 2.pdf"], ids["Lebenslauf.docx"]
    s.req("Anna", "PATCH", f"{docs}/{word}", {"in_dossier": True}, expect=200)
    s.req("Anna", "PATCH", f"{docs}/{brief}", {"title": " Neuer Titel ", "note": "x", "issued_on": "2026-08-08"},
          expect=200)
    s.req("Anna", "PATCH", f"{docs}/{brief}", {"issued_on": None, "title": None, "note": None, "category": None},
          expect=200)
    s.req("Anna", "PATCH", f"{docs}/{brief}", {"title": "  "}, expect=422)
    s.req("Anna", "PATCH", f"{docs}/{brief}", {"category": "diary"}, expect=422)
    s.req("Anna", "PATCH", f"{docs}/{brief}", {"title": "x" * 201}, expect=422)
    s.req("Anna", "PATCH", f"{docs}/{z2}", {"category": "letter"}, expect=200)
    s.req("Anna", "PATCH", f"{docs}/{z2}", {"category": "report"}, expect=200)
    s.req("Anna", "PATCH", f"{docs}/999", {"note": "x"}, expect=404)
    for direction in ("down", "down", "up", "up", "up"):
        s.req("Lia", "POST", f"{docs}/{z1}/move", {"direction": direction}, expect=200)
    s.req("Anna", "POST", f"{docs}/{z1}/move", {"direction": "left"}, expect=422)
    s.req("Anna", "POST", f"{docs}/999/move", {"direction": "up"}, expect=404)
    s.req("Anna", "PATCH", f"{docs}/{z1}", {"outdated": True}, expect=200)
    s.req("Anna", "PATCH", f"{docs}/{ids['kaputt.pdf']}", {"in_dossier": False}, expect=200)
    s.remove_file(s.select("select path from documents where id=?", ids["halb.pdf"])[0])
    s.req("Anna", "GET", f"{docs}/{ids['halb.pdf']}/file", expect=404)
    s.req("Anna", "PATCH", f"{docs}/{ids['halb.pdf']}", {"category": "other"}, expect=200)  # a missing file stays
    s.req("Anna", "GET", docs + "/dossier", expect=200)
    s.req("Anna", "GET", docs + "/dossier.pdf", expect=200)
    s.req("Anna", "GET", f"{docs}/999/file", expect=404)
    s.req("Anna", "DELETE", f"{docs}/{ids['geheim.pdf']}", expect=204)
    s.req("Anna", "DELETE", f"{docs}/999", expect=404)


def inbound(s, raw, envelope=None, expect=200, secret=INBOUND, **kw):
    headers = {"Content-Type": "message/rfc822"}
    if secret is not None:
        headers["X-Inbound-Secret"] = secret
    if envelope:
        headers["X-Envelope-To"] = envelope.strip().encode("utf-8").decode("latin-1")
    return s.req(None, "POST", "/api/inbound", content=raw, headers=headers, expect=expect, **kw)


def mails(s):
    s.step = "mails: refusals"
    inbound(s, b"x", secret=None, expect=401)
    inbound(s, b"x", secret="falsch", expect=401)
    inbound(s, b"x" * (25 * MB + 1), expect=413)
    inbound(s, lambda: iter([b"x" * MB] * 25 + [b"x"]), expect=413)  # without a length

    s.step = "mails of mail-values.py"
    found = mail_values()
    for i, (name, raw, envelope) in enumerate(found):
        s.step = f"mail {name}"
        unique = raw.replace(b"<a1@alpenwerk.example.com>", f"<a1.{i}@alpenwerk.example.com>".encode())
        inbound(s, unique, envelope)
        inbound(s, unique, envelope)  # the worker delivers it twice
    s.stats["mails of mail-values.py"] = len(found)

    s.step = "mails: tags and forwards"
    zkb, alpen, migros = s.select("select id from applications order by id limit 3")
    tag = {i: s.select("select mail_tag from applications where id=?", i)[0] for i in (zkb, alpen, migros)}
    own = "Anna <anna@example.ch>"
    pdf_file = ("Vertrag für Lia.pdf", pdf("Vertrag"), "application/pdf")
    cases = [
        ("tagged", dict(to=f"bewerbungen+{tag[zkb]}@example.ch", sender="x@unbekannt.example.net",
                        attachments=[pdf_file, ("bild.png", picture(), "image/png")]), None),
        ("tag in envelope", dict(to="bewerbungen@example.ch"), f"bewerbungen+{tag[alpen]}@example.ch"),
        ("tag in cc, upper case", dict(to="a@example.ch", cc=f"Bewerbungen+{tag[migros].upper()}@Example.ch"), None),
        ("by domain", dict(to="bewerbungen@example.ch", sender="Jemand <neu@alpenwerk.example.com>",
                           html="<p>Hallo <a href='https://alpenwerk.example.com/x'>Link</a></p>"), None),
        ("freemail", dict(to="bewerbungen@example.ch", sender="x@gmail.com"), None),
        ("forward of an own address", dict(sender=own, subject="Fwd: Antwort", to="bewerbungen@example.ch",
                                           body="Von: Personal <hr@migros.example.com>\n\nHallo"), None),
        ("forward, From line", dict(sender=own, subject="WG: Re: Stelle", to="bewerbungen@example.ch",
                                    body="> From: hr@alpenwerk.example.com\n\nHi", attachments=[pdf_file]), None),
        ("own, not forwarded", dict(sender=own, subject="Meine Bewerbung", to="bewerbungen@example.ch",
                                    body="Von: hr@migros.example.com"), None),
        ("suggestion", dict(sender=own, subject="Fwd: Lehrstelle bei Beispiel", to="bewerbungen+vorschlag@example.ch",
                            body=f"Schau: https://{PAGE_HOST}/job?b=2&a=1 und http://{PAGE_HOST}/plain/#teil "
                                 f"({PAGE_HOST}) https://{PAGE_HOST}/job?a=1&b=2&utm_x=1."), None),
        ("suggestion without link", dict(sender=own, to="bewerbungen+vorschlag@example.ch", body="nichts"), None),
        ("suggestion from a stranger", dict(sender="x@fremd.example.net", to="bewerbungen+vorschlag@example.ch",
                                            body=f"https://{PAGE_HOST}/fremd"), None),
        ("suggestion, many links", dict(sender=own, to="bewerbungen+vorschlag@example.ch",
                                        body=" ".join(f"https://{PAGE_HOST}/n/{i}" for i in range(15))), None),
        ("same names", dict(to=f"bewerbungen+{tag[zkb]}@example.ch",
                            attachments=[pdf_file, pdf_file, pdf_file]), None),
        ("unassigned with file", dict(sender="Chef <chef@neu.example.org>", to="bewerbungen@example.ch",
                                      subject="Einladung: Schnuppern / 1. Tag", attachments=[pdf_file]), None),
        ("second unassigned", dict(sender="Chef <chef@neu.example.org>", to="bewerbungen@example.ch",
                                   subject="Noch eine", attachments=[pdf_file]), None),
        ("third unassigned", dict(sender="chef@neu.example.org", to="bewerbungen@example.ch", subject="Drei"), None),
    ]
    for i, (name, options, envelope) in enumerate(cases):
        s.step = f"mail {name}"
        raw = build_mail(message_id=f"<case{i}@example.com>", **options)
        inbound(s, raw, envelope)
        inbound(s, raw, envelope)
    s.step = "mail unreadable"
    broken = (b"From: hr@migros.example.com\r\nSubject: kaputt\r\nMessage-ID: <broken@example.com>\r\nContent-Type: "
              b"text/plain; charset=x-unbekannt\r\nContent-Transfer-Encoding: base64\r\n\r\nSGFsbG8=\r\n")
    inbound(s, broken)
    inbound(s, broken)
    s.req("Anna", "GET", "/api/integrations", expect=200)
    inbound(s, build_mail(message_id="<good-again@example.com>"))
    s.req("Anna", "GET", "/api/integrations", expect=200)


def inbox(s):
    s.step = "inbox"
    s.req("Anna", "GET", "/api/inbox", expect=200)
    zkb, alpen = s.select("select id from applications order by id limit 2")

    def waiting(subject):
        return s.select("select id from emails where subject=? and application_id is null", subject)[0]

    one, two, three = waiting("Einladung: Schnuppern / 1. Tag"), waiting("Noch eine"), waiting("Drei")
    s.req("Anna", "GET", f"/api/emails/{one}", expect=200)
    s.req("Anna", "GET", f"/api/emails/{one}/raw", expect=200)
    s.req("Anna", "GET", "/api/emails/9999", expect=404)
    s.req("Anna", "GET", "/api/emails/9999/raw", expect=404)
    s.req("Anna", "POST", "/api/inbox/9999/assign", {"application_id": zkb}, expect=404)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {"application_id": 9999}, expect=404)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {"application_id": zkb, "event_type": "party"}, expect=422)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {}, expect=422)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {"application_id": zkb, "event_type": "interview"}, expect=200)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {"application_id": zkb}, expect=409)
    s.req("Anna", "POST", f"/api/inbox/{one}/dismiss", expect=409)
    s.req("Anna", "POST", f"/api/inbox/{one}/create-application", {"company": "Neu"}, expect=409)
    s.req("Anna", "POST", f"/api/inbox/{two}/create-application", {"company": " "}, expect=422)
    s.req("Anna", "POST", "/api/inbox/9999/create-application", {"company": "Neu"}, expect=404)
    s.req("Lia", "POST", f"/api/inbox/{two}/create-application", {"company": " Neue Firma ", "position": "KV"},
          expect=201)
    s.req("Anna", "POST", f"/api/inbox/{three}/dismiss", expect=204)
    s.req("Anna", "POST", "/api/inbox/9999/dismiss", expect=404)
    s.req("Anna", "GET", "/api/inbox", expect=200)
    # A mail's event deleted: the mail goes back to the inbox with its files
    event = s.select("select id from events where email_id=?", one)[0]
    s.req("Anna", "DELETE", f"/api/events/{event}", expect=204)
    s.req("Anna", "GET", "/api/inbox", expect=200)
    s.req("Anna", "POST", f"/api/inbox/{one}/assign", {"application_id": alpen}, expect=200)
    tagged = s.select("select id from emails where application_id=? order by id limit 1", zkb)[0]
    s.req("Anna", "GET", f"/api/emails/{tagged}/raw", expect=200)
    s.remove_file(s.select("select raw_path from emails where id=?", tagged)[0])
    s.req("Anna", "GET", f"/api/emails/{tagged}/raw", expect=404)
    gone = s.select("select id from attachments where email_id is not null order by id limit 1")[0]
    s.req("Anna", "DELETE", f"/api/attachments/{gone}", expect=204)


def suggestions(s):
    s.step = "suggestions"
    base = "/api/suggestions"
    s.req("Anna", "GET", base, expect=200)
    s.req("Lia", "POST", base, {"url": f" https://www.{PAGE_HOST}/job/?utm_a=1#x ", "company": "Beispiel",
                                "position": "KV", "location": "Bern", "deadline": str(TODAY + timedelta(days=3)),
                                "note": "schön; \"gut\""}, expect=201)
    s.req("Anna", "POST", base, {"url": f"http://{PAGE_HOST}/plain", "deadline": str(TODAY - timedelta(days=1))},
          expect=201)
    s.req("Anna", "POST", base, {"url": "https://jobs.example.org/a?z=1&a=%C3%BC+x"}, expect=201)
    for bad in ({"url": "ftp://x.example.com"}, {"url": "https://"}, {}, {"url": "https://x.example.com", "deadline":
                "morgen"}, {"url": "https://x.example.com/" + "a" * 500}):
        s.req("Anna", "POST", base, bad, expect=422)

    s.step = "page titles"
    pages = ["/job", "/plain", "/latin1", "/long", "/empty", "/nohtml", "/gone", "/big", "/redirect",
             "/redirect-private", "/redirect-port", "/loop", "/slow", "/missing"]
    urls = [f"https://{PAGE_HOST}{p}" for p in pages] + [
        f"http://{PAGE_HOST}/job?a=1", f"https://{PRIVATE_HOST}/job", f"http://{PAGE_HOST}:8086/job",
        "http://127.0.0.1/job", "http://[::1]/job", "http://gibtsnicht.example.com/job", f"https://{PAGE_HOST}:443/job",
        f"https://www.{PAGE_HOST}/job"]
    s.stack.ctl("hits")
    for url in urls:
        s.step = f"page title {url}"
        s.req("Anna", "POST", base + "/check", {"url": url}, expect=200)
    s.step = "page title of a server that closes"
    s.req("Anna", "POST", base + "/check", {"url": f"https://{PAGE_HOST}/close"}, compare=False)
    titles = (s.last["py"].json()["title"], s.last["go"].json()["title"]) if len(s.sides) == 2 else None
    if titles != (None, "Lehrstelle KV"):
        s.fail("page of a server that closes the connection", f"expected Python none, Go the title: {titles}")
    s.stats["pages only Go reads (the server closes the connection)"] += 1
    hits = s.stack.ctl("hits")
    seen = [(h["host"], h["path"], h["agent"], h["accept"]) for h in hits]
    if len(s.sides) == 2:
        # One after the other: Python's requests of a link, then Go's
        counts = {hit: seen.count(hit) for hit in seen}
        odd = {hit: n for hit, n in counts.items() if n % 2}
        if odd:
            s.fail("page requests", f"not made by both alike: {odd}")
        s.stats["page requests seen"] = len(hits)

    s.step = "suggestions changed"
    one, two, three = s.select("select id from suggestions order by id limit 3")
    s.req("Anna", "PATCH", f"{base}/{one}", {"company": "Beispiel AG", "deadline": None, "note": None}, expect=200)
    s.req("Anna", "PATCH", f"{base}/{one}", {"url": f"https://{PAGE_HOST}/job2/", "deadline": "2027-01-31"},
          expect=200)
    s.req("Anna", "PATCH", f"{base}/{one}", {"url": "nichts"}, expect=422)
    s.req("Anna", "PATCH", f"{base}/999", {"note": "x"}, expect=404)
    s.req("Anna", "POST", base + "/check", {"url": "nichts"}, expect=422)
    s.req("Lia", "POST", f"{base}/{two}/apply", {}, expect=422)  # no company
    s.req("Lia", "POST", f"{base}/{two}/apply", {"company": "  "}, expect=422)
    s.req("Lia", "POST", f"{base}/{two}/apply", {"company": " Aus Vorschlag ", "position": "x"}, expect=201)
    s.req("Lia", "POST", f"{base}/{two}/apply", {}, expect=409)
    s.req("Anna", "POST", f"{base}/999/apply", {}, expect=404)
    s.req("Anna", "POST", f"{base}/{two}/decline", {"reason": "x"}, expect=409)
    s.req("Anna", "POST", f"{base}/{one}/decline", {"reason": " zu weit "}, expect=200)
    s.req("Anna", "POST", f"{base}/999/decline", {}, expect=404)
    s.req("Anna", "POST", f"{base}/{one}/reopen", expect=200)
    s.req("Anna", "POST", f"{base}/{one}/reopen", expect=409)
    s.req("Anna", "POST", f"{base}/999/reopen", expect=404)
    s.req("Anna", "POST", f"{base}/{two}/reopen", expect=200)
    s.req("Anna", "POST", f"{base}/{two}/apply", {"location": "Basel", "company": "Nochmal"}, expect=201)
    s.req("Anna", "POST", base + "/check", {"url": f"https://{PAGE_HOST}/job2"}, expect=200)
    s.req("Anna", "POST", base + "/check", {"url": f"https://{PAGE_HOST}/job?utm_source=y"}, expect=200)
    s.req("Anna", "DELETE", f"{base}/{three}", expect=204)
    s.req("Anna", "DELETE", f"{base}/999", expect=404)
    s.req("Anna", "GET", base, expect=200)


def reminders(s):
    s.step = "reminders"
    rudi = s.select("select id from users where name='Rudi'")[0]
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"email": "", "wants_reminders": False}, expect=200)
    s.test_reminder("Rudi", expect=400)  # no address
    s.test_reminder("Anna")
    s.test_reminder("Ben", status=422, body='{"message": "invented refusal ' + "ü" * 400 + '"}', expect=502)
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.test_reminder("Anna", status=500, body="kaputt", expect=502)
    s.test_reminder("Anna", close="1", expect=502)
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.step = "reminders: Resend redirects"
    s.stack.ctl("resend", status=302)
    head = {"Authorization": "Bearer tok-Anna", "X-Requested-With": "jobs"}
    got = [s.stack.http.post(s.stack.base[side] + "/api/integrations/reminders/test", headers=head).status_code
           for side in s.sides]
    if got != [204, 502]:
        s.fail("a redirect of Resend", f"expected Python to follow it (204) and Go not (502), got {got}")
    s.stats["redirect of Resend: Python 204, Go 502"] += 1
    s.stack.ctl("mails")
    s.stack.ctl("resend", status=200)
    s.stack.ctl("hits")
    s.test_reminder("Anna")
    s.step = "reminders"
    s.daily_reminder(status=500, body="kaputt")
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.daily_reminder()
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.req("Anna", "PATCH", "/api/settings", {"reminder_time": "23:59"}, expect=200)


def export(s):
    s.step = "export"
    s.req("Anna", "GET", "/api/export", expect=200)
    s.req("Lia", "GET", "/api/export", how="cookie", expect=200)


def removed(s):
    s.step = "a removed person"
    rudi = s.select("select id from users where name='Rudi'")[0]
    s.req("Rudi", "POST", "/api/applications", {"company": "Von Rudi"}, expect=201)
    s.stack.ctl("access", name="Rudi", on=0)
    s.restart()
    s.req("Anna", "GET", "/api/users", expect=200)
    s.req("Anna", "GET", "/api/users/removed", expect=200)
    s.req("Rudi", "GET", "/api/me", expect=403)
    s.req("Rudi", "GET", "/api/me", how="outside", expect=403)
    s.req("Anna", "PATCH", f"/api/users/{rudi}", {"wants_reminders": True}, expect=200)
    s.req("Anna", "GET", "/api/integrations", expect=200)


def matrix(s):
    """Every route for everybody who must be refused."""
    s.step = "guards on every route"
    lia = s.select("select id from users where name='Lia'")[0]
    for method, route, _ in s.routes:
        if (method, route) in OPEN:
            continue
        path = re.sub(r"\{\w+\}", "1", route)
        s.req(None, method, path, expect=401)
        s.req("Nobody", method, path, expect=401)
        s.req(None, method, path, how="outside", expect=401)
        s.req("Vera", method, path, expect=403)
        s.req("Rudi", method, path, expect=403)
        s.req("Rudi", method, path, how="outside", expect=403)
        if method != "GET":
            s.req("Anna", method, path, how="cookie-bare", expect=403)
            s.req("Anna", method, path, how="outside-bare", expect=403)
            s.req("Anna", method, path, how="cookie-bare", headers={"X-Requested-With": "budget"}, expect=403)
        if (method, route) in ADMIN:
            s.req("Lia", method, re.sub(r"\{\w+\}", str(lia), route), expect=403)
    s.step = "hub down"
    s.req("Anna", "GET", "/api/me", expect=200)
    s.stack.ctl("down", on=1)
    s.req("Anna", "GET", "/api/me", expect=200)  # the login is kept
    s.req("Anna", "GET", "/api/users", expect=503)
    s.req("Anna", "GET", "/api/users/removed", expect=503)
    for method, route, _ in s.routes:
        if (method, route) not in OPEN:
            s.req("Ghost", method, re.sub(r"\{\w+\}", "1", route), expect=503)  # a login never seen
    s.stack.ctl("down", on=0)


def deletions(s):
    s.step = "deletions"
    rudi = s.select("select id from users where name='Rudi'")[0]
    s.req("Anna", "DELETE", f"/api/users/{rudi}", expect=204)
    zkb = s.select("select id from applications order by id limit 1")[0]
    s.req("Anna", "DELETE", f"/api/applications/{zkb}", expect=204)
    s.req("Anna", "DELETE", f"/api/applications/{zkb}", expect=404)
    s.req("Anna", "GET", "/api/inbox", expect=200)
    s.req("Anna", "GET", "/api/suggestions", expect=200)
    s.req("Anna", "GET", "/api/dashboard", expect=200)


def not_configured(s):
    s.step = "not configured"
    s.stop()
    s.start(INBOUND_SECRET="", RESEND_API_KEY="", APP_URL="")
    inbound(s, build_mail(message_id="<aus@example.com>"), expect=503)
    s.test_reminder("Anna", expect=400)
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.restart(APP_URL="")
    s.test_reminder("Anna")
    s.req("Anna", "GET", "/api/integrations", expect=200)
    s.restart()


def deliberate(s):
    """Differences known from the port's reports, each shown with a request that changes nothing: (Python, Go)."""
    s.step = "deliberate differences"
    attachment = s.select("select id from attachments order by id limit 1")[0]
    application = s.select("select id from applications order by id limit 1")[0]
    who = {"Authorization": "Bearer tok-Anna", "X-Requested-With": "jobs"}
    json_ = {**who, "Content-Type": "application/json"}
    probes = [
        ("HEAD on a GET route", "HEAD", "/health", {}, None, (405, 200)),
        ("two slashes", "GET", "//health", {}, None, (404, 307)),
        ("a slash at the end", "GET", "/api/me/", who, None, (307, 404)),
        ("/docs", "GET", "/docs", {}, None, (200, 404)),
        ("/redoc", "GET", "/redoc", {}, None, (200, 404)),
        ("a path id 1.0", "GET", f"/api/applications/{application}.0", who, None, (200, 422)),
        ("broken JSON without a login", "POST", "/api/applications", {"Content-Type": "application/json"}, b"{",
         (422, 401)),
        ("a JSON body over 1 MiB", "PATCH", "/api/applications/999999", json_,
         json.dumps({"notes": "x" * (MB + 10)}).encode(), (404, 413)),
        ("a lower-case z in a time", "PATCH", "/api/events/999999", json_,
         b'{"occurred_at": "2026-10-01T10:00:00z"}', (404, 422)),
        ("a day with a time", "PATCH", "/api/suggestions/999999", json_, b'{"deadline": "2027-01-01T00:00:00"}',
         (404, 422)),
        ("a time as a number", "PATCH", "/api/events/999999", json_, b'{"occurred_at": 1780000000}', (404, 422)),
        ("a malformed Range", "GET", f"/api/attachments/{attachment}", {**who, "Range": "bytes=abc"}, None,
         (400, 416)),
    ]
    for name, method, path, headers, content, expected in probes:
        got = tuple(s.stack.http.request(method, s.stack.base[side] + path, headers=headers,
                                         content=content).status_code for side in s.sides)
        if got != expected:
            s.fail(f"listed difference: {name}", f"expected Python / Go {expected}, got {got}")
        print(f"      {name}: {method} {path}: Python {got[0]}, Go {got[1]}")
        s.stats["listed differences shown"] += 1
    s.data("the listed differences", s.stack.folder["py"], s.stack.folder["go"])


def long_session(s):
    for part in (guards, users, settings, applications, documents, mails, inbox, suggestions, reminders, export,
                 removed, matrix):
        print(f"   {part.__name__}", flush=True)
        part(s)
    print("   not configured, read all, deletions", flush=True)
    not_configured(s)
    s.step = "read all"
    s.read_all()
    deliberate(s)
    deletions(s)
    export(s)


# --- going on with the other's data ------------------------------------------------------------------------------------


def activity(s, n):
    """A bit of everything, to do again with the same data folder."""
    s.step = f"activity {n}"
    made = s.req("Anna", "POST", "/api/applications",
                 {"company": f"Wechsel {n} GmbH", "contact_email": f"hr@wechsel{n}.example.com"}, expect=201)
    s.req("Lia", "POST", f"/api/applications/{made['id']}/events", data={"type": "sent", "occurred_at": ago(15 + n)},
          files_=[("files", (f"Brief {n}.pdf", pdf(f"Brief {n}"), "application/pdf"))], expect=201)
    tag = s.select("select mail_tag from applications where id=?", made["id"])[0]
    # The first side's tag; req writes Go's where Go is asked
    inbound(s, build_mail(to=f"bewerbungen+{tag}@example.ch", sender=f"hr@wechsel{n}.example.com",
                          message_id=f"<tagged{n}@example.com>", attachments=[("a.pdf", pdf("a"), "application/pdf")]))
    inbound(s, build_mail(to="bewerbungen@example.ch", sender=f"x@irgendwo{n}.example.org", subject=f"Offen {n}",
                          message_id=f"<open{n}@example.com>"))
    inbound(s, f"From: x@example.com\r\nMessage-ID: <b{n}@x>\r\nContent-Type: text/plain; charset=x-nix\r\n\r\nz{n}"
            .encode())
    inbound(s, build_mail(sender="anna@example.ch", to="bewerbungen+vorschlag@example.ch",
                          body=f"https://{PAGE_HOST}/wechsel/{n}", message_id=f"<sug{n}@example.com>"))
    s.req("Lia", "POST", "/api/documents", data={"category": "other", "title": f"Foto {n}"},
          files_=[("file", (f"f{n}.jpg", picture("JPEG", (1600, 1200), n), "image/jpeg"))], expect=201)
    s.req("Lia", "POST", "/api/documents", data={"category": "report", "title": f"Zeugnis {n}"},
          files_=[("file", (f"z{n}.pdf", pdf(f"Zeugnis {n}"), "application/pdf"))], expect=201)
    mail = s.select("select id from emails where subject=?", f"Offen {n}")[0]
    s.req("Anna", "POST", f"/api/inbox/{mail}/assign", {"application_id": made["id"]}, how="cookie", expect=200)
    s.test_reminder("Anna")
    s.daily_reminder()
    s.req("Anna", "PATCH", "/api/settings", {"followup_days": 7}, how="outside", expect=200)
    s.req("Anna", "GET", "/api/export", expect=200)


def crossover(stack, routes, started, folder, order, report):
    """One data folder under one backend after the other."""
    before = None
    for n, side in enumerate(order):
        s = Session(stack, routes, started, sides=(side,))
        s.step = f"crossover {' -> '.join(order)}, stop {n + 1} ({side})"
        print(f"   {s.step}", flush=True)
        checker = Compare(started)
        checker.step = s.step
        stored = None if before is None else (rows(folder), files(folder))
        stack.start(side, folder)
        time.sleep(1.0)  # its first reminder check
        if stored is not None:
            now = (rows(folder), files(folder))
            for what, a, b in zip(("rows", "files"), stored, now):
                if a != b:
                    unlike = [k for k in set(a) | set(b) if a.get(k, "absent") != b.get(k, "absent")]
                    checker.fail(f"{side}'s start", f"changed {what}: {unlike[:5]}")
            # Everything made so far, answered by the other backend; the logins are those from before
            after = s.read_all()
            for key, old in before.items():
                if key not in after:
                    checker.fail(f"{key}", "no longer asked")
                    continue
                p, g = (old, after[key]) if side == "go" else (after[key], old)
                route = s.route_of("GET", key[2])
                checker.answers(f"{key} before and after the change to {side}", p, g, route)
                checker.stats["answers compared"] += 1
        activity(s, n)
        before = s.read_all()
        if any(r.status_code >= 500 for r in before.values()):
            checker.fail("read all", "a 500")
        stack.stop(side)
        for sql in ("pragma integrity_check", "pragma foreign_key_check"):
            con = sqlite3.connect(folder / "jobs.db")
            found = con.execute(sql).fetchall()
            con.close()
            if found not in ([("ok",)], []):
                checker.fail(sql, str(found))
        report += [s, checker]


def schema(folder):
    con = sqlite3.connect(folder / "jobs.db")
    try:
        tables = [r[0] for r in con.execute("select name from sqlite_master where type='table' order by name")]
        return {t: (sorted(tuple(r[1:]) for r in con.execute(f"pragma table_info({t})")),
                    sorted(tuple(r[2:]) for r in con.execute(f"pragma foreign_key_list({t})")),
                    sorted((r[2], tuple(c[2] for c in con.execute(f"pragma index_info({r[1]})")))
                           for r in con.execute(f"pragma index_list({t})"))) for t in tables}
    finally:
        con.close()


# --- main --------------------------------------------------------------------------------------------------------------


def route_list(stack):
    spec = stack.http.get(stack.base["py"] + "/openapi.json").json()
    routes = [(method.upper(), path, re.compile(re.sub(r"\\\{\w+\\\}", "[^/]+", re.escape(path))))
              for path, methods in spec["paths"].items() for method in methods]
    # The fixed paths first, so /users/removed isn't taken for /users/{user_id}
    return sorted(routes, key=lambda r: (r[1].count("{"), r[1]))


def main():
    parser = argparse.ArgumentParser()
    for name in ("--prefix", "--network", "--tmp", "--python-image", "--go-image"):
        parser.add_argument(name, required=True)
    parser.add_argument("--only", default="session,swapped,crossover")
    a = parser.parse_args()
    only = set(a.only.split(","))
    tmp = Path(a.tmp)
    stack = Stack(a.prefix, a.network, tmp, a.python_image, a.go_image)
    started = datetime.now(timezone.utc)
    done, met, allowed, pairs = [], set(), {}, set()
    routes = []
    try:
        people(stack)
        base = tmp / "session"
        start_of_run(stack, base)
        routes = route_list(stack)
        tags = {}
        if only & {"session", "swapped"}:
            print("== session: the same requests against both, on a database Python made", flush=True)
            first = Session(stack, routes, started)
            long_session(first)
            done.append(("session", first))
            tags = first.tags
        if "swapped" in only:
            print("== swapped: each goes on with the other's database and files", flush=True)
            stack.stop_all()
            people(stack)
            stack.start("py", base / "go")
            stack.start("go", base / "py")
            swapped = Session(stack, routes, started, tags={g: p for p, g in tags.items()})
            swapped.step = "swapped: at the start"
            swapped.data("the change", stack.folder["py"], stack.folder["go"])
            swapped.step = "swapped: read all"
            swapped.read_all()
            activity(swapped, 9)
            swapped.step = "swapped: read all again"
            swapped.read_all()
            done.append(("swapped", swapped))
        stack.stop_all()
        if "crossover" in only:
            print("== crossover: one data folder, one backend after the other", flush=True)
            for order in (("py", "go", "py"), ("go", "py", "go")):
                people(stack)
                folder = tmp / f"cross-{order[0]}"
                if order[0] == "py":
                    stack.start("py", folder)
                    time.sleep(1.0)
                    stack.stop("py")
                else:  # also from a database Go made: Python must find it as its own
                    stack.start("go", folder)
                    time.sleep(1.0)
                    stack.stop("go")
                    own = Compare(started)
                    own.step = "a fresh database of Go"
                    if schema(folder) != schema(tmp / "cross-py"):
                        own.fail("schema", "a database Go made differs from one Python made")
                    done.append(("schema", own))
                con = sqlite3.connect(folder / "jobs.db")
                with con:
                    con.execute("update settings set reminder_time='23:59', last_reminder_date=?", (TODAY.isoformat(),))
                con.close()
                # Somebody has to be logged in and to have an address before the mails come
                stack.start(order[0], folder)
                setup = Session(stack, routes, started, sides=(order[0],))
                setup.req("Anna", "PATCH", "/api/me", {"email": "anna@example.ch", "wants_reminders": True},
                          expect=200)
                for who in ("Ben", "Lia"):
                    setup.req(who, "GET", "/api/me", expect=200)
                stack.stop(order[0])
                found = []
                crossover(stack, routes, started, folder, order, found)
                done += [("crossover", s) for s in found]
    finally:
        stack.stop_all()

    print("== summary")
    diffs, stats = [], {}
    for name, s in done:
        diffs += [f"{name} {d}" for d in s.diffs]
        met |= getattr(s, "met", set())
        pairs |= s.pairs422
        for key, n in s.allowed.items():
            allowed[key] = allowed.get(key, 0) + n
        for key, n in s.stats.items():
            stats[(name, key)] = stats.get((name, key), 0) + n
    for (name, key), n in sorted(stats.items()):
        print(f"  {name}: {key}: {n}")
    missed = 0
    if "session" in only:
        hit = {(m, r) for m, r, status, _ in met if 200 <= status < 300}
        every = {(m, r) for m, r, _ in routes}
        print(f"  routes met with a success by both: {len(every & hit)} of {len(every)}")
        for m, r in sorted(every - hit):
            print(f"    not met: {m} {r}")
        expected = guard_refusals(routes) + REFUSALS
        unmet = [e for e in expected
                 if not any(x[:3] == e[:3] and isinstance(x[3], str)
                            and (x[3] == e[3] or e[3].endswith(": ") and x[3].startswith(e[3])) for x in met)]
        print(f"  refusals (route, status, detail) met by both: {len(expected) - len(unmet)} of {len(expected)}")
        for e in unmet:
            print(f"    not met: {e}")
        known = {e[:3] for e in expected}
        other = sorted({(m, r, st, str(d)) for m, r, st, d in met if st >= 400 and (m, r, st) not in known})
        print(f"  other refusals both answered alike: {len(other)}")
        for o in other:
            print(f"    {o}")
        missed = len(every - hit) + len(unmet)
    print("  allowed differences used (name: how often, why):")
    for name, why in ALLOWED.items():
        print(f"    {name}: {allowed.get(name, 0)}  -- {why}")
    print(f"  422 wordings (Python -> Go), {len(pairs)}:")
    for p, g in sorted(pairs):
        print(f"    {p[:200]}\n      -> {g[:200]}")
    print(f"  {len(diffs)} difference(s)")
    for d in diffs:
        print("    " + d[:1500])
    sys.exit(3 if diffs or missed else 0)


if __name__ == "__main__":
    main()

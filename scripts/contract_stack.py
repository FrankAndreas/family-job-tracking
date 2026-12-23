"""What scripts/contract_session.py stands on: the stand-ins (the family hub, Resend, the pages behind suggested
links), the two backends' containers and the comparison of their answers, rows and files. See contract-check.sh.
From the budget's backend-go, c6e67bc.

Compared are the status, every header but Date and Server, the body (JSON by its values: 4 is not 4.0 and false is not
0; a ZIP by its entries; the dossier by its pages, their text and how they look; everything else byte for byte), and
after every request every row of every table as stored (with its type) and every path and SHA-256 in the data folder.

Two things differ by chance and are replaced by stable names, never left out: an application's random mail tag (Go's
is written as Python's everywhere it can stand) and a time made during the run (both written alike and both within the
run). Every other allowed difference is in ALLOWED, one by one, with its reason.

This file also runs as the stand-ins, in a container of the Python image (python contract_stack.py fakes <folder>).
"""

import hashlib
import io
import json
import os
import re
import shutil
import socket
import sqlite3
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import zipfile
from collections import Counter
from datetime import datetime, timedelta, timezone
from email.utils import parsedate_to_datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Names and secrets of the proof, all invented
INBOUND = "inbound-secret-invented"
RESEND_KEY = "re_invented_key"
MAIL_FROM = "Bewerbungen <bewerbungen@example.ch>"
APP_URL = "https://jobs.local.example.test"
# A network of the proof's own. The IPv6 range is unassigned global space, so both backends take it for the public
# internet (a suggested link must be public to be fetched); the network is --internal, nothing leaves it.
# (PROOF_NET: proof-setup.sh's number of it, so two proofs can run side by side)
NET = os.environ.get("PROOF_NET", "1")
FAKES6 = f"3abc:7:{NET}::10"
PAGE_HOST, PRIVATE_HOST, RESEND_HOST, HUB_HOST = "stelle.example.com", "intern.example.com", "api.resend.com", "hub"


# --- the stand-ins -----------------------------------------------------------------------------------------------------


def certificate(folder):
    """A CA of the proof's own and a certificate for the stand-ins; only the proof's containers trust it."""
    def openssl(*args):
        subprocess.run(["openssl", *args], check=True, capture_output=True, cwd=folder)

    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "3", "-subj", "/CN=proof ca",
            "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign",
            "-keyout", "ca.key", "-out", "ca.pem")
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=" + RESEND_HOST, "-keyout", "key.pem", "-out",
            "leaf.csr")
    Path(folder, "ext").write_text(
        f"subjectAltName=DNS:{RESEND_HOST},DNS:{PAGE_HOST}\nbasicConstraints=critical,CA:FALSE\n"
        "keyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\n"
        "authorityKeyIdentifier=keyid\nsubjectKeyIdentifier=hash\n")
    openssl("x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-days", "3",
            "-extfile", "ext", "-out", "leaf.pem")
    for name in ("key.pem", "leaf.pem", "ca.pem"):
        os.chmod(Path(folder, name), 0o644)


PAGES = {  # path -> (status, content type, body, headers)
    "/job": (200, "text/html; charset=utf-8",
             '<html><head><title>Titel</title><meta property="og:title" content="Lehrstelle  Informatik &amp; Zürich">'
             "</head></html>".encode()),
    "/plain": (200, "text/html", "<title>\n  Lehrstelle   KV </title>".encode()),
    "/latin1": (200, "text/html; charset=iso-8859-1", "<title>Zürcher Lehrstelle</title>".encode("latin-1")),
    "/long": (200, "text/html", ("<title>" + "Lang " * 80 + "</title>").encode()),
    "/empty": (200, "text/html", b"<title>   </title>"),
    "/nohtml": (200, "application/pdf", b"%PDF-1.4"),
    "/gone": (404, "text/html", b"<title>Nicht da</title>"),
    "/big": (200, "text/html", b"<p>" + b"x" * (2 * 1024 * 1024) + b"<title>zu spat</title>"),
}
REDIRECTS = {
    "/redirect": "/job", "/redirect-private": f"http://{PRIVATE_HOST}/job", "/loop": "/loop",
    "/redirect-port": f"http://{PAGE_HOST}:8086/job",
}


def fakes(folder):
    """The hub (the client's own fake), Resend and some web pages, controlled by /ctl/ on port 8086."""
    from family_hub_client import HubClient
    from family_hub_client.fake import FakeHub

    hub = FakeHub(HubClient(default_app_key="jobs"))
    state = {"down": False, "resend": {"status": 200}}
    mails, hits = [], []
    lock = threading.Lock()

    class Quiet(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *args):
            pass

        def send(self, status, raw, kind="application/json", more=None):
            self.send_response(status)
            headers = {"Content-Type": kind, "Content-Length": str(len(raw)), **(more or {})}
            for name, value in headers.items():
                self.send_header(name, value)
            self.end_headers()
            try:
                self.wfile.write(raw)
            except OSError:
                pass  # the reader had enough (the large page)

        def body(self):
            return self.rfile.read(int(self.headers.get("Content-Length") or 0))

    class Hub(Quiet):
        def do_GET(self):
            url = urllib.parse.urlsplit(self.path)
            q = dict(urllib.parse.parse_qsl(url.query, keep_blank_values=True))
            if url.path.startswith("/ctl/"):
                what = url.path[5:]
                if what == "add":
                    hub.add(q["name"], q["role"], access=q["access"] == "1", id=int(q["id"]))
                elif what == "access":
                    (hub.give_access if q["on"] == "1" else hub.remove_access)(q["name"])
                elif what == "role":
                    hub.set_role(q["name"], q["role"])
                elif what == "theme":
                    hub.set_theme(q["name"], q["theme"])
                elif what == "rename":
                    hub.rename(q["name"], q["to"])
                elif what == "renew":
                    hub.renewing = set(filter(None, q["names"].split(",")))
                elif what == "share":
                    hub.share_email = q["on"] == "1"
                    hub.emails = dict(p.split(":", 1) for p in q["emails"].split(",") if p)
                elif what == "down":
                    state["down"] = q["on"] == "1"
                elif what == "clear":
                    hub.people.clear(), hub.access.clear(), hub.renewing.clear()
                    hub.share_email, hub.emails, state["down"] = False, {}, False
                elif what == "resend":
                    state["resend"] = q
                elif what in ("mails", "hits"):
                    with lock:
                        found = mails if what == "mails" else hits
                        raw = json.dumps(found).encode()
                        found.clear()
                    return self.send(200, raw)
                return self.send(200, b"{}")
            if state["down"]:
                return self.send(503, b"{}")
            status, body = hub(self.path, {k.title(): v for k, v in self.headers.items()})
            self.send(status, json.dumps(body).encode())

    class Web(Quiet):
        def do_POST(self):
            body = self.body().decode()
            host = self.headers.get("Host", "")
            with lock:
                headers = {k.lower(): v for k, v in self.headers.items()}
                mails.append({"path": self.path, "headers": headers, "body": body, "from": self.client_address[0]})
            mode = state["resend"]
            if host.split(":")[0] != RESEND_HOST:
                return self.send(404, b"{}")
            if mode.get("close") == "1":
                self.close_connection = True
                return None
            status = int(mode.get("status", 200))
            if 300 <= status < 400:
                return self.send(status, b"", more={"Location": f"https://{PAGE_HOST}/job"})
            self.send(status, mode.get("body", '{"id": "invented"}').encode())

        def do_GET(self):
            path = urllib.parse.urlsplit(self.path).path
            with lock:
                hits.append({"host": self.headers.get("Host"), "path": self.path,
                             "agent": self.headers.get("User-Agent"), "accept": self.headers.get("Accept")})
            if path == "/slow":
                time.sleep(7)
                return self.send(200, b"<title>langsam</title>", "text/html")
            if path in REDIRECTS:
                return self.send(302, b"", "text/html", {"Location": REDIRECTS[path]})
            if path == "/close":  # a server that says it closes the connection after the page
                self.close_connection = True
                return self.send(200, PAGES["/plain"][2], "text/html", {"Connection": "close"})
            status, kind, body = PAGES.get(path, (404, "text/html", b""))
            self.send(status, body, kind)

    class Dual(ThreadingHTTPServer):
        address_family = socket.AF_INET6
        daemon_threads = True

        def server_bind(self):
            self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            super().server_bind()

        def handle_error(self, request, client_address):
            pass

    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(f"{folder}/leaf.pem", f"{folder}/key.pem")
    secured = Dual(("::", 443), Web)
    secured.socket = context.wrap_socket(secured.socket, server_side=True, do_handshake_on_connect=False)
    for server in (secured, Dual(("::", 80), Web)):
        threading.Thread(target=server.serve_forever, daemon=True).start()
    Dual(("::", 8086), Hub).serve_forever()


# --- the backends ------------------------------------------------------------------------------------------------------


def docker(*args, check=True, **kw):
    return subprocess.run(["docker", *args], check=check, capture_output=True, text=True, errors="replace", **kw)


def address(name):
    return docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name).stdout.strip()


class Stack:
    """The two containers, run as docker-compose.yml runs the backend. A side is "py" or "go"."""

    def __init__(self, prefix, network, tmp, python_image, go_image):
        import httpx

        self.prefix, self.network, self.tmp = prefix, network, Path(tmp)
        self.images = {"py": python_image, "go": go_image}
        self.control = f"http://{address(prefix + '-fakes')}:8086"
        self.http = httpx.Client(timeout=150, trust_env=False, limits=httpx.Limits(max_keepalive_connections=0))
        self.base, self.folder, self.started = {}, {}, {}
        self.names = {side: f"{prefix}-{side}" for side in ("py", "go")}

    def ctl(self, what, **query):
        answer = self.http.get(f"{self.control}/ctl/{what}", params=query)
        answer.raise_for_status()
        return answer.json()

    def start(self, side, folder, **settings):
        """Starts side's container on folder (its /app/data)."""
        folder = Path(folder)
        folder.mkdir(parents=True, exist_ok=True)
        env = {
            "DATABASE_URL": "sqlite:///./data/jobs.db", "DATA_DIR": "/app/data", "TZ": "Europe/Zurich",
            "HUB_URL": f"http://{HUB_HOST}:8086", "HUB_PUBLIC_URL": "https://home.local.example.test",
            "HUB_APP_KEY": "jobs", "APP_URL": APP_URL, "INBOUND_SECRET": INBOUND, "RESEND_API_KEY": RESEND_KEY,
            "MAIL_FROM": MAIL_FROM,
            # Only the proof's: the stand-ins' certificate, and the heap limit compose is to set at the switch
            "SSL_CERT_FILE": "/etc/proof-ca.pem", "GOMEMLIMIT": "64MiB", **settings,
        }
        name = self.names[side]
        docker("rm", "-f", name, check=False)
        options = [x for key, value in env.items() for x in ("-e", f"{key}={value}")]
        docker("run", "-d", "--name", name, "--network", self.network, "--user", f"{os.getuid()}:{os.getgid()}",
               "--add-host", f"{PAGE_HOST}:{FAKES6}", "-v", f"{folder}:/app/data",
               "-v", f"{self.tmp}/fakes/ca.pem:/etc/proof-ca.pem:ro", *options, self.images[side])
        self.base[side] = f"http://{address(name)}:8000"
        self.folder[side] = folder
        self.started[side] = (folder, settings)
        for _ in range(300):
            try:
                if self.http.get(self.base[side] + "/health").status_code == 200:
                    return
            except Exception:  # not listening yet
                pass
            if docker("inspect", "-f", "{{.State.Running}}", name, check=False).stdout.strip() != "true":
                break
            time.sleep(0.1)
        raise SystemExit(f"{name} does not answer:\n{self.logs(side)[-3000:]}")

    def logs(self, side):
        done = docker("logs", self.names[side], check=False)
        return done.stdout + done.stderr

    def stop(self, side):
        if side not in self.base:
            return
        docker("stop", "-t", "10", self.names[side], check=False)
        with (self.tmp / f"{side}.log").open("a") as out:
            out.write(self.logs(side))
        docker("rm", "-f", self.names[side], check=False)
        del self.base[side]

    def stop_all(self):
        for side in list(self.base):
            self.stop(side)


def copy_data(source, target):
    shutil.rmtree(target, ignore_errors=True)
    shutil.copytree(source, target)


# --- what is in a data folder ------------------------------------------------------------------------------------------


def mail_parts(data):
    """What a mail says, whatever its bytes: the headers and parts, line ends aside."""
    from email import message_from_bytes, policy

    def part(m):
        heads = [(k.lower(), " ".join(str(v).split())) for k, v in m.items()
                 if k.lower() in ("from", "to", "cc", "subject", "date", "message-id", "content-disposition")]
        payload = None if m.is_multipart() else (m.get_payload(decode=True) or b"").replace(b"\r\n", b"\n").rstrip()
        return (m.get_content_type(), heads, payload)

    return [part(m) for m in message_from_bytes(data, policy=policy.default).walk()]


def rows(folder):
    """Every table's rows as stored: a list of dicts in rowid order. The values' Python types are SQLite's."""
    con = sqlite3.connect(f"file:{folder}/jobs.db?mode=ro", uri=True, timeout=30)
    con.row_factory = sqlite3.Row
    try:
        names = [r[0] for r in con.execute("select name from sqlite_master where type='table' order by name")]
        out = {name: [dict(r) for r in con.execute(f"select * from {name} order by rowid")] for name in names}
        if con.execute("pragma foreign_key_check").fetchall():
            out["(broken links)"] = con.execute("pragma foreign_key_check").fetchall()
        return out
    finally:
        con.close()


_hashed = {}


def files(folder, change=None):
    """Every path below the data folder but the database: a folder as None, a file as its SHA-256 (after change)."""
    out = {}
    folder = Path(folder)
    for path in sorted(folder.rglob("*")):
        name = path.relative_to(folder).as_posix()
        if name == "jobs.db":
            continue
        if path.is_dir():
            out[name] = None
            continue
        stat = path.stat()
        key = (str(path), stat.st_mtime_ns, stat.st_size, stat.st_ino)
        if change is None and key in _hashed:
            out[name] = _hashed[key]
            continue
        data = path.read_bytes()
        digest = hashlib.sha256(change(data) if change else data).hexdigest()
        if change is None:
            _hashed[key] = digest
        out[name] = digest
    return out


# --- the comparison ----------------------------------------------------------------------------------------------------

# Every allowed difference, one by one: a name and why. The checks that use a name are in Compare.
ALLOWED = {
    "422 wording": "a 422 for a value of the wrong kind or shape: pydantic's own English text, type and loc differ from "
                   "Huma's (spec): each pair is in WORDINGS_422. The app's own \"Value error, ...\" texts must be "
                   "equal",
    "parse_error text": "the technical text of an unreadable mail is worded differently (spec)",
    "dossier size": "qpdf writes another PDF than pypdf, so the preview's size differs; each backend's size is checked "
                    "against the length of its own download",
    "dossier bytes": "qpdf writes another PDF than pypdf (compared by pages, text and rendering)",
    "photo page pixels": "photos aren't byte-identical to Pillow's (spec)",
    "Content-Length of a dossier or export": "another PDF writer, another ZIP container (spec)",
    "Content-Length of JSON": "Python writes JSON without spaces and with its own number formats; the values are equal",
    "export: no range or cache headers": "the export has no Accept-Ranges, ETag or Last-Modified in Go",
    "ETag": "a file's ETag is made differently; nginx and the frontend don't use it",
    "content-type of a 204": "FastAPI names application/json on an answer without a body, Go names no type",
    "chunked JSON": "Go sends a long JSON answer in chunks, without a Content-Length",
    "Connection: close": "Go closes the connection after a refusal that left the body unread (a mail without the "
                         "secret, an upload refused before it is read)",
    "attached mail's bytes": "a mail attached to a mail (message/rfc822) is stored as it arrived; Python writes it "
                             "anew, so its bytes and size differ (its headers and parts are compared)",
    "Allow": "a 405 names the methods differently (GET routes answer HEAD in Go, and one Allow lists every method)",
    "Resend unreachable": "the wording of a network reason after \"Resend nicht erreichbar: \" or \"Versand "
                          "fehlgeschlagen: \" differs",
    "Resend request bytes": "the same JSON values, written without Python's spaces and \\u escapes",
}

# The 422 wordings that differ, every one the session meets: (pydantic's entries, Huma's), each "type loc msg". A
# pair that isn't here is a difference.
WORDINGS_422 = {
    ("bool_parsing ['body', 'archived'] Input should be a valid boolean, unable to interpret input",
     "invalid ['body', 'archived'] expected boolean"),
    ("bool_parsing ['query', 'include_archived'] Input should be a valid boolean, unable to interpret input",
     "invalid ['query', 'include_archived'] invalid boolean"),
    ("date_from_datetime_parsing ['body', 'deadline'] Input should be a valid date or datetime, input is too short",
     "invalid ['body', 'deadline'] expected string to be RFC 3339 date; invalid ['body', 'deadline'] expected string "
     "to be RFC 3339 date"),
    ("datetime_from_date_parsing ['body', 'occurred_at'] Input should be a valid datetime or date, input is too short",
     "invalid ['body', 'occurred_at'] Invalid value"),
    ("enum ['body', 'channel'] Input should be 'email', 'portal', 'post', 'in_person' or 'other'",
     "invalid ['body', 'channel'] expected value to be one of \"email, portal, post, in_person, other\""),
    ("enum ['body', 'event_type'] Input should be 'sent', 'followed_up', 'reply_received', 'mail_sent', 'mail_receive"
     "d', 'call', 'interview', 'trial', 'offer', 'rejection', 'no_position', 'position_filled', 'withdrawn' or 'note'",
     "invalid ['body', 'event_type'] expected value to be one of \"sent, followed_up, reply_received, mail_sent, mail_"
     "received, call, interview, trial, offer, rejection, no_position, position_filled, withdrawn, note\""),
    ("enum ['body', 'type'] Input should be 'sent', 'followed_up', 'reply_received', 'mail_sent', 'mail_received', 'c"
     "all', 'interview', 'trial', 'offer', 'rejection', 'no_position', 'position_filled', 'withdrawn' or 'note'",
     "enum ['body', 'type'] Input should be a type of an event"),
    ("enum ['body', 'type'] Input should be 'sent', 'followed_up', 'reply_received', 'mail_sent', 'mail_received', 'c"
     "all', 'interview', 'trial', 'offer', 'rejection', 'no_position', 'position_filled', 'withdrawn' or 'note'",
     "invalid ['body', 'type'] expected value to be one of \"sent, followed_up, reply_received, mail_sent, mail_receiv"
     "ed, call, interview, trial, offer, rejection, no_position, position_filled, withdrawn, note\""),
    ("greater_than_equal ['body', 'followup_days'] Input should be greater than or equal to 1",
     "invalid ['body', 'followup_days'] expected number >= 1"),
    ("int_from_float ['body', 'followup_days'] Input should be a valid integer, got a number with a fractional part",
     "invalid ['body', 'followup_days'] expected integer"),
    ("int_parsing ['body', 'followup_days'] Input should be a valid integer, unable to parse string as an integer",
     "invalid ['body', 'followup_days'] expected integer"),
    ("int_parsing ['path', 'application_id'] Input should be a valid integer, unable to parse string as an integer",
     "invalid ['path', 'application_id'] invalid integer"),
    ("int_parsing ['path', 'user_id'] Input should be a valid integer, unable to parse string as an integer",
     "invalid ['path', 'user_id'] invalid integer"),
    ("json_invalid ['body', 1] JSON decode error",
     "json_invalid ['body'] JSON decode error"),
    ("less_than_equal ['body', 'followup_days'] Input should be less than or equal to 365",
     "invalid ['body', 'followup_days'] expected number <= 365"),
    ("literal_error ['body', 'category'] Input should be 'letter', 'cv', 'report', 'certificate' or 'other'",
     "invalid ['body', 'category'] expected value to be one of \"letter, cv, report, certificate, other\""),
    ("literal_error ['body', 'direction'] Input should be 'up' or 'down'",
     "invalid ['body', 'direction'] expected value to be one of \"up, down\""),
    ("missing ['body', 'application_id'] Field required",
     "missing ['body', 'application_id'] Field required"),
    ("missing ['body', 'company'] Field required",
     "missing ['body', 'company'] Field required"),
    ("missing ['body', 'file'] Field required",
     "missing ['body', 'file'] Field required"),
    ("missing ['body', 'occurred_at'] Field required",
     "missing ['body', 'occurred_at'] Field required"),
    ("missing ['body', 'url'] Field required",
     "missing ['body', 'url'] Field required"),
    ("string_pattern_mismatch ['body', 'reminder_time'] String should match pattern '^([01]\\d|2[0-3]):[0-5]\\d$'",
     "invalid ['body', 'reminder_time'] expected string to match pattern ^([01][0-9]|2[0-3]):[0-5][0-9]$"),
    ("string_too_long ['body', 'company'] String should have at most 200 characters",
     "invalid ['body', 'company'] expected length <= 200"),
    ("string_too_long ['body', 'contact_phone'] String should have at most 50 characters",
     "invalid ['body', 'contact_phone'] expected length <= 50"),
    ("string_too_long ['body', 'name'] String should have at most 50 characters",
     "invalid ['body', 'name'] expected length <= 50"),
    ("string_too_long ['body', 'title'] String should have at most 200 characters",
     "invalid ['body', 'title'] expected length <= 200"),
    ("string_too_long ['body', 'url'] String should have at most 500 characters",
     "invalid ['body', 'url'] expected length <= 500"),
    ("string_type ['body', 'company'] Input should be a valid string",
     "invalid ['body', 'company'] expected string; value_error ['body', 'company'] Value error, Firma fehlt"),
    ("string_type ['body', 'email'] Input should be a valid string",
     "invalid ['body', 'email'] expected string"),
    ("string_type ['body', 'notes'] Input should be a valid string",
     "invalid ['body', 'notes'] expected string"),
}

STAMP = re.compile(r"\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|\+00:00)?")  # ISO or stored
LOCAL_STAMP = re.compile(r"(?<!\d)\d\d\.\d\d\.\d{4} \d\d:\d\d(?!\d)")  # the export's readable files
SKIP_HEADERS = {"date", "server"}


class Diff(Exception):
    pass


class Compare:
    """The comparison of the two: what differs is collected, what is allowed is counted by its name."""

    def __init__(self, started):
        self.started = started  # the run's start: a time after it was made by the run itself
        self.tags = {}  # Python's mail tag -> Go's
        self.rewritten = set()  # attached mails Python wrote anew: their paths below files/
        self.diffs = []
        self.seen = set()
        self.allowed = Counter()
        self.pairs422 = set()
        self.stats = Counter()
        self.step = ""

    def fail(self, what, detail):
        text = f"[{self.step}] {what}: {detail}"
        step = "" if what.startswith("rows and files") else self.step
        key = re.sub(r"\d+", "0", f"{step}{detail}")[:200]
        if key in self.seen:
            self.stats["differences seen again"] += 1
            return
        self.seen.add(key)
        self.diffs.append(text)
        print("DIFF", text[:900], flush=True)

    def allow(self, name):
        assert name in ALLOWED, name
        self.allowed[name] += 1

    # -- stable names

    def tag(self, py, go):
        """A pair of mail tags, bound where an application is first seen."""
        if not (re.fullmatch(r"[a-hj-km-np-z2-9]{4}", py) and re.fullmatch(r"[a-hj-km-np-z2-9]{4}", go)):
            raise Diff(f"mail tag: {py!r} / {go!r}")
        if self.tags.get(py, go) != go or (go in self.tags.values() and self.tags.get(py) != go):
            raise Diff(f"mail tag: {py!r} / {go!r}, bound {self.tags}")
        self.tags[py] = go

    @staticmethod
    def retag(data, pairs):
        """The +tag of an address (str or bytes) written as the other backend's, in the case it was written."""
        for old, new in pairs:
            pattern = r"\+" + old

            def put(found, new=new):
                text = found[0]
                raw = isinstance(text, bytes)
                word = text.decode() if raw else text
                out = "+" + (new.upper() if word[1:].isupper() else new)
                return out.encode() if raw else out

            data = re.sub(pattern.encode() if isinstance(data, bytes) else pattern, put, data, flags=re.I)
        return data

    def to_go(self, data):
        return self.retag(data, list(self.tags.items()))

    def to_py(self, data):
        return self.retag(data, [(go, py) for py, go in self.tags.items()])

    def made_now(self, p, g):
        """Whether two different times are each backend's own "now": written alike and both within the run."""
        if re.sub(r"\d", "0", p) != re.sub(r"\d", "0", g):
            return False
        found = []
        for text in (p, g):
            try:
                if "." in text[:6]:
                    made = datetime.strptime(text, "%d.%m.%Y %H:%M").astimezone()
                else:
                    made = datetime.fromisoformat(text)
                    made = made if made.tzinfo else made.replace(tzinfo=timezone.utc)
            except ValueError:
                return False
            found.append(made)
        low = self.started - timedelta(seconds=61)
        high = datetime.now(timezone.utc) + timedelta(seconds=5)
        return all(low <= made <= high for made in found)

    def text(self, p, g, where):
        g = self.to_py(g)
        if p == g:
            return
        for pattern in (STAMP, LOCAL_STAMP):
            a, b = pattern.findall(p), pattern.findall(g)
            if a and pattern.sub("#", p) == pattern.sub("#", g) and all(x == y or self.made_now(x, y)
                                                                         for x, y in zip(a, b)):
                return
        raise Diff(f"{where}: {p!r:.300} / {g!r:.300}")

    # -- values

    def value(self, p, g, where="body"):
        if type(p) is not type(g):
            raise Diff(f"{where}: {p!r:.300} ({type(p).__name__}) / {g!r:.300} ({type(g).__name__})")
        if isinstance(p, dict):
            if set(p) != set(g):
                raise Diff(f"{where}: keys only Python {set(p) - set(g)}, only Go {set(g) - set(p)}")
            for key in p:
                here = f"{where}.{key}"
                if key == "size" and p.get("content_type") == "message/rfc822" and p[key] != g[key]:
                    self.allow("attached mail's bytes")
                    continue
                if key == "mail_tag" and p[key] != g[key]:
                    self.tag(p[key], g[key])
                    continue
                if (key == "parse_error" or (key == "last_error" and ".inbound." in here)) and p[key] != g[key]:
                    if p[key] and g[key]:
                        self.allow("parse_error text")
                        continue
                if key == "last_error" and ".reminders." in here and p[key] != g[key] and self.unreachable(p[key], g[key]):
                    continue
                if key == "mail_address" and p[key] and g[key] and p[key] != g[key]:
                    a, b = (re.search(r"\+(\w{4})@", x) for x in (p[key], g[key]))
                    if a and b:
                        self.tag(a[1], b[1])
                self.value(p[key], g[key], here)
        elif isinstance(p, list):
            if len(p) != len(g):
                raise Diff(f"{where}: {len(p)} / {len(g)} entries: {p!r:.300} / {g!r:.300}")
            for i, (x, y) in enumerate(zip(p, g)):
                self.value(x, y, f"{where}[{i}]")
        elif isinstance(p, str):
            self.text(p, g, where)
        elif p != g:
            raise Diff(f"{where}: {p!r} / {g!r}")

    def unreachable(self, p, g):
        for start in ("Versand fehlgeschlagen: Resend nicht erreichbar: ", "Resend nicht erreichbar: "):
            if p and g and p.startswith(start) and g.startswith(start):
                self.allow("Resend unreachable")
                return True
        # Python stores the bare text of an error that isn't a URLError; Go words every network failure alike
        if p and g and g.startswith(("Resend nicht erreichbar: ", "Versand fehlgeschlagen: Resend nicht erreichbar: ")):
            if not p.startswith(("Resend ", "Versand fehlgeschlagen: Resend ")):
                self.allow("Resend unreachable")
                return True
        return False

    # -- answers

    def answers(self, label, p, g, route=""):
        """Two answers (httpx responses). True when they are alike."""
        before = len(self.diffs) + self.stats["differences seen again"]
        try:
            if p.status_code != g.status_code:
                raise Diff(f"status {p.status_code} {p.text[:300]!r} / {g.status_code} {g.text[:300]!r}")
            self.headers(p, g, route)
            kind = p.headers.get("content-type", "").split(";")[0]
            if p.status_code == 422 and isinstance(p.json().get("detail"), list):
                self.unprocessable(p.json(), g.json())
            elif kind == "application/json" and p.content and g.content:
                body, other = p.json(), g.json()
                if route == "/api/documents/dossier" and p.status_code == 200 and body.get("size") != other.get("size"):
                    if not (body["size"] and other["size"]):
                        raise Diff(f"dossier size {body['size']} / {other['size']}")
                    self.allow("dossier size")
                    other = {**other, "size": body["size"]}
                if (p.status_code == 502 and body != other
                        and self.unreachable(body.get("detail"), other.get("detail"))):
                    return True
                self.value(body, other)
            elif kind == "application/zip" and route == "/api/export":
                self.zips(p.content, g.content)
            elif route == "/api/documents/dossier.pdf" and p.status_code == 200:
                self.pdfs(p.content, g.content)
            elif (route == "/api/attachments/{attachment_id}" and kind == "message/rfc822"
                    and self.to_py(g.content) != p.content):
                if mail_parts(p.content) != mail_parts(self.to_py(g.content)):
                    raise Diff(f"attached mail says something else: {p.content[:200]!r} / {g.content[:200]!r}")
                self.allow("attached mail's bytes")
            elif self.to_py(g.content) != p.content:
                raise Diff(f"body: {len(p.content)} bytes {p.content[:100]!r} / {len(g.content)} {g.content[:100]!r}")
        except Diff as error:
            self.fail(label, str(error))
        except (ValueError, KeyError, AttributeError) as error:
            self.fail(label, f"unreadable answer: {type(error).__name__} {error} {p.text[:200]!r} / {g.text[:200]!r}")
        return before == len(self.diffs) + self.stats["differences seen again"]

    def headers(self, p, g, route):
        kind = p.headers.get("content-type", "").split(";")[0]
        for name in sorted((set(p.headers) | set(g.headers)) - SKIP_HEADERS):
            a, b = p.headers.get(name), g.headers.get(name)
            if a == b:
                continue
            if name == "last-modified" and a and b and self.made_now(*(parsedate_to_datetime(x).isoformat()
                                                                       for x in (a, b))):
                continue  # each backend wrote its file then: a time of the run
            if name == "content-type" and p.status_code == 204 and b is None:
                self.allow("content-type of a 204")
            elif name == "content-length" and kind == "application/json":
                self.allow("chunked JSON" if b is None else "Content-Length of JSON")
            elif name == "transfer-encoding" and kind == "application/json" and b == "chunked":
                self.allow("chunked JSON")
            elif name == "connection" and b == "close" and p.status_code >= 400:
                self.allow("Connection: close")
            elif name == "content-length" and route in ("/api/documents/dossier.pdf", "/api/export"):
                self.allow("Content-Length of a dossier or export")
            elif (name in ("content-length", "content-range") and kind == "message/rfc822"
                    and route == "/api/attachments/{attachment_id}" and a and b):
                self.allow("attached mail's bytes")
            elif name in ("accept-ranges", "etag", "last-modified") and route == "/api/export" and b is None:
                self.allow("export: no range or cache headers")
            elif name == "etag" and a and b and "content-disposition" in p.headers:
                self.allow("ETag")
            elif name == "allow" and p.status_code == 405 and a and b:
                self.allow("Allow")
            elif a is not None and b is not None:
                self.text(a, b, f"header {name}")
            else:
                raise Diff(f"header {name}: {a!r} / {b!r}")

    def unprocessable(self, p, g):
        a, b = p["detail"], g.get("detail")
        if set(g) != set(p) or not isinstance(b, list) or not b or not all(isinstance(x.get("msg"), str) for x in b):
            raise Diff(f"422 detail: {p} / {g}")
        own = [x["msg"] for x in a if x["msg"].startswith("Value error, ")]
        if own:
            # The page shows the first one
            if a[0]["msg"] != b[0]["msg"] or own != [x["msg"] for x in b if x["msg"].startswith("Value error, ")]:
                raise Diff(f"422 of the app's own rule: {[x['msg'] for x in a]} / {[x['msg'] for x in b]}")
            return
        pair = ("; ".join(f"{x['type']} {x['loc']} {x['msg']}" for x in a),
                "; ".join(f"{x.get('type')} {x.get('loc')} {x['msg']}" for x in b))
        if pair[0] != pair[1]:
            if pair not in WORDINGS_422:
                raise Diff(f"422 wording not in WORDINGS_422: {pair}")
            self.allow("422 wording")
            self.pairs422.add(pair)

    def zips(self, p, g):
        a, b = zipfile.ZipFile(io.BytesIO(p)), zipfile.ZipFile(io.BytesIO(g))
        if a.namelist() != b.namelist():
            raise Diff(f"ZIP names: only Python {sorted(set(a.namelist()) - set(b.namelist()))}, only Go "
                       f"{sorted(set(b.namelist()) - set(a.namelist()))}, or another order: {a.namelist()[:6]} / "
                       f"{b.namelist()[:6]}")
        for name in a.namelist():
            raw, other = a.read(name), self.to_py(b.read(name))
            self.stats["export entries compared"] += 1
            if name == "applications.csv":  # the tag is a cell of its own there
                for py, go in self.tags.items():
                    other = other.replace(f";{go};".encode(), f";{py};".encode())
            if name.removeprefix("files/") in self.rewritten and raw != other:
                if mail_parts(raw) != mail_parts(other):
                    raise Diff(f"ZIP {name}: the attached mail says something else")
                self.allow("attached mail's bytes")
                continue
            if name == "attachments.csv" and raw != other:
                other = self.csv_cells(raw, other, "size", lambda row: row["content_type"] == "message/rfc822",
                                       "attached mail's bytes")
            if name == "emails.csv" and raw != other:
                other = self.csv_cells(raw, other, "parse_error", lambda row: True, "parse_error text")
            if raw == other:
                continue
            x, y = (t.decode("utf-8", "surrogateescape").split("\n") for t in (raw, other))
            if len(x) != len(y):
                raise Diff(f"ZIP {name}: {len(x)} / {len(y)} lines")
            for i, (m, n) in enumerate(zip(x, y)):
                if m != n:
                    self.text(m, n, f"ZIP {name} line {i}")

    def csv_cells(self, raw, other, column, where, name):
        """Go's CSV with the cells of an allowed difference written as Python's."""
        import csv

        def read(data):
            return list(csv.reader(io.StringIO(data.decode("utf-8"), newline=""), delimiter=";"))

        def write(table):
            out = io.StringIO()
            csv.writer(out, delimiter=";").writerows(table)
            return out.getvalue().encode()

        x, y = read(raw), read(other)
        if len(x) != len(y) or x[0] != y[0] or write(x) != raw:
            return other
        at = x[0].index(column)
        for a, b in zip(x[1:], y[1:]):
            if a[at] != b[at] and a[at] and b[at] and where(dict(zip(x[0], a))):
                b[at] = a[at]
                self.allow(name)
        return write(y)

    def pdfs(self, p, g):
        """The dossier: page by page the size, the text and how it looks."""
        from PIL import Image, ImageChops, ImageStat
        from pypdf import PdfReader

        if p != g:
            self.allow("dossier bytes")
        a, b = PdfReader(io.BytesIO(p)), PdfReader(io.BytesIO(g))
        if len(a.pages) != len(b.pages):
            raise Diff(f"dossier: {len(a.pages)} / {len(b.pages)} pages")
        with tempfile.TemporaryDirectory() as folder:
            shown = []
            for side, data in (("p", p), ("g", g)):
                Path(folder, side + ".pdf").write_bytes(data)
                subprocess.run(["pdftoppm", "-r", "50", "-png", f"{folder}/{side}.pdf", f"{folder}/{side}"],
                               check=True, capture_output=True)
                shown.append(sorted(Path(folder).glob(side + "-*.png")))
            for i, (x, y) in enumerate(zip(a.pages, b.pages)):
                sizes = [(round(float(s.mediabox.width)), round(float(s.mediabox.height)), s.rotation) for s in (x, y)]
                if sizes[0] != sizes[1]:
                    raise Diff(f"dossier page {i + 1}: size and turn {sizes[0]} / {sizes[1]}")
                texts = [s.extract_text().strip() for s in (x, y)]
                if texts[0] != texts[1]:
                    raise Diff(f"dossier page {i + 1}: text {texts[0][:100]!r} / {texts[1][:100]!r}")
                m, n = (Image.open(s[i]).convert("RGB") for s in shown)
                if m.size != n.size:
                    raise Diff(f"dossier page {i + 1}: rendered {m.size} / {n.size}")
                mean = max(ImageStat.Stat(ImageChops.difference(m, n)).mean)
                if mean > 4:
                    raise Diff(f"dossier page {i + 1} looks different (mean difference {mean:.1f} of 255)")
                if mean > 0:
                    self.allow("photo page pixels")
                self.stats["dossier pages compared"] += 1

    # -- the data folders

    def data(self, label, folder_p, folder_g):
        """Every row of every table and every path and file of the two data folders."""
        try:
            p, g = rows(folder_p), rows(folder_g)
            if list(p) != list(g):
                raise Diff(f"tables {list(p)} / {list(g)}")
            for table in p:
                if len(p[table]) != len(g[table]):
                    raise Diff(f"table {table}: {len(p[table])} / {len(g[table])} rows\n  {p[table][-2:]}\n  "
                               f"{g[table][-2:]}")
                for x, y in zip(p[table], g[table]):
                    if set(x) != set(y):
                        raise Diff(f"table {table}: columns {set(x) ^ set(y)}")
                    for key in x:
                        a, b = x[key], y[key]
                        where = f"row {table}.{key} (id {x.get('id')})"
                        if type(a) is not type(b):
                            raise Diff(f"{where}: {a!r:.200} ({type(a).__name__}) / {b!r:.200} ({type(b).__name__})")
                        if a == b:
                            continue
                        if (table, key) == ("attachments", "size") and x["content_type"] == "message/rfc822":
                            self.rewritten.add(x["path"])
                            self.allow("attached mail's bytes")
                        elif (table, key) == ("applications", "mail_tag"):
                            self.tag(a, b)
                        elif (table, key) in (("emails", "parse_error"), ("settings", "last_inbound_error")) and a and b:
                            self.allow("parse_error text")
                        elif (table, key) == ("settings", "last_reminder_error") and self.unreachable(a, b):
                            pass
                        elif isinstance(a, str):
                            self.text(a, b, where)
                        else:
                            raise Diff(f"{where}: {a!r} / {b!r}")
                self.stats["rows compared"] += len(p[table])
            a = files(folder_p)
            b = files(folder_g)
            if set(a) != set(b):
                raise Diff(f"paths only Python {sorted(set(a) - set(b))}, only Go {sorted(set(b) - set(a))}")
            unlike = [name for name in a if a[name] != b[name]]
            if unlike:
                # A mail with a +tag holds its own backend's tag
                b = files(folder_g, self.to_py)
                unlike = [name for name in unlike if a[name] != b[name]]
            for name in list(unlike):
                if name.removeprefix("files/") in self.rewritten:
                    if mail_parts((Path(folder_p) / name).read_bytes()) == mail_parts(self.to_py(
                            (Path(folder_g) / name).read_bytes())):
                        unlike.remove(name)
                        self.allow("attached mail's bytes")
            if unlike:
                raise Diff(f"files differ: {unlike[:5]}")
            self.stats["files compared"] += sum(1 for v in a.values() if v)
            self.stats["data folders compared"] += 1
        except Diff as error:
            self.fail("rows and files after " + label, str(error))


if __name__ == "__main__":
    if sys.argv[1:2] == ["fakes"]:
        fakes(sys.argv[2])
    elif sys.argv[1:2] == ["certificate"]:
        certificate(sys.argv[2])
    else:
        sys.exit("usage: contract_stack.py fakes|certificate <folder>")

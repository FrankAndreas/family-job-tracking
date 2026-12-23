#!/usr/bin/env python3
# From the budget's backend-go, c6e67bc.
"""Tables of what the Python backend answers, for the Go backend's tests to compare with (backend-go/internal/*/testdata),
and the schema an empty database gets (backend-go/internal/db/create.sql).

    venv/bin/python scripts/python-values.py             all tables
    venv/bin/python scripts/python-values.py --list      their names
    venv/bin/python scripts/python-values.py NAME ...    only these

Invented values only, and the same ones on every run (each table seeds its own random numbers).
"""

import base64
import encodings.aliases
import ipaddress
import json
import os
import random
import sqlite3
import sys
import tempfile
import unicodedata
from datetime import date, datetime, timedelta
from pathlib import Path
from urllib.parse import urljoin

ROOT = Path(__file__).resolve().parents[1]
INTERNAL = ROOT / "backend-go" / "internal"

# Before anything of the app is imported: it must never see a real database or files folder
_scratch = tempfile.TemporaryDirectory(prefix="python-values-")
os.environ["DATABASE_URL"] = f"sqlite:///{_scratch.name}/values.db"
os.environ["DATA_DIR"] = _scratch.name
os.environ["TZ"] = "Europe/Zurich"
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "backend"))

from app import (  # noqa: E402
    export, files, inbound, integrations, models, pagetitle, reminders, suggestions, timeutil, upgrade,
)
from sqlalchemy import create_engine  # noqa: E402
from starlette.responses import FileResponse  # noqa: E402

TABLES = {}


def table(path):
    """Registers a function as the maker of internal/<path>: it returns {section: [case, ...]}."""

    def register(make):
        TABLES[make.__name__] = (path, make)
        return make

    return register


def write(name):
    path, make = TABLES[name]
    sections = []
    for section, cases in make().items():
        lines = ",\n".join("    " + json.dumps(case, allow_nan=False) for case in cases)
        sections.append(f"  {json.dumps(section)}: [\n{lines}\n  ]")
    target = INTERNAL / path
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text("{\n" + ",\n".join(sections) + "\n}\n", encoding="utf-8")


def statements(path):
    """The statements a database was made with, as SQLite keeps them, without the space at the lines' ends."""
    with sqlite3.connect(path) as conn:
        found = conn.execute(
            "SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY rowid"
        )
        return ["\n".join(line.rstrip() for line in sql.split("\n")) for (sql,) in found]


@table("db/testdata/schema.json")
def schema():
    """An empty database's schema (also written to create.sql), and one that upgrade.py has brought up to date: the
    users table of the PIN days (tests/test_hub_login.py::test_upgrade_of_an_old_database), the rest of today's."""
    fresh = Path(_scratch.name) / "fresh.db"
    models.Base.metadata.create_all(create_engine(f"sqlite:///{fresh}"))
    (INTERNAL / "db" / "create.sql").write_text(
        "-- What SQLAlchemy's create_all gives an empty database (scripts/python-values.py writes this file)\n"
        + "".join(f"{sql};\n" for sql in statements(fresh)),
        encoding="utf-8",
    )
    old = Path(_scratch.name) / "old.db"
    engine = create_engine(f"sqlite:///{old}")
    models.Base.metadata.create_all(engine)
    with sqlite3.connect(old) as conn:
        conn.execute("DROP TABLE users")
        conn.execute(
            "CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(50) NOT NULL UNIQUE,"
            " pin_hash VARCHAR NOT NULL, is_admin BOOLEAN NOT NULL, email VARCHAR(200),"
            " wants_reminders BOOLEAN NOT NULL, failed_logins INTEGER NOT NULL, locked_until DATETIME,"
            " created_at DATETIME NOT NULL)"
        )
    upgrade.upgrade(engine)
    return {"fresh": statements(fresh), "upgraded": statements(old)}


@table("localtime/testdata/times.json")
def local_time():
    """timeutil around both clock changes of 2026 in Europe/Zurich: wall times to UTC (to_utc), and stored times to
    their local day and the API's text (local_date, iso)."""
    walls, instants = [], []
    for day in (datetime(2026, 3, 29), datetime(2026, 10, 25)):
        walls += [day + timedelta(minutes=15 * n) for n in range(-4, 24)]
        walls += [day.replace(hour=h, minute=59, second=59, microsecond=999999) for h in (1, 2)]
        walls += [day.replace(hour=2, microsecond=1)]
        # Around the changes, and around the local midnight before and after them
        instants += [day + timedelta(minutes=15 * n) for n in range(-12, 20)]
        for edge in (day - timedelta(hours=2), day - timedelta(hours=1), day + timedelta(hours=22), day + timedelta(hours=23)):
            instants += [edge - timedelta(microseconds=1), edge, edge + timedelta(microseconds=400)]
    walls += [datetime(2026, 7, 1, 10, 0), datetime(2026, 1, 1), datetime(2026, 12, 31, 23, 59, 59, 123456)]
    instants += [datetime(2026, 12, 20, 7, 5, 3, 400), datetime(2026, 12, 31, 23, 0), datetime(2026, 7, 1, 8, 0)]
    return {
        "to_utc": [{"wall": w.isoformat(), "utc": timeutil.to_utc(w).isoformat()} for w in walls],
        "stored": [
            {"utc": v.isoformat(), "day": timeutil.local_date(v).isoformat(), "iso": timeutil.iso(v)} for v in instants
        ],
    }


def code_points():
    return (chr(n) for n in range(sys.maxunicode + 1) if not 0xD800 <= n <= 0xDFFF)


def unassigned():
    """[first, last] of the code points this Python's Unicode version has no character for."""
    ranges = []
    for c in code_points():
        if unicodedata.category(c) == "Cn":
            if ranges and ranges[-1][1] == ord(c) - 1:
                ranges[-1][1] = ord(c)
            else:
                ranges.append([ord(c), ord(c)])
    return ranges


@table("pytext/testdata/casefold.json")
def casefold():
    """Every code point that str.casefold() or str.lower() changes or str.strip() takes away."""
    texts = ["Straße", "STRASSE", "İstanbul", "ẞ", "  Müller  ", "ÄPFEL und Öl", "ﬁn", "ΟΔΟΣ ΟΔΟΣ.", "ǅ", "Ꭰꭰ", "ſ"]
    texts += ["\u001c x \u001f", "\u00a0Zoë\u3000", "\u200bx\u200b", "Å\u212b", "K\u212a"]
    return {
        "texts": [{"in": t, "casefold": t.casefold(), "strip": t.strip()} for t in texts],
        "folds": [[ord(c), c.casefold()] for c in code_points() if c.casefold() != c],
        "lowers": [[ord(c), c.lower()] for c in code_points() if c.lower() != c],
        "lowered": [{"in": t, "lower": t.lower()} for t in [*texts, "ΟΔΟΣ Σ ΑΣ'Α ΑΣ.", "İİ I\u0307"]],
        "spaces": [ord(c) for c in code_points() if not c.strip()],
        "unassigned": unassigned(),
    }


@table("pytext/testdata/iso.json")
def iso_values():
    """datetime.fromisoformat of invented and mangled texts."""
    rng = random.Random(1112)
    fixed = [
        "2026-09-01", "20260901", "2026-9-1", "2026-09-01T12", "2026-09-01T12:30", "2026-09-01T1230", "2026-09-01 12:30:45",
        "2026-09-01T12:30:45.1", "2026-09-01T12:30:45,123456789", "2026-09-01T12:30:45.123+02:00", "2026-09-01T12:30Z",
        "2026-09-01T12:30z", "2026-09-01T", "2026-09-01x", "2026-09-01x12", "2026-09-01ü12:00", "2026-09-01T24:00",
        "2026-09-01T24:00:01", "2026-12-31T24:00", "9999-12-31T24:00", "2026-W36", "2026-W36-2", "2026W362", "2026-W53-1",
        "2025-W53-1", "2026-W00-1", "2026-W36-8", "2026-09-01T12:00+24:00", "2026-09-01T12:00+23:59",
        "2026-09-01T12:00-00:00:00.000001", "2026-09-01T12:00+0200", "2026-09-01T12:00+02", "2026-09-01T12:00 +02:00",
        "0001-01-01T00:00+01:00", "0000-01-01", "2026-02-29", "2028-02-29", "2026-09-01T12:00:00+02:00:30",
        "2026-09-01T12.5", "2026-09-01T12:30:45.", "2026-09-01T12:3045", "2026-09-01T1230:45", "２０２６-09-01",
    ]
    alphabet = "0123456789012345-:T .,+ZW x"
    for _ in range(1500):
        base = list(rng.choice(fixed))
        for _ in range(rng.randrange(1, 4)):
            at = rng.randrange(len(base) + 1)
            kind = rng.randrange(3)
            if kind == 0:
                base.insert(at, rng.choice(alphabet))
            elif base and at < len(base):
                if kind == 1:
                    del base[at]
                else:
                    base[at] = rng.choice(alphabet)
        fixed.append("".join(base))
    iso = []
    for text in fixed:
        try:
            value = datetime.fromisoformat(text)
        except ValueError:
            iso.append({"text": text, "ok": False})
            continue
        offset = value.utcoffset()
        iso.append(
            {
                "text": text,
                "ok": True,
                "wall": value.replace(tzinfo=None).isoformat(),
                "offset": None if offset is None else offset // timedelta(microseconds=1),
            }
        )
    return {"iso": iso}


def invented_names():
    """File and company names: umlauts, accents, other scripts, dots, slashes, long ones, emoji."""
    return [
        "Lebenslauf.pdf", "Lebenslauf Müller (final).PDF", "Müller & Söhne AG", "Straße Zürich", "ÄÖÜ äöü ß.PDF",
        "Mu\u0308ller.pdf", "Café Crème Brûlée.jpeg", "Åse Ørsted Łukasz Đorđe.docx", "Zoë naïve façade.txt", "!!!", "",
        "   ", ".", "..", "...", ".bashrc", "..pdf", "a.", "a..b", "archiv.tar.gz", "name.TAR.GZ", "../../etc/passwd",
        "/etc/passwd", "ordner/", "ordner/datei.pdf", "C:\\Temp\\brief.pdf", "a\\b.pdf", "株式会社", "株式会社.pdf", "datei.株式会社",
        "Приветмир.pdf", "Ελληνικά.pdf", "🎓 Zeugnis 🎉.pdf", "😀.😀", "ﬁnale ﬂug.pdf", "①②③ ½.pdf", "Ｆｕｌｌｗｉｄｔｈ.ＰＤＦ",
        "x\u00a0y\u2003z.pdf", "tab\there.pdf", "line\r\nbreak.pdf", 'quote"d.pdf', "semi;colon.pdf", "per%cent.pdf",
        "under_score_name.pdf", "- leading and trailing -.pdf", "a" * 200, "a" * 200 + ".pdf", "Sehr " * 30,
        "ä" * 100 + ".pdf", "a" * 39 + " b", "a" * 79 + " b.pdf", "x." + "y" * 30, "x.P-D_F!", "x.İ", "İstanbul.pdf",
        "Migros Genossenschaft", "_posteingang", "_unterlagen", "bewerbung 2026.10.01", "ẞ GROSS.pdf", "Œuvre æ ø.pdf",
        "trailing dot.pdf.", "nul\x00l.pdf", "~tilde.~pdf",
    ]


@table("files/testdata/names.json")
def names():
    """files.slugify (as the company's folder, and as a kept-case name) and files.safe_filename."""
    return {
        "names": [
            {
                "name": n,
                "company": files.company_slug(n),
                "kept": files.slugify(n, lower=False, max_len=80, fallback="datei"),
                "stem": files.safe_filename(n)[0],
                "ext": files.safe_filename(n)[1],
            }
            for n in invented_names()
        ]
    }


@table("api/testdata/disposition.json")
def disposition():
    """The Content-Disposition and Content-Type of Starlette's FileResponse."""
    download = [
        "Lebenslauf.pdf", "Müller \"neu\".pdf", "a b.pdf", "datei", "ä.pdf", "x\r\nX-Bad: 1.pdf", 'q"uote.pdf', "a'b.pdf",
        "semi;colon.pdf", "per%cent.pdf", "a+b&c=d.pdf", "slash/inside.pdf", "tilde~_.-.pdf", "🎓.pdf", "株式会社.pdf", "(1).pdf",
        "a,b.pdf", "#?.pdf", "back\\slash.pdf", "Zeugnis_2026-07-01.PDF",
    ]
    types = [
        "application/pdf", "text/plain", "text/html; charset=latin-1", "TEXT/plain", "application/octet-stream",
        "text/csv; CHARSET=utf-8", "message/rfc822",
    ]
    return {
        "names": [
            {"name": n, "header": FileResponse("x", filename=n).headers["content-disposition"]} for n in download
        ],
        "types": [{"type": t, "header": FileResponse("x", media_type=t).headers["content-type"]} for t in types],
    }


def invented_links():
    """Links as people type them: ports, www., utm_, percent signs, "+", ";", IPv6, user@host, free text."""
    return [
        "https://www.Yousty.ch/de-CH/lehrstellen/123/", "HTTPS://jobs.ch/a?b=2&a=1#top",
        "https://jobs.ch/a?utm_source=x&id=7&fbclid=y&gclid=z", "  https://jobs.ch/a  ", "Inserat auf Papier",
        "https://jobs.ch:443/a", "http://jobs.ch:80/a", "https://jobs.ch:8443/a", "https://jobs.ch:0/a",
        "https://jobs.ch:00443/a", "https://jobs.ch:abc/a", "https://jobs.ch:65536/a", "https://jobs.ch:/a",
        "https://jobs.ch:-1/a", "https://jobs.ch:\u0664/a", "https://www.www.jobs.ch/", "https://WWW.Jobs.CH",
        "https://jobs.ch/a?UTM_Source=x&FBCLID=1&GClid=2&utm=3&xutm_a=4", "https://jobs.ch/a?q=%C3%BC&r=\u00fc",
        "https://jobs.ch/a?q=a+b&r=a%20b&s=a%2Bb", "https://jobs.ch/a?b=&a&=c&&d=1=2", "https://jobs.ch/a?x=1;y=2",
        "https://jobs.ch/a?p=%&q=%zz&r=%1&s=%C3", "https://jobs.ch/a?p=%ff%fe&q=%e2%82&r=%f0%9f%98", "https://jobs.ch/a?z=2&z=10&Z=1&a=b",
        "https://jobs.ch/%C3%BC/", "https://jobs.ch/\u00fc//", "https://jobs.ch/a;p?x=1", "https://jobs.ch//a//",
        "https://jobs.ch/a b?c=d e", "https://jobs.ch/a?", "https://jobs.ch/a#", "https://jobs.ch?x=1", "https://jobs.ch#a?b",
        "https://[2001:DB8::1]/a", "https://[2001:db8::1]:8080/a", "https://[fe80::1%25ETH0]/", "https://user:PW@Jobs.ch/a",
        "https://a@b@jobs.ch/a", "https://@jobs.ch/a", "https://jobs.ch@/a", "https://:80/a", "https:///nohost",
        "https://", "https://M\u00dcLLER.ch/Stellen", "https://\u0130.ch/", "https://\u039f\u0394\u039f\u03a3.gr/", "https://jo\tbs.c\nh/a\r",
        "\x01\x1f https://jobs.ch/a \x01", "\u00a0https://jobs.ch/a\u00a0", "https:\\\\jobs.ch\\a", "https:/jobs.ch/a", "jobs.ch/a",
        "//jobs.ch/a", "www.jobs.ch/a", "mailto:hr@jobs.ch", "1https://jobs.ch/a", "ht tp://jobs.ch/a", "ftp://jobs.ch/a", "",
        "   ", "Siehe   Zettel\u2003auf\u001cdem Tisch", "https://xn--mller-kva.ch/a", "https://jobs.ch./a",
        # Python raises on these (a 500 there)
        "https://[abc", "https://abc]/", "https://[1.2.3.4]/", "https://[jobs.ch]/", "https://a[::1]/", "https://[::1]a/",
        "https://jobs\u2100.ch/", "https://jobs.ch\uff1a80/", "https://[v1.x]/", "https://[vg.x]/", "//[",
    ]


@table("suggestions/testdata/links.json")
def links():
    """suggestions.normalize_url, label, extract_links and clean_subject."""

    def attempt(make):
        try:
            return {"out": make()}
        except ValueError:
            return {"raises": True}

    texts = [
        "Schau mal: https://yousty.ch/a. Und (https://jobs.ch/b?x=1), nochmals https://yousty.ch/a", "", "Keine Links hier",
        "HTTP://A.CH/x HTTPS://b.ch", "<https://a.ch/x>", '"https://a.ch/x" \'https://b.ch\'', "[https://a.ch/x](https://b.ch/y)",
        "https://a.ch/x...!?;:,", "https://a.ch/x\u00a0https://b.ch\u2003c https://c.ch\u001cd", "https:// http://. https://.,",
        "http://a.ch/http://b.ch", "xhttps://a.ch/{y}|z^`", "https://a.ch/a_(b)", "http\u017f://a.ch/x htTps://b.ch",
        "https://a.ch/\u00fc?q=1&r=2#f\nhttps://a.ch/\u00fc?q=1&r=2#f", "https://a.ch/x\u200by\x0bz https://a.ch/x\x85w",
    ]
    subjects = [
        "Fwd: Lehrstelle Informatiker", "WG: Fw: FWD:  Koch", "Koch", "  wg :  Koch  ", "fw:fw:fw:Koch", "Fwd Koch",
        "Re: Fwd: Koch", "AW: Koch", "\u00a0Fwd\u00a0:\u00a0Koch\u001c", "Fwd:", "", "Koch WG: Zimmer", "fwdd: x", "WG:\nFW:\tx ",
    ]
    return {
        "normalize": [{"in": u, **attempt(lambda: suggestions.normalize_url(u))} for u in invented_links()],
        "label": [
            {"url": u, **attempt(lambda: suggestions.label(models.Suggestion(url=u, company="", position="")))}
            for u in invented_links()
        ],
        "extract": [{"in": t, "out": suggestions.extract_links(t)} for t in texts],
        "subjects": [{"in": t, "out": suggestions.clean_subject(t)} for t in subjects],
    }


@table("pagetitle/testdata/addresses.json")
def addresses():
    """pagetitle._is_public: both ends of every special range, and the addresses next to them."""
    nets = [
        "0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
        "192.0.0.9/32", "192.0.0.10/32", "192.0.0.170/31", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
        "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
        "::1/128", "::/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:1::1/128",
        "2001:1::2/128", "2001:1::3/128", "2001:2::/48", "2001:3::/32", "2001:4:112::/48", "2001:10::/28",
        "2001:20::/28", "2001:30::/28", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fc00::/7",
        "fe80::/10", "fec0::/10", "ff00::/8",
    ]
    found = [
        "8.8.8.8", "8.8.4.4", "1.1.1.1", "2606:4700::1111", "2a00:1450:4001::200e", "::2", "::ffff:8.8.8.8",
        "::ffff:192.168.1.10", "::ffff:127.0.0.1", "::ffff:224.0.0.1", "::ffff:100.64.0.1", "::ffff:192.0.0.9",
        "64:ff9b::192.168.1.1", "64:ff9b::8.8.8.8", "2002:c0a8:101::1", "2002:808:808::1", "::192.168.1.1", "::8.8.8.8",
        "fe80::1%eth0", "2606:4700::1111%eth0", "::ffff:10.0.0.1%3", "::1%lo",
    ]
    for net in nets:
        n = ipaddress.ip_network(net)
        kind = type(n.network_address)
        first, last = int(n.network_address), int(n.broadcast_address)
        for value in (first - 1, first, last, last + 1):
            if 0 <= value < 2 ** n.max_prefixlen:
                found.append(str(kind(value)))
    return {"addresses": [{"address": a, "public": pagetitle._is_public(a)} for a in dict.fromkeys(found)]}


@table("pagetitle/testdata/titles.json")
def titles():
    """pagetitle.extract_title."""
    pages = [
        '<title>Fallback</title><meta property="og:title" content="Lehrstelle &amp; Mehr">', "<title>\n  Informatiker   EFZ\n</title>",
        "<TITLE>Gross</TITLE>", "<Title>Koch &amp; K\u00f6chin &lt;EFZ&gt; &#8211; &#x1F373; &nbsp;x &notit; &copy2026 &unknown;</title>",
        '<META PROPERTY="OG:TITLE" CONTENT="Gross"><title>x</title>', '<meta name="og:title" content="Mit name">',
        '<meta property="" name="og:title" content="leeres property">', '<meta property="description" name="og:title" content="nein">',
        '<meta property="og:title" content=""><meta property="og:title" content="zweite"><meta property="og:title" content="dritte">',
        '<meta property="og:title" content="   "><title>x</title>', '<meta property="og:title"><title>ohne content</title>',
        '<meta property="og:title" content="selbst" />', "<meta property=og:title content=ohne>", "<meta property='og:title' content='a &amp b &ampx=1 &amp=2 &lt;'>",
        "<svg><title>Bild</title></svg><title>Seite</title>",
        "<title>erste</title><title>zweite</title>", "<title></title><title>zweite</title>", "<title/><title>zweite</title>",
        "<title>ohne Ende", "<html><head><title>ohne Ende</head><body>x</body>", "<title>halb</title", "<title>halb</title >",
        "<title>halb</title x", "<title>halb</titles></title>", "<title>a <b>fett</b> <!-- kein --> </title>",
        "<title>a</TITLE>", "<!-- <title>Kommentar</title> --><title>echt</title>", "<!-- offen <title>weg</title>",
        '<script>var a = "<title>Script</title>";</script><title>echt</title>', "<style>/* <title>x</title> */</style><title>echt</title>",
        "<script><!--<script></script><title>nach script</title>",
        "<script><!-- x", "<SCRIPT type=x><!--</SCRIPT ><title>nach SCRIPT</title>", "<script></script", "<script/><title>nach leerem script</title>", "<noscript><title>im noscript</title></noscript>",
        '<noscript><meta property="og:title" content="noscript"></noscript>', "<textarea><title>x</title></textarea><title>echt</title>",
        "<iframe><title>x</title></iframe><title>echt</title>", "<template><title>im template</title></template>",
        "</title><title>nach Ende</title>", "</><title>nach leerem Ende</title>", "<!DOCTYPE html><?php x ?><title>x</title>",
        "<![CDATA[x]]><title>x</title>", '<meta property="og:title" content="offen"', '<a href="x<title>nein</title>',
        "<p>kein Titel</p>", "", "<title>" + "x" * 300 + "</title>", "<title>" + "\u00e4 " * 150 + "</title>",
        "<title>a\r\nb\tc\u00a0d\u2003e\u001cf</title>", "<title> &#32; </title>", "<title>&#128; &#150;</title>",
        "< title>x</ title><title>y</title>", "<title\nlang=de>mit Attribut</title\n>", "<title>1 < 2 & 3 > 0</title>",
        "<plaintext><title>x</title>",
    ]
    return {"titles": [{"html": p, "title": pagetitle.extract_title(p)} for p in pages]}


@table("pagetitle/testdata/charsets.json")
def charsets():
    """bytes.decode(charset, errors="replace") as fetch_title does it, for the codecs the Go backend knows."""
    single = [
        "ascii", "latin_1", *(f"iso8859_{n}" for n in (2, 3, 4, 5, 6, 7, 8, 9, 10, 13, 14, 15, 16)),
        *(f"cp{n}" for n in (437, 850, 852, 855, 858, 860, 862, 863, 865, 866, 874)), *(f"cp125{n}" for n in range(9)),
        "koi8_r", "koi8_u", "mac_roman", "mac_cyrillic",
    ]
    multi = {
        "utf_8": "Z\u00fcrich \u20ac \U0001f373", "utf_8_sig": "Z\u00fcrich", "utf_16": "Z\u00fcrich", "utf_16_le": "Z\u00fcrich",
        "utf_16_be": "Z\u00fcrich", "utf_32": "Z\u00fcrich", "gbk": "\u6599\u7406\u4eba", "gb2312": "\u6599\u7406\u4eba", "gb18030": "\u6599\u7406\u4eba \u20ac",
        "big5": "\u5eda\u5e2b", "shift_jis": "\u6599\u7406\u4eba", "cp932": "\u6599\u7406\u4eba", "euc_jp": "\u6599\u7406\u4eba", "iso2022_jp": "\u6599\u7406\u4eba",
        "euc_kr": "\uc694\ub9ac\uc0ac", "cp949": "\uc694\ub9ac\uc0ac",
    }

    def case(name, raw):
        try:
            text = raw.decode(name, errors="replace")
        except LookupError:
            text = raw.decode("utf-8", errors="replace")
        return {"name": name, "in": base64.b64encode(raw).decode(), "out": text}

    every = bytes(range(256))
    cases = [case(name, every) for name in single]
    cases += [case(name, text.encode(name)) for name, text in multi.items()]
    cases += [
        case("utf-8", raw)
        for raw in (b"a\xffb", b"\xe2\x82", b"\xe2\x82a", b"\xf0\x9f\x98", b"\xed\xa0\x80", b"\xc0\xaf", b"\xe0\x80\xaf", b"\x80\x80", b"\xef\xbb\xbfx")
    ]
    # Every other spelling Python knows for these codecs
    known = set(single) | set(multi)
    spelled = [alias for alias, codec in sorted(encodings.aliases.aliases.items()) if codec in known]
    spelled += ["UTF-8", "Utf8", "ISO-8859-1", "iso 8859 15", "Windows-1252", "US-ASCII", "--latin1", "x-bogus", "rot13", "base64",
                "none", "binary", "iso-8859-99", "utf-9"]
    cases += [case(name, "Z\u00fcrich".encode()) for name in spelled]
    return {"charsets": cases}


@table("pagetitle/testdata/urls.json")
def page_urls():
    """pagetitle._split, and urljoin of a redirect's Location."""

    def split(url):
        try:
            scheme, host, port, target = pagetitle._split(url)
        except (ValueError, pagetitle.Refused):
            return {"url": url, "ok": False}
        return {"url": url, "ok": True, "scheme": scheme, "host": host, "port": port, "target": target}

    def join(base, location):
        try:
            return {"base": base, "location": location, "out": urljoin(base, location)}
        except ValueError:
            return {"base": base, "location": location, "raises": True}

    bases = ["https://yousty.ch/a/b/c?q=1#f", "http://yousty.ch", "https://yousty.ch/dir/"]
    locations = [
        "d", "/d", "../d", "../../../../d", "./d", ".", "..", "d/.", "d/..", "a//b", "//jobs.ch/x", "///x", "https://jobs.ch/long",
        "HTTP://jobs.ch", "https:d", "http:d", "https:/d", "https:", "ftp://x/y", "mailto:a@b.ch", "?", "?x=2", "#", "#g", ";p",
        "d?x#y", " /d ", "d\te", "//[::1]/x", "//[", "x:y", "%2e%2e/d", "\u00fc", "d;p?q", "//jobs.ch", "g;x=1/../y",
    ]
    return {
        "split": [split(u) for u in invented_links()],
        "join": [join(b, l) for b in bases for l in locations],
    }


@table("inbound/testdata/forwards.json")
def forwards():
    """inbound.is_forward of subjects, and inbound.forwarded_sender of forwarded mails' texts."""
    nbsp = "\u00a0"
    subjects = [
        "WG: Ihre Bewerbung", "Wg: Ihre Bewerbung", "wg:ohne Leerzeichen", "  WG : Abstand davor", "WG\t: Tabulator",
        f"WG{nbsp}: geschuetzt", f"{nbsp}Fwd: geschuetzt davor", "FW: Re: Ihre Bewerbung", "Fw: x", "FWD: x", "fwd : x",
        "Fwd:", "Re: WG: x", "AW: x", "TR: Votre candidature", "I: La tua candidatura", "Rif: x", "Weitergeleitet: x",
        "WGx: x", "xWG: x", "Forward: x", "F: x", "FWDD: x", "WG x", "", ":", "\u2003WG: em space", "\u200bWG: zero width",
        "\ufeffFwd: byte order mark", "\u0085Fwd: next line", "\u001cFwd: file separator", "\u3000WG\u3000: ideographic",
        "\uff37\uff27: full width", "W\u0047: x", "Fwd\uff1a full width colon", "[WG: x]", "> Fwd: x", "\n\nFwd: after lines",
        "Réponse: x", "Fwd : Votre candidature", "WG: Zürich – Lehrstelle", "VS: x", "ENC: x",
    ]
    bodies = [
        "Von: Personal Migros <HR@migros.ch>\nDate: heute",
        "From: Personal Migros <hr@migros.ch>",
        "De : Service RH <rh@migros.ch>",
        "Da: Ufficio <ufficio@migros.ch>",
        "De: rh@migros.ch",
        "Hallo\n\n---------- Forwarded message ---------\nVon: Jörg Müller <joerg.mueller@muellerbau.ch>\n",
        "> Von: Zoë Keller <zoe@keller-ag.ch>",
        ">> From: hr@migros.ch",
        "> > *From:* HR <hr@migros.ch>",
        "*Von:* HR <hr@migros.ch>",
        "**Von: hr@migros.ch**",
        "  \t Von:\thr@migros.ch",
        f"{nbsp}{nbsp}Von:{nbsp}HR{nbsp}<hr@migros.ch>",
        f"Von{nbsp}: hr@migros.ch",
        "Von:\n\nhr@migros.ch",
        "Von:\r\nHR <hr@migros.ch>\r\n",
        "Von: HR\r\n<hr@migros.ch>",
        "Von: Personal\nAn: sohn@example.ch",
        "Er schrieb Von: hr@migros.ch",
        "Text\nDavon: hr@migros.ch",
        "Text\nvon: dem Chef weiss ich nichts\nVon: hr@migros.ch",
        "Von: niemand\nFrom: nobody\nvon: <kaputt>\nVON: HR <Personal@Migros.CH>",
        "Von: <hr@migros.ch>",
        "Von: hr@migros.ch (Personal)",
        "Von: \"Meier, Hans\" <hans.meier@migros.ch>",
        "Von: hans@migros.ch <chef@coop.ch>",
        "Von: HR [mailto:hr@migros.ch]",
        "Von: HR <mailto:hr@migros.ch>",
        "Von: <hr @migros.ch> oder info@migros.ch",
        "Von: <a@b> x@y.ch",
        "Von: <a@b>",
        "Von: a@b",
        "Von: a@b.c.d.ch.",
        "Von: o'neil+jobs@firma.co.uk",
        "Von: jürg.müller@zürich-versicherung.ch",
        "Von: JÜRG@ZÜRICH.CH",
        "Von: İnfo@İstanbul.example",
        "Von: ΟΔΟΣ@ΟΔΟΣ.example",
        "Von: info@bäckerei-müller.ch",
        "Von: Jürg <info@bäckerei_müller.ch>",
        "Von: ju\u0308rg@migros.ch",
        "Von: x²@½.ch",
        "Von: 名@株式会社.jp",
        "Von: _a-b.c@d_e.ch",
        "Von: @migros.ch",
        "Von: hr@.ch",
        "Von: hr@migros..ch",
        f"Von: <hr@migros.ch{nbsp}>",
        f"Von: hr{nbsp}@migros.ch",
        "Von: <hr@migros.ch\u2028>",
        "Von\u2028: hr@migros.ch",
        "x\u2028Von: hr@migros.ch",
        "x\rVon: hr@migros.ch",
        "x\x0bVon: hr@migros.ch",
        "\x0cVon: hr@migros.ch",
        "\u3000\u2003Von: hr@migros.ch",
        "\u200bVon: hr@migros.ch",
        "Vоn: hr@migros.ch",
        "von : hr@migros.ch",
        "fRoM: hr@migros.ch",
        "Von: \nAn: hr@migros.ch",
        "Von:   ",
        "Von:",
        "",
        "\n\n> \n> Von: Sohn <sohn@example.ch>\n> An: hr@migros.ch",
        "Absender: hr@migros.ch",
        "-----Ursprüngliche Nachricht-----\nVon: Personal <hr@migros.ch>\nGesendet: Montag\nAn: sohn@example.ch",
        "Begin forwarded message:\n\n> From: Personal <hr@migros.ch>\n> Subject: x",
        "-------- Original-Nachricht --------\nBetreff: x\nVon: hr@migros.ch",
    ]
    return {
        "subjects": [{"subject": s, "forward": inbound.is_forward(s)} for s in subjects],
        "bodies": [{"body": b, "sender": inbound.forwarded_sender(b)} for b in bodies],
    }


# Reminders, integrations and the export


class _Environ:
    """Sets variables for the app's config.env, and puts the old ones back."""

    def __init__(self, **values):
        self.values = values

    def __enter__(self):
        self.before = {name: os.environ.get(name) for name in self.values}
        os.environ.update(self.values)

    def __exit__(self, *_):
        for name, value in self.before.items():
            if value is None:
                os.environ.pop(name, None)
            else:
                os.environ[name] = value


def _digest_case(digest, app_url):
    subject, text, html_body = reminders.render(digest, app_url)
    item = lambda s: {"id": s.id, "label": s.label, "deadline": s.deadline.isoformat() if s.deadline else None}
    return {
        "due": [{"id": d.id, "company": d.company, "position": d.position, "days": d.days} for d in digest.due],
        "inbox_count": digest.inbox_count,
        "new": [item(s) for s in digest.new_suggestions],
        "soon": [item(s) for s in digest.deadline_soon],
        "app_url": app_url,
        "subject": subject,
        "text": text,
        "html": html_body,
    }


@table("reminders/testdata/render.json")
def reminder_mails():
    due, item, digest = reminders.DueItem, reminders.SuggestionItem, reminders.Digest
    nasty = "<b>\"Müller\" & Söhne's</b>"
    one = [due(1, "Migros", "", 1)]
    several = [due(7, nasty, "KV <'&\">", 41), due(3, "Coop", "Informatik", 11), due(9, " Lidl ", "", 0)]
    s1 = [item(1, nasty, date(2026, 10, 20))]
    s2 = [item(2, "jobs.ch", None), item(3, "A – B", date(99, 3, 4)), item(4, "C;D", date(2027, 1, 1))]
    digests = [
        digest([], 0), digest(one, 0), digest(several, 0), digest([], 1), digest([], 12),
        digest([], 0, s2[:1]), digest([], 0, s2), digest([], 0, [], s1), digest([], 1, s2[:1], s1),
        digest([], 2, s2, []), digest(one, 1, s2[:1], []), digest(several, 3, s2, s1),
        digest(one, 0, [], s1),
    ]
    urls = ["", "https://bewerbungen.example.ch", "https://bewerbungen.example.ch///", "http://host/a b?x=<1>&y='2'\""]
    return {"render": [_digest_case(d, u) for d in digests for u in urls]}


@table("reminders/testdata/schedule.json")
def reminder_schedule():
    """_is_due_today and next_run around midnight and both clock changes."""
    from types import SimpleNamespace

    nows = []
    for day in (datetime(2026, 3, 29), datetime(2026, 10, 25), datetime(2026, 12, 31)):
        nows += [day + timedelta(hours=h) for h in (-3, -2, -1, 0, 1, 2, 3, 4, 5, 6, 8, 12, 21, 22, 23)]
        nows += [day + timedelta(hours=h, minutes=m) for h in (0, 1) for m in (29, 30, 31, 59)]
    nows += [datetime(2026, 10, 15, 4, 59, 59, 999999), datetime(2026, 10, 15, 5, 0), datetime(2026, 10, 15, 21, 59),
             datetime(2026, 10, 15, 22, 1)]
    cases = []
    for now in nows:
        local = timeutil.to_local(now).date()
        for at in ("00:00", "00:01", "02:00", "02:30", "02:59", "03:00", "07:00", "23:59"):
            for last in (None, local.isoformat(), (local - timedelta(days=1)).isoformat()):
                settings = SimpleNamespace(reminder_time=at, last_reminder_date=last)
                cases.append([
                    now.isoformat(), at, last, reminders._is_due_today(settings, now),
                    reminders.next_run(settings, now).isoformat(),
                ])
    return {"schedule": cases}


@table("export/testdata/cells.json")
def export_cells():
    """The csv module as export._csv uses it, and round(size / 1024)."""
    values = [
        "", " ", "a", " leading", "trailing ", "a;b", "a,b", 'a"b', '"', '""', "a\rb", "a\nb", "a\r\nb", "\r", "\n",
        "\t", "a\x0bb", "a\x0cb", "a\x00b", "a\u2028b", "\\.", "'", "=1+1", "Zürich 🎓", None, 0, -3, 12345678901, True,
        False,
    ]
    rows = [[v] for v in values] + [[v, "x"] for v in values] + [["x", v] for v in values]
    rows += [["", ""], [None, None], ["", "", ""], []]
    sizes = [0, 1, 511, 512, 513, 1023, 1024, 1535, 1536, 1537, 2560, 3584, 26214400, 2**31 + 512, 2**40 + 1536]
    return {
        "rows": [{"row": row, "csv": export._csv(["h;1", "h2"], [row])} for row in rows],
        "sizes": [{"size": n, "kb": round(n / 1024)} for n in sizes],
    }


def _sql(value):
    if value is None:
        return "NULL"
    if isinstance(value, (bool, int)):
        return str(int(value))
    return "'" + value.replace("'", "''") + "'"


def _insert(into, /, **values):
    return f"INSERT INTO {into} ({', '.join(values)}) VALUES ({', '.join(_sql(v) for v in values.values())})"


def _at(day, clock="08:00:00", micro=0):
    return f"{day} {clock}.{micro:06d}"


NOW = datetime(2026, 10, 15, 5, 5, 0, 123)


def _people():
    def user(i, name, email, wants=True, active=True, from_hub=False, admin=False):
        return _insert(
            "users", id=i, name=name, is_admin=admin, email=email, wants_reminders=wants, hub_id=i + 100,
            is_active=active, email_from_hub=from_hub, theme=None if i % 2 else "dark", created_at=_at("2026-01-02"),
        )

    return [
        user(1, "Admin", "papa@example.ch", admin=True),
        user(2, "berta; \"B\"", None, wants=False),
        user(3, "Zora", "zora@example.ch"),
        user(4, "anna", "anna@example.ch"),
        user(5, "Émile", "emile@example.ch"),
        user(6, "Removed", "removed@example.ch", active=False),
        user(7, "Quiet", "quiet@example.ch", wants=False),
    ]


def _world():
    """An invented database with what the readable files, the digest and the raw tables can be asked about."""
    out = _people()
    out.append(_insert(
        "settings", id=1, followup_days=10, reminder_time="07:00", inbound_address="bewerbungen@example.ch",
        last_reminder_date="2026-10-14", last_reminder_attempt_at=_at("2026-10-14", micro=5),
        last_reminder_sent_at=_at("2026-10-10", "12:00:00"),
    ))

    def application(i, company, position="", channel="email", archived=False, **more):
        values = dict(
            id=i, company=company, position=position, location="", contact_name="", contact_email="",
            contact_phone="", posting_url="", channel=channel, notes="", mail_tag=f"t{i:03d}", archived=archived,
            created_at=_at("2026-09-01", micro=i), created_by=1,
        )
        values.update(more)
        return _insert("applications", **values)

    out += [
        application(1, "Zürcher Bäckerei; \"Süss\"", "Lehrstelle\nBäcker/in", location=" Zürich ",
                    contact_name="O'Hara", contact_email="hr@example.ch", contact_phone="+41 00 000 00 00",
                    posting_url="https://example.ch/a?b=1;c=2", notes="Zeile 1\r\nZeile 2\r3"),
        application(2, "apfel AG", channel="portal", archived=True, created_by=None),
        application(3, "Zebra", "KV", channel="post"),
        application(4, "Äpfel", channel="in_person"),
        application(5, "Coop", "Detailhandel", channel="other"),
        application(6, "Coop", "Logistik", channel="fax"),
        application(7, "Ohne Ereignis"),
        application(8, "<Tie & Co>", "A"),
        application(9, "Alt und Würdig"),
        application(10, "Angebot"),
        application(11, "Rückzug"),
        application(12, "Vergeben"),
    ]
    out += [
        _insert("emails", id=1, message_id="<a@example.ch>", from_addr="hr@example.ch", to_addrs="x@example.ch",
                subject="Re: Bewerbung; \"Termin\"", body_text="Hallo\nWelt", received_at=_at("2026-09-20"),
                raw_path="zuercher/a.eml", application_id=1, parse_error=None, dismissed=False,
                created_at=_at("2026-09-20", micro=1)),
        _insert("emails", id=2, message_id="<b@example.ch>", from_addr="", to_addrs="", subject="", body_text="",
                received_at=_at("2026-09-21"), raw_path=None, application_id=None, parse_error="kaputt",
                dismissed=False, created_at=_at("2026-09-21")),
        _insert("emails", id=3, message_id="<c@example.ch>", from_addr="s@example.ch", to_addrs="", subject="weg",
                body_text="", received_at=_at("2026-09-22"), raw_path=None, application_id=None, parse_error=None,
                dismissed=True, created_at=_at("2026-09-22")),
    ]
    events = [
        # id, application, day, clock, type, note, by, email
        (1, 1, "2026-09-01", "10:00:00", "sent", "", 1, None),
        (2, 1, "2026-09-20", "08:00:00", "mail_received", "Antwort; \"ja\"", None, 1),
        (3, 2, "2026-08-01", "10:00:00", "sent", "", 3, None),
        (4, 3, "2026-10-04", "05:05:00", "sent", "", 1, None),
        (5, 4, "2026-10-04", "05:05:00", "followed_up", "", 1, None),
        (6, 5, "2026-09-01", "10:00:00", "sent", "", 1, None),
        (7, 5, "2026-09-05", "10:00:00", "no_position", "Bilden nicht aus", 1, None),
        (8, 5, "2026-09-05", "10:00:00", "note", "gleiche Zeit", 1, None),
        (9, 6, "2026-09-05", "22:30:00", "sent", "", 2, None),
        (10, 6, "2026-09-05", "22:30:00", "call", "gleichzeitig", 2, None),
        (11, 8, "2026-09-05", "22:30:00", "interview", "", 6, None),
        (12, 9, "0999-05-01", "23:30:00", "sent", "uralt", 1, None),
        (13, 10, "2026-03-29", "01:30:00", "sent", "", 1, None),
        (14, 10, "2026-10-01", "00:00:00", "offer", "", 1, None),
        (15, 11, "2026-10-24", "22:30:00", "withdrawn", "Lieber nicht", 1, None),
        (16, 12, "2026-03-28", "23:30:00", "position_filled", "", 1, None),
    ]
    out += [
        _insert("events", id=i, application_id=a, occurred_at=_at(day, clock, 0 if i % 3 else 250000), type=kind,
                note=note, created_by=by, email_id=mail, created_at=_at("2026-10-01"))
        for i, a, day, clock, kind, note, by, mail in events
    ]
    attachments = [
        (1, 1, None, "Lebenslauf; neu.pdf"), (2, None, 1, "Zusage \"A\".pdf"), (3, 2, None, "b.pdf"),
        (4, 2, None, "a.pdf"), (5, None, 2, "eingang.pdf"), (6, None, 1, "c,d.pdf"),
    ]
    out += [
        _insert("attachments", id=i, event_id=e, email_id=m, filename=name, path=f"x/{i}.pdf",
                content_type="application/pdf", size=i * 100, created_at=_at("2026-10-01"))
        for i, e, m, name in attachments
    ]

    def suggestion(i, created, status="open", company="", position="", deadline=None, **more):
        values = dict(
            id=i, url=f"https://www.Jobs.ch/{i}", url_key=f"https://jobs.ch/{i}", company=company,
            position=position, location="", deadline=deadline, note="", status=status, decline_reason="",
            application_id=None, source="app", created_by=1, created_at=created, decided_by=None, decided_at=None,
        )
        values.update(more)
        return _insert("suggestions", **values)

    out += [
        suggestion(1, _at("2026-10-14"), company="Neu; AG", position="KV", note="Zeile\nzwei"),
        suggestion(2, _at("2026-10-14"), url="Inserat auf Papier"),
        suggestion(3, _at("2026-10-01"), deadline="2026-10-22", company="bald B"),
        suggestion(4, _at("2026-10-02"), deadline="2026-10-15", position="nur Stelle"),
        suggestion(5, _at("2026-10-01"), deadline="2026-10-22", company="bald A", created_by=None),
        suggestion(6, _at("2026-10-01"), deadline="2026-10-23", company="später"),
        suggestion(7, _at("2026-10-01"), deadline="2026-10-14", company="vorbei"),
        suggestion(8, _at("2026-10-12"), status="declined", company="Nein", deadline="0099-03-04",
                   decline_reason="zu \"weit\"", decided_by=3, decided_at=_at("2026-10-13", "23:30:00", 7)),
        suggestion(9, _at("2026-10-12"), status="applied", company="Ja", application_id=3, decided_by=1,
                   decided_at=_at("2026-10-13"), source="mail"),
        suggestion(10, _at("2026-10-10", "12:00:00"), company="genau beim letzten"),
    ]

    def document(i, category, position, size, issued=None, **more):
        values = dict(
            id=i, category=category, title=f"Titel {i}; \"x\"", issued_on=issued, note="", outdated=i % 2 == 0,
            in_dossier=i % 3 != 0, position=position, filename=f"datei {i}.pdf", path=f"_unterlagen/{i}.pdf",
            content_type="application/pdf", size=size, created_by=None if i == 2 else 1,
            created_at=_at("2026-07-01", "22:30:00"),
        )
        values.update(more)
        return _insert("documents", **values)

    out += [
        document(1, "other", 0, 512), document(2, "report", 1, 1536, "2026-07-01"), document(3, "report", -1, 2560),
        document(4, "report", 1, 1023, "0999-12-31"), document(5, "letter", 5, 0), document(6, "mystery", 0, 1025),
        document(7, "cv", 0, 26214400), document(8, "certificate", 2, 3584),
    ]
    return out


def _database(name, statements_):
    from sqlalchemy.orm import Session

    path = Path(_scratch.name) / name
    path.unlink(missing_ok=True)
    engine = create_engine(f"sqlite:///{path}")
    models.Base.metadata.create_all(engine)
    with sqlite3.connect(path) as conn:
        for statement in statements_:
            conn.execute(statement)
    return Session(engine)


@table("export/testdata/export.json")
def export_files():
    """build_zip's CSV files and entry names of an invented database and files folder."""
    import zipfile

    # In no order: the ZIP sorts them part by part
    names = [
        "zuercher/a.eml", "zuercher.alt/b.pdf", "zuercher-neu/c.pdf", "zuercher_2/d.pdf", "Zebra/z.pdf",
        "apfel/ä Zürich.pdf", "apfel/.verborgen", "_posteingang/e.pdf", "_unterlagen/zeugnis/f.pdf", "top.txt",
        "a b/g.pdf", "a/h.pdf", "a.pdf", "ß/i.pdf",
    ]
    data = Path(_scratch.name) / "export-data"
    for name in names:
        (data / "files" / name).parent.mkdir(parents=True, exist_ok=True)
        (data / "files" / name).write_text(f"Inhalt von {name}\n", encoding="utf-8")
    (data / "files" / "leer").mkdir(exist_ok=True)
    world = _world()
    with _Environ(DATA_DIR=str(data)), _database("export.db", world) as db:
        path = export.build_zip(db)
        with zipfile.ZipFile(path) as archive:
            entries = archive.namelist()
            csvs = [
                {"name": n, "csv": archive.read(n).decode("utf-8")} for n in entries if not n.startswith("files/")
            ]
        path.unlink()
    columns = [
        {"table": name, "columns": [c.name for c in model.__table__.columns if c.name not in export.EXCLUDED_COLUMNS]}
        for name, model in export.TABLES
    ]
    return {"world": world, "files": names, "entries": entries, "csv": csvs, "columns": columns}


@table("reminders/testdata/digests.json")
def reminder_digests():
    """build_digest and recipients of the export's invented database, at some instants and last reminders."""
    cases = []
    with _database("digest.db", _world()) as db:
        settings = db.get(models.Settings, 1)
        for now in (NOW, datetime(2026, 10, 14, 5, 5), datetime(2026, 10, 14, 5, 5, 0, 1), datetime(2026, 10, 15, 22, 30),
                    datetime(2026, 10, 25, 1, 30), datetime(2026, 3, 29, 1, 30), datetime(2027, 1, 1)):
            for since in (None, datetime(2026, 10, 10, 12), datetime(2026, 10, 14, 8)):
                for days in (1, 10, 365):
                    settings.last_reminder_sent_at, settings.followup_days = since, days
                    db.commit()
                    case = _digest_case(reminders.build_digest(db, now), "https://app.example.ch")
                    cases.append({"now": now.isoformat(), "since": since and since.isoformat(), "days": days, **case})
        recipients = reminders.recipients(db)
    return {"digests": cases, "recipients": recipients}


@table("integrations/testdata/status.json")
def integration_states():
    """integrations.status under different settings, people and bookkeeping."""
    full = {
        "INBOUND_SECRET": "invented", "RESEND_API_KEY": "re_invented", "MAIL_FROM": "Jobs <jobs@example.ch>",
        "APP_URL": "https://app.example.ch",
    }
    empty = dict.fromkeys(full, "")
    environments = [
        empty, full, {**full, "APP_URL": ""}, {**full, "MAIL_FROM": ""}, {**full, "RESEND_API_KEY": "  "},
        {**empty, "INBOUND_SECRET": "invented", "MAIL_FROM": " jobs@example.ch "},
    ]
    bare = [_insert("users", id=1, name="Admin", is_admin=True, email=None, wants_reminders=False, hub_id=1,
                    is_active=True, email_from_hub=False, theme=None, created_at=_at("2026-01-02"))]
    hub_address = [
        "UPDATE users SET email_from_hub = 1 WHERE id = 1",
        "UPDATE users SET email = NULL WHERE id = 3",
    ]
    states = {
        "no settings row": bare,
        "nobody at all": [],
        "people": _world(),
        "hub shares addresses": _world() + hub_address,
        "only a removed person shares": _world() + ["UPDATE users SET email_from_hub = 1 WHERE id = 6"],
        "errors": _world() + [
            "UPDATE settings SET last_reminder_error = 'Resend 422: nein', last_inbound_error = 'kaputt', "
            "last_inbound_at = '2026-10-01 08:00:00.000000', inbound_address = ''"
        ],
        "empty error texts": _world() + [
            "UPDATE settings SET last_reminder_error = '', last_inbound_error = '', "
            "last_inbound_at = '2026-10-01 08:00:00.000010'"
        ],
        "nobody wants them": _world() + ["UPDATE users SET wants_reminders = 0"],
        "done today": _world() + ["UPDATE settings SET last_reminder_date = '2026-10-15', reminder_time = '18:30'"],
    }
    cases = []
    for label, world in states.items():
        for env in environments:
            with _Environ(**env), _database("status.db", world) as db:
                cases.append({"state": label, "env": env, "status": integrations.status(db, NOW)})
    worlds = [{"state": label, "world": world} for label, world in states.items()]
    return {"now": [NOW.isoformat()], "worlds": worlds, "cases": cases}


def main(wanted):
    if wanted == ["--list"]:
        print("\n".join(TABLES))
        return
    for name in wanted or TABLES:
        write(name)


if __name__ == "__main__":
    main(sys.argv[1:])

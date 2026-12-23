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
from datetime import datetime, timedelta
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

from app import files, inbound, models, pagetitle, suggestions, timeutil, upgrade  # noqa: E402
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


def main(wanted):
    if wanted == ["--list"]:
        print("\n".join(TABLES))
        return
    for name in wanted or TABLES:
        write(name)


if __name__ == "__main__":
    main(sys.argv[1:])

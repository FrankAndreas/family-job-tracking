#!/usr/bin/env python3
# From the budget's backend-go, c6e67bc.
"""Tables of what the Python backend answers, for the Go backend's tests to compare with (backend-go/internal/*/testdata),
and the schema an empty database gets (backend-go/internal/db/create.sql).

    venv/bin/python scripts/python-values.py             all tables
    venv/bin/python scripts/python-values.py --list      their names
    venv/bin/python scripts/python-values.py NAME ...    only these

Invented values only, and the same ones on every run (each table seeds its own random numbers).
"""

import json
import os
import random
import sqlite3
import sys
import tempfile
import unicodedata
from datetime import datetime, timedelta
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
INTERNAL = ROOT / "backend-go" / "internal"

# Before anything of the app is imported: it must never see a real database or files folder
_scratch = tempfile.TemporaryDirectory(prefix="python-values-")
os.environ["DATABASE_URL"] = f"sqlite:///{_scratch.name}/values.db"
os.environ["DATA_DIR"] = _scratch.name
os.environ["TZ"] = "Europe/Zurich"
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "backend"))

from app import files, models, timeutil, upgrade  # noqa: E402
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


def main(wanted):
    if wanted == ["--list"]:
        print("\n".join(TABLES))
        return
    for name in wanted or TABLES:
        write(name)


if __name__ == "__main__":
    main(sys.argv[1:])

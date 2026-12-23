#!/usr/bin/env python3
"""What the Python mail reader (backend/app/mailparse.py) makes of invented mails, for the Go reader's tests to compare
with (with its charsets, transfer encodings and HTML references), and the tables the Go reader takes from Python: codec
names and single-byte charsets, the legacy HTML entity names, and mimetypes' built-in extensions.

It needs nothing but the standard library, and runs with the interpreter of the production image, whose email package,
HTML parser and mimetypes table are the reference (they differ from older versions). From the repository's root:

    docker run --rm --network none -u "$(id -u):$(id -g)" -v "$PWD":/src -w /src python:3.15-slim python -B scripts/mail-values.py
    GO_DIR=backend-go scripts/go-dev.sh gofmt -w internal/mail internal/mailparse

It is apart from python-values.py because that one needs the app's dependencies, which the image above has not.

Invented mails only (example.ch, example.com and made-up companies).
"""

import base64
import email
import encodings.aliases
import hashlib
import html
import html.entities
import itertools
import json
import mimetypes
import os
import random
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
INTERNAL = ROOT / "backend-go" / "internal"
os.environ["TZ"] = "Europe/Zurich"
sys.dont_write_bytecode = True
sys.path.insert(0, str(ROOT / "backend"))

from email import policy  # noqa: E402

from app import mailparse  # noqa: E402

MAILS = []


def mail(name, raw, envelope_to=None):
    if isinstance(raw, str):
        raw = raw.encode("utf-8")
    MAILS.append((name, raw, envelope_to))


def crlf(text):
    return text.replace("\r\n", "\n").replace("\n", "\r\n")


def b64(data, width=76, eol="\r\n"):
    text = base64.b64encode(data).decode()
    return eol.join(text[i : i + width] for i in range(0, len(text), width))


def part(headers, body=""):
    return "".join(h + "\n" for h in headers) + "\n" + body


def multi(boundary, *parts, preamble="", epilogue="", close=True):
    out = preamble
    for p in parts:
        out += f"--{boundary}\n{p}\n"
    if close:
        out += f"--{boundary}--\n{epilogue}"
    return out


PDF = b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF\n"
PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")
ICS = "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nSUMMARY:Gespraech\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

HEAD = [
    "From: Personal <hr@alpenwerk.example.com>",
    "To: bewerbungen+abcd@example.ch",
    "Subject: Ihre Bewerbung",
    "Date: Thu, 15 Oct 2026 09:30:00 +0200",
]


def head(*extra, message_id="<a1@alpenwerk.example.com>", **replace):
    headers = []
    for line in HEAD:
        name = line.split(":")[0]
        if name.lower() in replace:
            if replace[name.lower()] is not None:
                headers.append(f"{name}: {replace[name.lower()]}")
        else:
            headers.append(line)
    if message_id:
        headers.append(f"Message-ID: {message_id}")
    return headers + list(extra)


def plain(text="Guten Tag", charset="utf-8", cte="7bit"):
    return part([f'Content-Type: text/plain; charset="{charset}"', f"Content-Transfer-Encoding: {cte}"], text)


def htmlpart(text="<p>Guten Tag</p>", charset="utf-8", cte="7bit"):
    return part([f'Content-Type: text/html; charset="{charset}"', f"Content-Transfer-Encoding: {cte}"], text)


def attached(content_type, data, disposition='attachment; filename="datei.bin"', extra=()):
    headers = [f"Content-Type: {content_type}"]
    if disposition:
        headers.append(f"Content-Disposition: {disposition}")
    return part(headers + ["Content-Transfer-Encoding: base64", *extra], b64(data, eol="\n"))


def msg(headers, content_type, body):
    return crlf(part(headers + ["MIME-Version: 1.0", f"Content-Type: {content_type}"], body))


# --- Outlook ---------------------------------------------------------------------------------------------------------

mail(
    "outlook_plain_and_html_qp_windows1252",
    crlf(
        part(
            [
                "Received: from mail.alpenwerk.example.com (10.0.0.1) by mx.example.ch\n with ESMTPS id abc; Thu, 15 Oct 2026 07:30:01 +0000",
                'From: =?Windows-1252?Q?M=FCller_Andrea?= <andrea.mueller@alpenwerk.example.com>',
                'To: "bewerbungen+abcd@example.ch"\n\t<bewerbungen+abcd@example.ch>',
                "Subject: =?Windows-1252?Q?Einladung_zum_Vorstellungsgespr=E4ch_=96_Lehrstelle_Informatik?=",
                "Thread-Topic: =?Windows-1252?Q?Einladung?=",
                "Date: Thu, 15 Oct 2026 07:30:00 +0000",
                "Message-ID:\n <ZR0P278MB0001.CHEP278.PROD.OUTLOOK.COM>",
                "Accept-Language: de-CH, en-US",
                "Content-Language: de-DE",
                "X-MS-Has-Attach:",
                'Content-Type: multipart/alternative;\n\tboundary="_000_ZR0P278MB0001CHEP278_"',
                "MIME-Version: 1.0",
            ],
            multi(
                "_000_ZR0P278MB0001CHEP278_",
                part(
                    ['Content-Type: text/plain; charset="Windows-1252"', "Content-Transfer-Encoding: quoted-printable"],
                    "Guten Tag\n\nWir m=F6chten Sie gern kennenlernen und freuen uns auf Ihre Antwort, am besten bi=\ns Freitag.\n\nFreundliche Gr=FCsse =96 Andrea M=FCller\n",
                ),
                part(
                    ['Content-Type: text/html; charset="Windows-1252"', "Content-Transfer-Encoding: quoted-printable"],
                    '<html>\n<head>\n<meta http-equiv=3D"Content-Type" content=3D"text/html; charset=3DWindows-1252">\n<style type=3D"text/css" style=3D"display:none;"> P {margin-top:0;} </style>\n</head>\n<body dir=3D"ltr">\n<div class=3D"x">Guten Tag&nbsp;</div>\n<a href=3D"https://alpenwerk.example.com/jobs?id=3D7&amp;utm_source=3Dmail">Stelle</a>\n</body>\n</html>\n',
                ),
            ),
        )
    ),
)
mail(
    "outlook_attachment_rfc2231_name",
    msg(
        head("X-MS-Has-Attach: yes"),
        'multipart/mixed;\n\tboundary="_004_x_"',
        multi(
            "_004_x_",
            plain(),
            part(
                [
                    "Content-Type: application/pdf;\n\tname*=utf-8''Vertrag%20f%C3%BCr%20Lea.pdf",
                    "Content-Description: Vertrag",
                    "Content-Disposition: attachment;\n\tfilename*=utf-8''Vertrag%20f%C3%BCr%20Lea.pdf; size=1234;\n\tcreation-date=\"Thu, 15 Oct 2026 07:29:00 GMT\"",
                    "Content-Transfer-Encoding: base64",
                ],
                b64(PDF, eol="\n"),
            ),
        ),
    ),
)
mail(
    "outlook_long_name_in_continuations",
    msg(
        head(),
        'multipart/mixed; boundary="b"',
        multi(
            "b",
            plain(),
            attached(
                "application/pdf",
                PDF,
                "attachment;\n filename*0*=iso-8859-1''Merkblatt%20%FCber%20die%20Schnupperlehre%20;\n filename*1*=bei%20der%20Firma%20;\n filename*2=\"Alpenwerk AG.pdf\"",
            ),
        ),
    ),
)
mail(
    "outlook_inline_picture_in_mixed_related",
    msg(
        head(),
        'multipart/mixed; boundary="_mix"',
        multi(
            "_mix",
            part(
                ['Content-Type: multipart/related; boundary="_rel"; type="multipart/alternative"'],
                multi(
                    "_rel",
                    part(['Content-Type: multipart/alternative; boundary="_alt"'], multi("_alt", plain(), htmlpart('<img src="cid:logo">'))),
                    attached("image/png; name=\"image001.png\"", PNG, 'inline; filename="image001.png"', ["Content-ID: <logo>"]),
                ),
            ),
            attached("application/pdf", PDF, 'attachment; filename="Stelleninserat.pdf"'),
        ),
    ),
)
mail(
    "outlook_calendar_in_alternative",
    msg(
        head(),
        'multipart/alternative; boundary="alt"',
        multi("alt", plain(), htmlpart(), part(['Content-Type: text/calendar; charset="utf-8"; method=REQUEST', "Content-Transfer-Encoding: base64"], b64(ICS.encode(), eol="\n"))),
    ),
)
mail(
    "outlook_calendar_beside_alternative",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            part(['Content-Type: multipart/alternative; boundary="alt"'], multi("alt", plain(), htmlpart())),
            attached('text/calendar; charset="utf-8"; method=REQUEST', ICS.encode(), None),
            attached("application/ics; name=invite.ics", ICS.encode(), 'attachment; filename="invite.ics"'),
        ),
    ),
)
mail(
    "outlook_forwarded_inline",
    msg(
        head(**{"from": "=?iso-8859-1?Q?Z=FCrcher=2C_Lea?= <lea@example.ch>", "subject": "WG: Ihre Bewerbung"}),
        'text/plain; charset="iso-8859-1"',
        "",
    ).replace("Content-Type:", "Content-Transfer-Encoding: quoted-printable\r\nContent-Type:")
    + crlf(
        "\n\n________________________________\nVon: Personal <hr@alpenwerk.example.com>\nGesendet: Donnerstag, 15. Oktober 2026 09:30\nAn: lea@example.ch <lea@example.ch>\nBetreff: Ihre Bewerbung\n\nGr=FCezi Lea\n"
    ),
)
mail(
    "outlook_forwarded_as_attachment",
    msg(
        head(**{"subject": "FW: Zusage"}),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain("siehe Anhang"),
            part(
                ["Content-Type: message/rfc822", 'Content-Disposition: attachment;\n\tcreation-date="Thu, 15 Oct 2026 07:29:00 GMT"'],
                part(
                    [
                        "From: hr@seeblick.example.com",
                        "To: lea@example.ch",
                        "Subject: =?utf-8?q?Zusage_f=C3=BCr_die_Lehrstelle?=",
                        "Message-ID: <inner@seeblick.example.com>",
                        'Content-Type: text/plain; charset="utf-8"',
                        "Content-Transfer-Encoding: 8bit",
                    ],
                    "Liebe Lea\n\nWir freuen uns! Grüsse\n",
                ),
            ),
        ),
    ),
)
mail(
    "outlook_tnef",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi("m", plain(), attached('application/ms-tnef; name="winmail.dat"', b"x\x9f>\x22\x00\x01", 'attachment; filename="winmail.dat"')),
    ),
)

# --- Gmail -----------------------------------------------------------------------------------------------------------

mail(
    "gmail_alternative",
    crlf(
        part(
            [
                "MIME-Version: 1.0",
                "From: Lea Muster <lea.muster@example.com>",
                "Date: Thu, 15 Oct 2026 18:02:11 +0200",
                "Message-ID: <CAF=abc123+def@mail.gmail.com>",
                "Subject: Re: Schnupperlehre",
                "To: =?UTF-8?Q?J=C3=BCrg_B=C3=BChler?= <juerg.buehler@alpenwerk.example.com>",
                'Cc: Bewerbungen <bewerbungen+abcd@example.ch>, "Muster, Papa" <papa@example.ch>',
                'Content-Type: multipart/alternative; boundary="000000000000abcdef0612"',
            ],
            multi(
                "000000000000abcdef0612",
                part(['Content-Type: text/plain; charset="UTF-8"'], "Danke!\n\nLea\n\nAm Do., 15. Okt. 2026 um 09:30 schrieb Personal <\nhr@alpenwerk.example.com>:\n\n> Guten Tag\n"),
                part(
                    ['Content-Type: text/html; charset="UTF-8"', "Content-Transfer-Encoding: quoted-printable"],
                    '<div dir=3D"ltr">Danke!<div><br></div><div>Lea</div></div><br><div class=3D"gmail_quote"><blockquote class=3D"gmail_quote"><a href=3D"mailto:hr@alpenwerk.example.com">hr</a></blockquote></div>\n',
                ),
            ),
        )
    ),
)
mail(
    "gmail_attachment_encoded_word_in_quotes",
    msg(
        head(**{"subject": "=?UTF-8?B?QmV3ZXJidW5nIGFscyBaZWljaG5lcmluIMO8YmVyIGVpbmUgbGFuZ2U=?=\n =?UTF-8?B?IFplaWxlIGhpbmF1cw==?="}),
        'multipart/mixed; boundary="000000000000a1"',
        multi(
            "000000000000a1",
            plain("Hallo"),
            part(
                [
                    'Content-Type: application/pdf; name="=?UTF-8?B?TGViZW5zbGF1Zl9Tw7ZyZW4ucGRm?="',
                    'Content-Disposition: attachment; filename="=?UTF-8?B?TGViZW5zbGF1Zl9Tw7ZyZW4ucGRm?="',
                    "Content-Transfer-Encoding: base64",
                    "Content-ID: <f_abc0>",
                    "X-Attachment-Id: f_abc0",
                ],
                b64(PDF, eol="\n"),
            ),
        ),
    ),
)
mail(
    "gmail_name_split_in_two_words",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi("m", plain(), attached("application/pdf", PDF, 'attachment; filename="=?UTF-8?Q?Zeugnis_Sekundarschule_Fr=C3?=\n =?UTF-8?Q?=BChling.pdf?="')),
    ),
)
mail(
    "gmail_forwarded_inline",
    msg(
        head(**{"from": "Lea Muster <lea.muster@example.com>", "subject": "Fwd: Ihre Bewerbung"}),
        'multipart/alternative; boundary="f"',
        multi(
            "f",
            plain("---------- Forwarded message ---------\nVon: Personal <hr@alpenwerk.example.com>\nDate: Do., 15. Okt. 2026\nSubject: Ihre Bewerbung\n\nGuten Tag"),
            htmlpart("<div>---------- Forwarded message ---------</div>"),
        ),
    ),
)
mail(
    "gmail_html_only_base64",
    msg(
        head("List-Unsubscribe: <mailto:u@lehrstellen.example.com>"),
        'text/html; charset="UTF-8"',
        "",
    ).replace("Content-Type:", "Content-Transfer-Encoding: base64\r\nContent-Type:")
    + b64(
        (
            "<!DOCTYPE html><html><head><title>Neue Stellen &amp; mehr</title><style>a{color:red}</style></head><body>"
            "<h1>3 neue Lehrstellen</h1><table><tr><td><a href='https://lehrstellen.example.com/1?a=1&b=2'>Polymech (m/w)</a></td></tr>"
            '<tr><td><a href="https://lehrstellen.example.com/2">Kauffrau</a></td></tr></table><ul><li>eins<li>zwei</ul>'
            "<script>var x = '<p>nein</p>';</script><p>Gr&uuml;sse &ndash; Ihr Team &#128640;</p></body></html>"
        ).encode()
    ),
)
mail(
    "gmail_large_group_of_recipients",
    msg(
        head(**{"to": "Klasse 3b: lea@example.ch, noah@example.ch;, bewerbungen+abcd@example.ch"}, message_id="<g@example.com>"),
        "text/plain; charset=utf-8",
        "Hallo zusammen",
    ),
)
mail(
    "gmail_message_external_body_and_delivery_status",
    msg(
        head(**{"subject": "Delivery Status Notification (Failure)", "from": "Mail Delivery Subsystem <mailer-daemon@example.com>"}),
        'multipart/report; report-type=delivery-status; boundary="r"',
        multi(
            "r",
            plain("Die Nachricht konnte nicht zugestellt werden."),
            part(["Content-Type: message/delivery-status"], "Reporting-MTA: dns; mx.example.com\n\nFinal-Recipient: rfc822; hr@alpenwerk.example.com\nAction: failed\n"),
            part(["Content-Type: message/rfc822"], part(["From: lea@example.ch", "To: hr@alpenwerk.example.com", "Subject: Bewerbung"], "Guten Tag\n")),
        ),
    ),
)

# --- Apple Mail ------------------------------------------------------------------------------------------------------

mail(
    "apple_mixed_alternative_with_pdf_between",
    crlf(
        part(
            [
                "From: Noah Beispiel <noah@example.com>",
                'Content-Type: multipart/alternative;\n boundary="Apple-Mail=_A1B2"',
                "Mime-Version: 1.0 (Mac OS X Mail 16.0 \\(3826.200\\))",
                "Subject: =?utf-8?Q?Bewerbung_als_Forstwart_=F0=9F=8C=B2?=",
                "Message-Id: <1F2E3D4C-0000-1111-2222-333344445555@example.com>",
                "Date: Sun, 1 Nov 2026 10:00:00 +0100",
                "To: hr@waldhof.example.com",
                "Bcc: bewerbungen+abcd@example.ch",
                "X-Mailer: Apple Mail (2.3826.200)",
            ],
            multi(
                "Apple-Mail=_A1B2",
                part(["Content-Transfer-Encoding: quoted-printable", "Content-Type: text/plain;\n\tcharset=utf-8"], "Guten Tag\n\nim Anhang=E2=80=A8mein Dossier.\n"),
                part(
                    ['Content-Type: multipart/mixed;\n boundary="Apple-Mail=_C3D4"'],
                    multi(
                        "Apple-Mail=_C3D4",
                        htmlpart("<html><body>Guten Tag</body></html>"),
                        attached("application/pdf;\n\tx-unix-mode=0644;\n\tname=\"Dossier.pdf\"", PDF, "inline;\n\tfilename=Dossier.pdf"),
                        htmlpart("<html><body>mein Dossier</body></html>"),
                    ),
                ),
            ),
        ),
    ),
    envelope_to="Bewerbungen+ABCD@example.ch",
)
mail(
    "apple_attachment_nfd_name",
    msg(
        head(),
        'multipart/mixed; boundary="Apple-Mail=_x"',
        multi(
            "Apple-Mail=_x",
            plain(),
            attached("application/pdf; x-unix-mode=0644;\n name*=utf-8''U%CC%88bersicht.pdf", PDF, "attachment;\n\tfilename*=utf-8''U%CC%88bersicht.pdf"),
        ),
    ),
)
mail(
    "apple_html_with_related_pictures",
    msg(
        head(),
        'multipart/alternative; boundary="a"',
        multi(
            "a",
            plain("nur Text"),
            part(
                ['Content-Type: multipart/related; type="text/html"; boundary="r"'],
                multi("r", htmlpart('<img src="cid:1">'), attached("image/png", PNG, "inline; filename=bild.png", ["Content-Id: <1>"])),
            ),
        ),
    ),
)
mail(
    "apple_related_top_level_with_start",
    msg(
        head(),
        'multipart/related; boundary="r"; start="<haupt>"',
        multi(
            "r",
            attached("image/png", PNG, 'inline; filename="vorher.png"', ["Content-ID: <bild>"]),
            part(['Content-Type: text/html; charset="utf-8"', "Content-ID: <haupt>"], '<p>Hallo <a href=" https://example.com/x ">x</a></p>'),
            attached("application/pdf", PDF, 'inline; filename="nach.pdf"'),
        ),
    ),
)
mail(
    "apple_related_start_not_found",
    msg(
        head(),
        'multipart/related; boundary="r"; start="<fehlt>"',
        multi("r", htmlpart(), attached("image/png", PNG, "inline")),
    ),
)
mail(
    "apple_forwarded_as_attachment_nested_multipart",
    msg(
        head(**{"subject": "Fwd: Unterlagen"}),
        'multipart/mixed; boundary="o"',
        multi(
            "o",
            plain("Anbei"),
            part(
                ["Content-Disposition: attachment;\n\tfilename*=utf-8''Unterlagen%20f%C3%BCr%20die%20Lehre.eml", "Content-Type: message/rfc822;\n\tx-unix-mode=0666"],
                part(
                    ["From: hr@waldhof.example.com", "Subject: Unterlagen", 'Content-Type: multipart/mixed; boundary="i"', "Date: Mon, 5 Oct 2026 08:00:00 +0200"],
                    multi("i", plain("innen"), attached("application/pdf", PDF, 'attachment; filename="innen.pdf"')),
                ),
            ),
        ),
    ),
)

# --- GMX and other webmail ------------------------------------------------------------------------------------------

mail(
    "gmx_latin1_8bit",
    crlf(
        part(
            [
                "MIME-Version: 1.0",
                "Message-ID: <trinity-abc-123@msvc-mesg-gmx001>",
                'From: "Hans M=C3=BCller" <hans.mueller@example.com>',
                "To: bewerbungen+abcd@example.ch",
                "Subject: Aw: =?ISO-8859-1?Q?R=FCckfrage?=",
                "Content-Type: text/plain; charset=ISO-8859-1",
                "Date: Mon, 2 Nov 2026 12:00:00 +0100",
                "Importance: normal",
                "Content-Transfer-Encoding: 8bit",
            ],
            "Grüezi, Käse und Brötli\n",
        )
    ).encode("latin-1"),
)
mail(
    "gmx_html_with_inline_and_attachment",
    msg(
        head(),
        'multipart/mixed;\n boundary="trinity-1"',
        multi(
            "trinity-1",
            part(['Content-Type: text/html; charset=UTF-8', "Content-Transfer-Encoding: quoted-printable"], '<html><head></head><body><div style=3D"font-family: Verdana;"><div>Hallo</div>\n<div>&nbsp;</div>\n<div>Gruss</div></div></body></html>\n'),
            attached("image/jpeg", b"\xff\xd8\xff\xe0JFIF\x00\xff\xd9", 'attachment; filename="Foto 1.jpg"'),
        ),
    ),
)
mail(
    "webmail_8bit_utf8_headers_raw",
    crlf(
        part(
            [
                "From: Büro Müller AG <büro@müller.example.com>",
                "To: Jürg <bewerbungen+abcd@example.ch>",
                "Subject: Grüße   aus\tZürich",
                "Date: 15 Oct 2026 09:30 +0200",
                "Content-Type: text/plain; charset=utf-8",
            ],
            "Grüße\n",
        )
    ),
)
mail(
    "webmail_latin1_headers_raw",
    crlf(part(["From: J\xfcrg <j@example.com>", "Subject: Gr\xfcsse", "Content-Type: application/pdf; name=\"J\xfcrg.pdf\""], "x")).encode("latin-1"),
)

# --- Bodies, charsets and transfer encodings ------------------------------------------------------------------------

mail("unix_line_ends", part(head(), "Zeile eins\nZeile zwei\n\n"))
mail("old_mac_line_ends", part(head('Content-Type: text/plain; charset=utf-8'), "eins\nzwei\n").replace("\n", "\r"))
mail("mixed_line_ends", "From: a@example.com\r\nTo: b@example.ch\nSubject: gemischt\rContent-Type: multipart/mixed; boundary=b\r\n\n--b\nContent-Type: text/plain\r\n\r\neins\n\r\n--b\r\nContent-Type: application/pdf\n\nzwei\r\r--b--\r")
mail("no_content_type", part(head(), "nur Text ohne Art\n"))
mail("no_charset_with_umlauts", crlf(part(head("Content-Type: text/plain"), "Grüße\n")))
mail("charset_utf8_broken", crlf(part(head("Content-Type: text/plain; charset=utf-8"), "a")).encode() + b"\xe2\x82 b \xff\xc3")
mail("charset_windows1252_every_byte", crlf(part(head("Content-Type: text/plain; charset=windows-1252"), "")).encode() + bytes(range(0x80, 0x100)))
mail("charset_alias_spellings", crlf(part(head('Content-Type: text/plain; charset="ISO_8859-15"'), "")).encode() + b"100 \xa4 \xbd")
mail("charset_utf16", crlf(part(head("Content-Type: text/plain; charset=utf-16", "Content-Transfer-Encoding: base64"), b64("Grüße aus Bern\r\nZeile".encode("utf-16")))))
mail("charset_iso2022jp_subject_and_body", crlf(part(head("Content-Type: text/plain; charset=iso-2022-jp", "Content-Transfer-Encoding: base64", subject="=?ISO-2022-JP?B?GyRCJDMkcyRLJEEkTxsoQg==?="), b64("こんにちは".encode("iso-2022-jp")))))
mail("charset_gb2312", crlf(part(head("Content-Type: text/plain; charset=gb2312", "Content-Transfer-Encoding: base64", subject="=?gb2312?B?xOO6ww==?="), b64("你好".encode("gb2312")))))
mail("unknown_charset", crlf(part(head("Content-Type: text/plain; charset=x-unbekannt"), "Hallo\n")))
mail("unknown_charset_browsers_know", crlf(part(head("Content-Type: text/plain; charset=x-user-defined"), "Hallo\n")))
mail("empty_charset", crlf(part(head('Content-Type: text/plain; charset=""'), "Hallo\n")))
mail("unknown_charset_in_html_only_part", msg(head(), 'multipart/alternative; boundary="a"', multi("a", plain("der Text"), htmlpart('<a href="https://example.com">x</a>', charset="x-unbekannt"))))
mail("unknown_charset_in_html_only_mail", crlf(part(head("Content-Type: text/html; charset=x-unbekannt"), "<p>x</p>")))
mail("unknown_charset_in_attached_text", msg(head(), 'multipart/mixed; boundary="m"', multi("m", plain(), attached("text/plain; charset=x-unbekannt", b"abc", 'attachment; filename="notiz.txt"'))))
mail("unknown_charset_in_encoded_word", crlf(part(head(subject="=?x-unbekannt?q?Gr=C3=BCsse?= =?utf-8?q?_und_mehr?=", **{"from": "=?x-nix?q?M=FCller?= <m@example.com>"}), "x")))
mail("base64_broken", crlf(part(head("Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: base64"), "SGFsbG8gV2Vs\ndA=\n")))
mail(
    "base64_odd_attachments",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            *[
                part(["Content-Type: application/octet-stream", f'Content-Disposition: attachment; filename="{i}"', "Content-Transfer-Encoding: BASE64"], body)
                for i, body in enumerate(["QUJD=RERF", "QUJDREV", "QUJDRE=", "QUJDR", "QU*JD\nRA", "====", "", "QQ==QQ==", "QUI==CD", "QUJ D\tRE U=   "])
            ],
        ),
    ),
)
mail(
    "quoted_printable_odd",
    crlf(part(head("Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: Quoted-Printable"), "a=\nb = c =3d =3D =ZZ ==41 trailing   \nweich=   \nx=\n=E2=82=AC =")),
)
mail(
    "cte_with_comment_and_uuencode",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            part(["Content-Type: text/plain", "Content-Transfer-Encoding: base64 (so sagt es)"], "SGFsbG8="),
            part(["Content-Type: application/octet-stream; name=a.dat", "Content-Disposition: attachment", "Content-Transfer-Encoding: x-uuencode"], "begin 644 a.dat\n#86)C\n`\nend\n"),
            part(["Content-Type: application/octet-stream", "Content-Disposition: attachment", "Content-Transfer-Encoding: unbekannt"], "roh =41"),
        ),
    ),
)
mail("body_of_white_space", crlf(part(head("Content-Type: text/plain; charset=utf-8", "Content-Transfer-Encoding: base64"), b64("\xa0\u2003 \x1c Text \u3000\r\n".encode()))))

# --- HTML as text ----------------------------------------------------------------------------------------------------

mail(
    "html_line_ends_and_blocks",
    crlf(part(head("Content-Type: text/html; charset=utf-8", "Content-Transfer-Encoding: base64"), b64("<p>eins\x0bzwei\x0cdrei\u2028vier\x1cfünf\x85sechs\u2029sieben</p><br/><br/><br><h2>acht</h2>\t  neun\n\n\n\n\nzehn<div></div><div></div><p>&nbsp;</p>elf".encode()))),
)
mail(
    "html_broken",
    crlf(part(head("Content-Type: text/html; charset=utf-8"), "<P CLASS=a>A &amp B &copyright &lt <3 </ <! x> <!-- c --> <?pi?> <![CDATA[y]]> <a HREF=https://example.com/a?x=1&copy=2&amp;y=3 href='https://example.com/b'>b</a> <a href>leer</a> <a href=''>auch</a> </p\n> ende <textarea>&lt;p&gt;<p></textarea> <title>t &amp; u</title> <xmp><b>&amp;</b></xmp> <noscript><p>ns</p></noscript> <script/> nach <style/> auch <a href=\"x")),
)
mail("html_unclosed_script", crlf(part(head("Content-Type: text/html; charset=utf-8"), "<p>vor</p><script>alert(1)</p>")))
mail("html_ends_in_entity", crlf(part(head("Content-Type: text/html; charset=utf-8"), "Fragen &amp")))

# --- Headers --------------------------------------------------------------------------------------------------------

mail("no_message_id", crlf(part(head(message_id=None), "x")))
mail("message_id_empty", crlf(part(head(message_id=" "), "x")))
mail("message_id_without_brackets", crlf(part(head(message_id="kein-winkel@example.com  und mehr =?utf-8?q?=C3=BC?="), "x")))
mail("message_id_with_comment_and_rest", crlf(part(head(message_id="(vorher) <a.b@[10.0.0.1]> (nachher) Rest"), "x")))
mail("message_id_obsolete_left", crlf(part(head(message_id='<"ein name".x@example.com>'), "x")))
mail("no_date", crlf(part(head(date=None), "x")))
mail("date_words", crlf(part(head(date="gestern"), "x")))
mail("date_without_zone", crlf(part(head(date="Thu, 15 Oct 2026 09:30:00"), "x")))
mail("date_minus_zero", crlf(part(head(date="Thu, 15 Oct 2026 09:30:00 -0000"), "x")))
mail("date_named_zone_and_comment", crlf(part(head(date="Thursday, 15-Oct-26 09.30.00 EDT (Sommerzeit)"), "x")))
mail("date_no_such_day", crlf(part(head(date="Wed, 31 Feb 2027 09:30:00 +0100"), "x")))
mail("date_offset_of_a_day", crlf(part(head(date="Thu, 15 Oct 2026 09:30:00 +2400"), "x")))
mail("date_out_of_range_in_utc", crlf(part(head(date="31 Dec 9999 23:00:00 -0200"), "x")))
mail("date_named_zone", crlf(part(head(date="Thu, 15 Oct 2026 09:30:00 EDT"), "x")))
mail("second_from_header_unreadable", crlf(part(["From: a@example.com", "From:  x, : b@example.com;", "To: c@example.ch", "Subject: zwei Absender"], "x")))
mail("empty_text_in_unknown_charset", crlf(part(head("Content-Type: text/plain; charset=x-unbekannt"), "")))
mail("charset_with_nul", crlf(part(head('Content-Type: text/plain; charset="utf\x008"'), "x\n")))
mail("charset_after_rfc2231_in_broken_header", crlf(part(head("Content-Type: text/plain (; charset*=utf-8''utf-8"), "x\n")))
mail(
    "rfc2231_names_in_broken_headers",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            attached("application/pdf", b"eins", "attachment (kaputt; filename*=utf-8''Zeugnis%20M%C3%BCller.pdf"),
            attached("application/pdf", b"zwei", "attachment (x; filename*1*=%C3%BC.pdf; filename*0*=iso-8859-1''%FC"),
            attached("application/pdf (x; name*=x-nix''%FC.pdf", b"drei", "attachment"),
            attached("application/pdf", b"vier", "attachment; filename*=utf-8''M\xfcller%20%C3%BC.pdf"),
        ),
    ),
)
mail("header_block_ends_with_from_line", crlf(part([*head(), "From abc Thu Oct 15 09:30:00 2026"], "Text\n")))
mail("from_line_before_the_body_without_empty_line", crlf("\n".join([*head(), "From abc Thu Oct 15 09:30:00 2026", "kein Kopf", "Text", ""])))
mail(
    "uuencode_short_lines",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            *[
                part(["Content-Type: application/octet-stream", f'Content-Disposition: attachment; filename="{i}"', "Content-Transfer-Encoding: x-uuencode"], f"begin 644 a\n{body}\n")
                for i, body in enumerate(["#86\n)C\n`\nend", "#86)CXYZ\n`\nend", "#86)C\n\nend", "#86)C", "#86~C\n`\nend"])
            ],
        ),
    ),
)
mail(
    "several_recipient_headers",
    crlf(
        part(
            [
                "Delivered-To: Familie@example.ch",
                "X-Original-To: bewerbungen+abcd@example.ch",
                "From: a@example.com",
                "To: One@Example.com, two@example.com",
                "Cc: three@example.com",
                "To: four@example.com",
                "Cc: =?utf-8?q?F=C3=BCnf?= <five@example.com>",
                "Delivered-To: =?utf-8?q?Sechs?= <six@example.com>",
                "Subject: erste",
                "Subject: zweite",
                "From: b@example.com",
            ],
            "x",
        )
    ),
    envelope_to="  Envelope+XY@Example.ch ",
)
mail(
    "quoted_commas_and_groups",
    crlf(part(head(**{"to": '"Muster, Lea (3b)" <lea@example.ch>, Familie: "B, A" <a@example.ch>, b@example.ch;, undisclosed-recipients:;, Leer: ;', "from": '"Personal, Lehrlinge" <hr@alpenwerk.example.com>'}), "x")),
)
mail("from_two_addresses", crlf(part(head(**{"from": "a@example.com, b@example.com"}), "x")))
mail("from_name_looks_like_address", crlf(part(head(**{"from": "chef@alpenwerk.example.com <boese@example.com>"}), "x")))
mail("from_comment_and_route", crlf(part(head(**{"from": "(Chef) <@relay.example.com:chef@example.com> (ja)", "to": "lea@example.ch (Lea (die Kleine)), papa . muster @ example . ch"}), "x")))
mail("from_encoded_word_with_specials", crlf(part(head(**{"from": "=?utf-8?q?M=C3=BCller=2C_A=2E_=3Cfalsch=40example=2Ecom=3E?= <a.mueller@example.com>"}), "x")))
mail("from_encoded_address", crlf(part(head(**{"from": "=?utf-8?q?hr=40alpenwerk=2Eexample=2Ecom?="}), "x")))
mail("from_newline_in_encoded_name", crlf(part(head(**{"from": "=?utf-8?q?a=0Ab?= <a@example.com>"}), "x")))
mail("address_headers_broken", crlf(part(head(**{"from": "Kaputt <a@example.com", "to": "a@example.com b@example.com, <>, c@@example.com, d@[1.2.3.4], \"e f\"@example.com, ,g@example.com"}), "x")))
mail("to_unbalanced_parenthesis", crlf(part(head(**{"to": "a@example.com (offen, b@example.com"}), "x")))
mail(
    "encoded_words_in_odd_places",
    crlf(part(head(subject="Re:=?utf-8?q?ohne_Abstand?=und =?utf-8?q?mit?=  =?utf-8?b?IEx1ZWNrZQ?= =?utf-8?x?nix?= =?utf-8?q?=C3=A4?= =?utf-8*de?q?Sprache?= =?utf-8?q?offen"), "x")),
)
mail("folded_and_odd_header_lines", " fortsetzung ohne Anfang\r\nFrom: a@example.com\r\n: ohne Name\r\n weiter\r\nSubject:\r\n \r\n\tspät\r\n  gefaltet\r\nFrom abc Thu Oct 15\r\nTo:b@example.ch\r\n\r\nText")
mail("header_line_without_colon_ends_headers", "From: a@example.com\r\nSubject: x\r\nkein Kopf\r\nTo: b@example.ch\r\n\r\nText")

# --- Attachments and structure --------------------------------------------------------------------------------------

mail(
    "unnamed_attachments_of_ten_types",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            *[
                attached(t, f"Inhalt {t}".encode(), "attachment")
                for t in [
                    "application/pdf", "image/jpeg", "image/png", "text/plain", "text/html", "application/octet-stream",
                    "application/zip", "application/msword", "text/calendar", "application/x-nichts",
                    "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "text/xml", "audio/mpeg", "image/heic", "text/rtf", "IMAGE/TIFF",
                ]
            ],
        ),
    ),
)
mail("pdf_is_the_whole_mail", msg(head("Content-Disposition: attachment; filename=\"Scan.pdf\"", "Content-Transfer-Encoding: base64"), "application/pdf; name=Scan.pdf", b64(PDF)))
mail("picture_is_the_whole_mail_in_mixed", msg(head(), "multipart/mixed; boundary=m", multi("m", attached("image/jpeg", b"\xff\xd8", 'inline; filename="IMG_0001.jpg"'))))
mail(
    "second_text_parts_are_attachments",
    msg(head(), 'multipart/mixed; boundary="m"', multi("m", plain("erster"), plain("zweiter"), htmlpart("<p>drittes</p>"), htmlpart("<p>viertes</p>"), part(["Content-Type: text/enriched"], "fünftes"))),
)
mail(
    "attached_text_is_not_the_body",
    msg(head(), 'multipart/mixed; boundary="m"', multi("m", part(["Content-Type: text/plain", 'Content-Disposition: attachment; filename="a.txt"'], "nicht der Text"), htmlpart("<p>der Text</p>"))),
)
mail(
    "empty_file_names",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            attached('application/pdf; name="aus-dem-typ.pdf"', PDF, 'attachment; filename=""'),
            attached('application/pdf; name="aus-dem-typ.pdf"', PDF, "attachment"),
            attached("application/pdf", PDF, 'attachment; filename="   "'),
        ),
    ),
)
mail(
    "file_names_badly_written",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            *[
                attached("application/pdf", PDF, d)
                for d in [
                    "attachment; filename=Lebenslauf Müller.pdf",
                    "attachment; filename=\"Zitat \\\"Eins\\\".pdf\"",
                    "attachment; filename=\"a;b.pdf\"; size=3",
                    "attachment; filename=\"offen.pdf",
                    "attachment; filename = \"abstand.pdf\" ",
                    "attachment; FileName=GROSS.PDF",
                    "attachment; filename=erst.pdf; filename=zweit.pdf",
                    "attachment; filename*=\"utf-8''in%20Zitat.pdf\"",
                    "attachment; filename*=x-unbekannt''a%FCb.pdf",
                    "attachment; filename*=ohne-zeichensatz.pdf",
                    "attachment; filename*1=ende.pdf; filename*0=anfang_",
                    "attachment; filename*=utf-8''kaputt%C3%28.pdf",
                    "attachment; filename=../../etc/passwd",
                    "attachment; filename=\"C:\\\\Users\\\\Lea\\\\cv.pdf\"",
                    "attachment; filename=(Kommentar) kommentiert.pdf (noch einer)",
                    "attachment;filename=it's.pdf",
                    "attachment; filename==?utf-8?q?ohne_Zitat?=.pdf",
                    "attachment filename=ohne-strichpunkt.pdf",
                    "ATTACHMENT ; filename=\"gross geschrieben.pdf\"",
                    "attachment; filename=\"Grüße.pdf\"",
                ]
            ],
        ),
    ),
)
mail(
    "content_types_badly_written",
    msg(
        head(),
        'multipart/mixed; boundary="m"',
        multi(
            "m",
            plain(),
            attached("application", b"1", "attachment"),
            attached("", b"2", "attachment"),
            attached("APPLICATION/PDF ;Name=x.pdf", b"3", "attachment"),
            attached("application/pdf name=ohne.pdf", b"4", "attachment"),
            attached("a/b/c", b"5", "attachment"),
            attached("image/png (ein Bild); name=b.png", b"6", None),
        ),
    ),
)
mail("missing_end_boundary", msg(head(), 'multipart/mixed; boundary="m"', multi("m", plain(), attached("application/pdf", PDF, 'attachment; filename="abgeschnitten.pdf"'), close=False)))
mail("ends_with_a_boundary", msg(head(), 'multipart/mixed; boundary="m"', multi("m", plain(), close=False) + "--m\n"))
mail("boundary_never_found", msg(head(), 'multipart/mixed; boundary="nie"', "kein Teil\n"))
mail("multipart_without_boundary", msg(head(), "multipart/mixed", "--x\nContent-Type: text/plain\n\na\n--x--\n"))
mail("end_boundary_only", msg(head(), 'multipart/mixed; boundary="m"', "davor\n--m--\ndanach\n"))
mail(
    "boundaries_odd",
    msg(
        head(),
        'multipart/mixed; boundary="gr enze"',
        "Vorwort\n--gr enze  \n\n\nText nach Leerzeile\n\n--gr enze\n--gr enze\nContent-Type: application/pdf\n\n--gr enzen ist keine\nx\n--gr enze-- \nNachwort\n--gr enze\nContent-Type: application/pdf\n\nzu spät\n",
    ),
)
mail(
    "nested_boundary_ends_at_the_outer_one",
    msg(
        head(),
        "multipart/mixed; boundary=a",
        multi(
            "a",
            part(["Content-Type: multipart/mixed; boundary=b"], "--b\nContent-Type: text/plain\n\ninnen ohne Ende"),
            part(["Content-Type: multipart/mixed; boundary=c"], "nie gefunden\n"),
            attached("application/pdf", PDF, 'attachment; filename="aussen.pdf"'),
        ),
    ),
)
mail(
    "digest",
    msg(head(), "multipart/digest; boundary=d", multi("d", "\n" + part(["From: x@example.com", "Subject: eins"], "a"), "\n" + part(["Subject: zwei"], "b"))),
)
mail(
    "signed_and_multipart_attachment",
    msg(
        head(),
        'multipart/signed; protocol="application/pkcs7-signature"; boundary="s"',
        multi(
            "s",
            part(["Content-Type: multipart/mixed; boundary=m"], multi("m", plain("signiert"), attached("application/pdf", PDF, 'attachment; filename="v.pdf"'))),
            attached('application/pkcs7-signature; name="smime.p7s"', b"0\x80\x06", 'attachment; filename="smime.p7s"'),
        ),
    ),
)
mail(
    "two_related_parts_in_mixed",
    msg(
        head(),
        "multipart/mixed; boundary=m",
        multi(
            "m",
            part(["Content-Type: multipart/related; boundary=r1"], multi("r1", htmlpart("<p>eins</p>"), attached("image/png", PNG, "inline"))),
            part(["Content-Type: multipart/related; boundary=r2"], multi("r2", htmlpart("<p>zwei</p>"))),
            part(["Content-Type: multipart/alternative; boundary=a2"], multi("a2", plain("drei"))),
        ),
    ),
)
mail("attached_eml_as_octet_stream", msg(head(), "multipart/mixed; boundary=m", multi("m", plain(), attached("application/octet-stream", b"Subject: x\r\n\r\ny", 'attachment; filename="weiter.eml"'))))
mail("headers_only", "From: a@example.com\r\nSubject: nur Kopf\r\nMessage-ID: <k@example.com>\r\n")
mail("text_only_no_headers", "nur ein Satz ohne Kopf")
mail("empty", "")
mail("white_space_only", "  \r\n\t\x0b\x0c\n")

# --- What Python makes of HTML (beyond the mails) -------------------------------------------------------------------

HTML = [
    "", "a", "<", "</", "</x", "<a", "<a href=", "<!", "<!-", "<!--", "<!-- x", "<!-->y", "<!--->y", "<!--x--!>y", "<?", "<!DOCTYPE", "<!doctype x>y", "<![CDATA[x",
    "&", "&a", "&#", "&#x", "&#65", "&#x41;", "&#0;x", "&#1;", "&#128;", "&#xD800;", "&#1114112;", "&#99999999999999999999;", "&notin;&notit;&ampx;&semi;&amp;amp;",
    "< p>a", "<p/>a</p/>b", "</>a", "</ p>a", "</p x='>'>a", "<p x='>'>a<p x=\">\">b<p x=>c<p x= >d", "<a x href=1 href = \"2\">", "<a/href=3>", "<a\nhref\n=\n'4'\n>",
    "<a href=\"&lt;&amp&ampx&amp=&#38;\">", "<ahref=no>", "<A HREF=' 5 '>x</A>", "<script>a</scripts></SCRIPT >b", "<style>a</style x>b", "<plaintext><p>a</plaintext>", "<textarea></p></textarea>b",
    "<title><a href=no></title><a href=yes>", "<iframe><p>&amp;</iframe>z", "<p>a</P>b<BR>c<li>d</li>e<tr>f<h6>g</h6>h<h7>i", "x < y > z", "a<b c d=e/>f", "<div\x0bx>a", "<p\x00>a", "<\xe4>b</\xe4>",
    "a\r\nb\rc\nd", "  lead <p>  </p>  trail  ", "<br />\n<br\t/>", "<a href='a' / >", "<a =x href=6>", "<a \"q\" href=7>", "< <<p>>", "&;&#;&#x;& amp;",
]


def parsed(raw, envelope_to):
    try:
        return mailparse.parse(raw, envelope_to)
    except mailparse.MailParseError as exc:
        return exc


def case(name, raw, envelope_to):
    out = {"name": name, "raw": base64.b64encode(raw).decode(), "envelope_to": envelope_to or ""}
    result = parsed(raw, envelope_to)
    if isinstance(result, Exception):
        return out | {"error": str(result)}
    attachments = []
    for a in result.attachments:
        entry = {"filename": a.filename, "content_type": a.content_type}
        if a.content_type == "message/rfc822":
            # Python writes an attached mail anew; what it says is compared, not its bytes
            inner = parsed(a.content, None)
            entry["mail"] = {"from": inner.from_addr, "to": inner.to_addrs, "subject": inner.subject, "body": inner.body_text.replace("\r\n", "\n"), "attachments": [x.filename for x in inner.attachments]}
        else:
            entry["sha256"] = hashlib.sha256(a.content).hexdigest()
        attachments.append(entry)
    return out | {
        "message_id": result.message_id,
        "from": result.from_addr,
        "to": result.to_addrs,
        "recipients": result.recipients,
        "subject": result.subject,
        "body": result.body_text,
        "date": result.date.isoformat() if result.date else None,
        "attachments": attachments,
        "links": result.html_links,
    }


def write_json(path, sections):
    out = []
    for name, cases in sections.items():
        lines = ",\n".join("    " + json.dumps(c, allow_nan=False) for c in cases)
        out.append(f"  {json.dumps(name)}: [\n{lines}\n  ]")
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("{\n" + ",\n".join(out) + "\n}\n")


def go_string(text):
    return '"' + "".join(c if " " <= c < "\x7f" and c not in '"\\' else f"\\U{ord(c):08x}" for c in text) + '"'


GENERATED = "// Code generated by scripts/mail-values.py from Python {}; DO NOT EDIT.\n\n".format("%d.%d" % sys.version_info[:2])

# The single-byte charsets mails are written in; a charset Python has and this list doesn't makes a mail unreadable
SINGLE_BYTE = (
    [f"iso8859_{i}" for i in range(1, 17) if i != 12]
    + [f"cp{i}" for i in range(1250, 1259)]
    + ["latin_1", "tis_620", "cp437", "cp850", "cp852", "cp858", "cp866", "cp874", "koi8_r", "koi8_u", "mac_roman"]
)
# Read by code of their own
OTHER = ["ascii", "utf_8", "utf_8_sig", "utf_16", "utf_16_le", "utf_16_be", "utf_32", "utf_32_le", "utf_32_be", "gbk",
         "gb2312", "gb18030", "big5", "shift_jis", "cp932", "euc_jp", "euc_kr", "cp949", "iso2022_jp"]


def codec_tables():
    supported = set(SINGLE_BYTE) | set(OTHER)
    names = {name: name for name in supported}
    # An alias goes before a module of the same name, as in encodings.search_function
    for alias, module in encodings.aliases.aliases.items():
        if module in supported:
            names[alias] = module
        else:
            names.pop(alias, None)
    lines = "".join(f"\t{go_string(k)}: {go_string(v)},\n" for k, v in sorted(names.items()))
    tables = ""
    for codec in SINGLE_BYTE:
        upper = bytes(range(0x80, 0x100)).decode(codec, "replace")
        assert bytes(range(0x80)).decode(codec) == bytes(range(0x80)).decode("ascii") and len(upper) == 128
        tables += f"\t{go_string(codec)}: {go_string(upper)},\n"
    return (
        GENERATED + "package mail\n\n"
        "// codecNames are Python's names (normalised) of the charsets read here, by the codec they stand for.\n"
        f"var codecNames = map[string]string{{\n{lines}}}\n\n"
        "// singleByte are the characters of the bytes 0x80 to 0xFF, U+FFFD where the charset has none.\n"
        f"var singleByte = map[string]string{{\n{tables}}}\n"
    )


def entity_table():
    legacy = sorted(k for k in html.entities.html5 if not k.endswith(";"))
    lines = "".join(f"\t{go_string(k)}: true,\n" for k in legacy)
    return (
        GENERATED + "package mail\n\n"
        "// legacyEntities are the HTML character references that count without their \";\".\n"
        f"var legacyEntities = map[string]bool{{\n{lines}}}\n"
    )


def mimetype_table():
    types = mimetypes.MimeTypes(filenames=())
    lines = "".join(f"\t{go_string(t)}: {go_string(exts[0])},\n" for t, exts in sorted(types.types_map_inv[True].items()) if exts)
    return (
        GENERATED + "package mailparse\n\n"
        "// extensions is mimetypes.guess_extension of Python's built-in table (no /etc/mime.types, as in the image).\n"
        f"var extensions = map[string]string{{\n{lines}}}\n"
    )


# Names as mails write them, and some Python knows that browsers don't and the other way round
CHARSET_NAMES = [
    "utf-8", "UTF-8", "utf8", "UTF_8", "us-ascii", "US-ASCII", "ascii", "ansi_x3.4-1968", "646", "iso-8859-1",
    "ISO-8859-1", "iso8859-1", "latin1", "latin-1", "l1", "cp819", "iso-8859-2", "iso-8859-15", "latin9", "latin-9",
    "windows-1250", "windows-1252", "Windows-1252", "cp1252", "cp-1252", "x-cp1252", "ks_c_5601-1987", "gb2312",
    "gbk", "gb18030", "big5", "shift_jis", "shift-jis", "x-sjis", "euc-kr", "euc-jp", "iso-2022-jp", "koi8-r",
    "koi8-u", "macintosh", "x-mac-roman", "mac_roman", "ibm850", "cp850", "850", "tis-620", "windows-874", "cp874",
    "iso-8859-8-i", "unicode-1-1-utf-8", "x-user-defined", "unknown-8bit", "default", "utf-16", "utf-16le",
    "utf-16be", "utf-32", "utf-8-sig", "'utf-8'", "utf-8 ", " utf-8", "utf--8", "charset", "", "base64", "rot13",
    "iso.8859.1", "iso_8859_1:1987", "csisolatin1",
]


def charset_cases():
    out = []
    for name in CHARSET_NAMES:
        data = b"Az \xe4\xf6\x80\x93" if "16" not in name and "32" not in name else "Az ä".encode(name)
        try:
            out.append({"name": name, "in": base64.b64encode(data).decode(), "out": data.decode(name, "replace")})
        except (LookupError, ValueError):
            out.append({"name": name, "in": base64.b64encode(data).decode(), "unknown": True})
    # Every byte of every single-byte charset read here
    for name in SINGLE_BYTE:
        data = bytes(range(256))
        out.append({"name": name, "in": base64.b64encode(data).decode(), "out": data.decode(name, "replace")})
    return out


def transfer_cases():
    """Short texts of the signs that matter to a transfer encoding, and what the email package makes of them: all of up
    to three signs, and longer ones drawn at random (the same on every run)."""
    random_ = random.Random(1)
    out = []
    for cte, signs in (("base64", "QR= \n*"), ("quoted-printable", "=4\n\rAz ")):
        words = {"".join(w) for n in range(4) for w in itertools.product(signs, repeat=n)}
        words |= {"".join(random_.choices(signs, k=random_.randint(4, 16))) for _ in range(1500)}
        for word in sorted(words):
            message = email.message_from_bytes(b"Content-Transfer-Encoding: " + cte.encode() + b"\n\n" + word.encode(), policy=policy.default)
            out.append([cte, word, base64.b64encode(message.get_payload(decode=True)).decode()])
    return out


def html_cases():
    out = []
    for text in HTML:
        collector = mailparse._LinkCollector()
        collector.feed(text)
        collector.close()
        out.append({"html": text, "text": mailparse.html_to_text(text), "links": collector.links})
    return out


if __name__ == "__main__":
    assert len({name for name, _, _ in MAILS}) == len(MAILS)
    write_json(INTERNAL / "mailparse" / "testdata" / "mails.json", {"mails": [case(*m) for m in MAILS]})
    entities = [{"in": s, "out": html.unescape(s)} for k in sorted(html.entities.html5) for s in (f"&{k}", f"&{k}x=")]
    write_json(INTERNAL / "mailparse" / "testdata" / "html.json", {"html": html_cases()})
    write_json(INTERNAL / "mail" / "testdata" / "python.json", {"entities": entities, "charsets": charset_cases()})
    lines = ",\n".join(json.dumps(c, separators=(",", ":")) for c in transfer_cases())
    (INTERNAL / "mail" / "testdata" / "transfer.json").write_text("[\n" + lines + "\n]\n")
    (INTERNAL / "mail").mkdir(exist_ok=True)
    (INTERNAL / "mail" / "codecs_table.go").write_text(codec_tables())
    (INTERNAL / "mail" / "entities_table.go").write_text(entity_table())
    (INTERNAL / "mailparse" / "mimetypes_table.go").write_text(mimetype_table())
    print(len(MAILS), "mails,", len(HTML), "HTML snippets")

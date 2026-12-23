#!/usr/bin/env bash
# The memory both backends use, measured the same way: each in its own image with docker-compose.yml's settings, on a
# fresh database with invented data, at rest, and during and 30 s after a 25 MB upload, a 20 MB mail, a dossier with ten
# 12-megapixel photos and the export.
#   scripts/measure-memory.sh
# Per step, in MiB: "own" is the container's cgroup: anonymous memory and swap (memory.stat anon + memory.swap.current),
# also of qpdf's short processes; "cgroup" is memory.current, which counts the file cache the kernel can take back, too;
# "RSS" is the app's own process (VmRSS + VmSwap; "mapped files" is the part of it that is the code of the program and
# its libraries, which the kernel can drop and read again). "most" is the highest during the step, sampled
# every 10 ms. The Go backend runs with GOMEMLIMIT=64MiB, which docker-compose.yml is to set at the switch. The two are
# measured side by side (memory is counted per container; the times are only a hint).
# PYTHON, PY_IMAGE, GO_IMAGE, KEEP: see scripts/proof-setup.sh. Needs openssl and cgroup v2.
# From the budget's backend-go, c6e67bc.
set -euo pipefail

prefix="family-jobs-proof-mem-$$" net=2
# shellcheck source=scripts/proof-setup.sh
source "$(dirname "${BASH_SOURCE[0]}")/proof-setup.sh"

PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$root/scripts:$root/tests" "$python" -u - "$prefix" "$tmp" "$py_image" "$go_image" <<'PY'
import io
import sys
import threading
import time
from pathlib import Path

from PIL import Image

from contract_stack import INBOUND, Stack, docker
from mails import build_mail

prefix, tmp, py_image, go_image = sys.argv[1:5]
tmp = Path(tmp)
MB = 1024 * 1024
stack = Stack(prefix, prefix, tmp, py_image, go_image)
stack.ctl("add", name="Anna", role="PARENT", access=1, id=1)


def photo(seed):
    """12 megapixels, of a camera's kind: noise over a gradient."""
    image = Image.merge("RGB", (Image.effect_noise((4000, 3000), 30 + seed),
                                Image.linear_gradient("L").resize((4000, 3000)), Image.effect_noise((4000, 3000), 20)))
    out = io.BytesIO()
    image.save(out, "JPEG", quality=88)
    return out.getvalue()


photos = [photo(i) for i in range(10)]
upload = b"%PDF-1.4\n" + bytes(range(256)) * (25 * MB // 256)
upload = upload[: 25 * MB]
mail = build_mail(to="bewerbungen@example.ch", sender="hr@beispiel.example.com",
                  attachments=[("gross.pdf", upload[: 14 * MB + 600_000], "application/pdf")])
print(f"upload {len(upload) / MB:.1f} MiB, mail {len(mail) / MB:.1f} MiB, photos {len(photos)} of 4000x3000, "
      f"{sum(map(len, photos)) / MB:.1f} MiB together")


class Memory:
    def __init__(self, name):
        self.pid = docker("inspect", "-f", "{{.State.Pid}}", name).stdout.strip()
        path = Path(f"/proc/{self.pid}/cgroup").read_text().strip().split("::")[1]
        self.group = Path("/sys/fs/cgroup" + path)
        self.peak = [0, 0, 0, 0]
        self.on = True
        self.thread = threading.Thread(target=self.sample, daemon=True)
        self.thread.start()

    def number(self, file):
        try:
            return int((self.group / file).read_text())
        except OSError:
            return 0

    def now(self):
        stat = dict(line.split() for line in (self.group / "memory.stat").read_text().splitlines())
        status = dict(line.split(":", 1) for line in Path(f"/proc/{self.pid}/status").read_text().splitlines())
        rss = sum(int(status.get(key, "0 kB").split()[0]) for key in ("VmRSS", "VmSwap")) / 1024
        mapped = int(status.get("RssFile", "0 kB").split()[0]) / 1024
        return [(int(stat["anon"]) + self.number("memory.swap.current")) / MB, self.number("memory.current") / MB, rss,
                mapped]

    def sample(self):
        while self.on:
            self.peak = [max(a, b) for a, b in zip(self.peak, self.now())]
            time.sleep(0.01)


def measure(side, out):
    stack.start(side, tmp / f"data-{side}")
    memory = Memory(stack.names[side])

    def show(when, most=False, took=None):
        now = memory.now()
        line = f"  {when:<38} own {now[0]:6.1f}  cgroup {now[1]:6.1f}  RSS {now[2]:6.1f} (mapped files {now[3]:5.1f})"
        if most:
            line += "   most: own {:.1f}, cgroup {:.1f}, RSS {:.1f}".format(
                *(max(a, b) for a, b in zip(memory.peak, now)))
        out.append(line + (f"   ({took:.1f} s)" if took is not None else ""))

    def call(method, path, status=(200, 201, 204), **kw):
        head = {"Authorization": "Bearer tok-Anna", "X-Requested-With": "jobs", **kw.pop("headers", {})}
        answer = stack.http.request(method, stack.base[side] + path, headers=head, **kw)
        if answer.status_code not in status:
            raise SystemExit(f"{side} {method} {path}: {answer.status_code} {answer.text[:300]}")
        return answer

    time.sleep(10)
    show("at rest, fresh start")
    call("PATCH", "/api/me", json={"email": "anna@example.ch"})
    application = call("POST", "/api/applications", json={"company": "Beispiel"}).json()["id"]
    show("after a login")

    def step(what, work):
        memory.peak = [0, 0, 0, 0]
        began = time.monotonic()
        work()
        show(f"{what}: right after", most=True, took=time.monotonic() - began)
        time.sleep(30)
        show(f"{what}: 30 s later")

    step("25 MB upload", lambda: call("POST", f"/api/applications/{application}/events",
                                     data={"type": "sent", "occurred_at": "2026-10-01"},
                                     files=[("files", ("gross.pdf", upload, "application/pdf"))]))
    step("20 MB mail", lambda: call("POST", "/api/inbound", content=mail, headers={"X-Inbound-Secret": INBOUND}))
    for i, data in enumerate(photos):
        call("POST", "/api/documents", data={"category": "other", "title": f"Foto {i}"},
             files=[("file", (f"{i}.jpg", data, "image/jpeg"))])
    time.sleep(10)
    show("ten photos uploaded, 10 s later")

    def dossier():
        preview = call("GET", "/api/documents/dossier").json()
        if preview["pages"] != 10:
            raise SystemExit(f"{side}: the dossier has {preview['pages']} pages: {preview['skipped']}")
        made = call("GET", "/api/documents/dossier.pdf")
        out.append(f"  (the dossier: {len(made.content) / MB:.1f} MiB)")

    step("dossier of ten photos (preview, PDF)", dossier)
    step("export", lambda: out.append(f"  (the export: {len(call('GET', '/api/export').content) / MB:.1f} MiB)"))
    memory.on = False
    memory.thread.join()
    state = docker("inspect", "-f", "{{.State.OOMKilled}} {{.State.Running}}", stack.names[side]).stdout.strip()
    out.append(f"  OOM killed, running: {state}")
    stack.stop(side)


results, failed = {"py": [], "go": []}, []


def run(side):
    try:
        measure(side, results[side])
    except BaseException as error:
        failed.append(f"{side}: {error!r}")


threads = [threading.Thread(target=run, args=(side,)) for side in results]
for thread in threads:
    thread.start()
for thread in threads:
    thread.join()
for side, title in (("py", "Python"), ("go", "Go, GOMEMLIMIT=64MiB")):
    print(title)
    print("\n".join(results[side]))
stack.stop_all()
if failed:
    sys.exit("\n".join(failed))
PY

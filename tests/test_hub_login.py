"""Logging in through the family hub, and the people the hub gives the app (spec 2026-10-30). Invented people."""

import sqlite3
import threading
import time

import fake_hub
from app import hub as hub_client
from helpers import ADMIN, bearer, create_user, login, remove_from_hub
from mails import INBOUND_SECRET, build_mail, post_mail
from sqlalchemy import create_engine

from app import database, hub_people, models, reminders, upgrade


def me(client, headers=None):
    return client.get("/api/me", headers=headers)


def row(name):
    with database.SessionLocal() as db:
        return db.query(models.User).filter(models.User.name == name).one()


# Logging in


def test_no_login_401(client):
    response = me(client)
    assert response.status_code == 401 and response.json()["detail"] == "not_logged_in"


def test_unknown_token_401(client):
    assert me(client, bearer("tok-nobody")).status_code == 401


def test_cookie_login_needs_the_header_for_changes(client):
    client.cookies.set("hub_session", fake_hub.token(ADMIN))
    assert me(client).json()["name"] == ADMIN
    refused = client.post("/api/applications", json={"company": "Migros"})
    assert refused.status_code == 403 and refused.json()["detail"] == "csrf"
    allowed = client.post("/api/applications", json={"company": "Migros"}, headers={"X-Requested-With": "jobs"})
    assert allowed.status_code == 201


def test_no_access_403(client, family_hub):
    family_hub.add("Max", "PARENT", access=False)
    response = me(client, bearer(fake_hub.token("Max")))
    assert response.status_code == 403 and response.json()["detail"] == "no_access"


def test_hub_down_503(client, family_hub):
    family_hub.down = True
    response = me(client, bearer(fake_hub.token(ADMIN)))
    assert response.status_code == 503 and response.json()["detail"] == "hub_unavailable"


def test_no_hub_login_through_the_tunnel(client):
    # Through the tunnel a hub token can only be a stolen home login: only Cloudflare Access's login counts there
    response = me(client, {**bearer(fake_hub.token(ADMIN)), "Cf-Connecting-Ip": "203.0.113.7"})
    assert response.status_code == 401


# From outside (through the Cloudflare tunnel) the Cloudflare Access login counts, passed on to the hub (2026-10-30)
OUTSIDE = {"Cf-Connecting-Ip": "203.0.113.7"}


def outside(name=ADMIN, **extra):
    return {**OUTSIDE, "Cf-Access-Jwt-Assertion": fake_hub.cloudflare_token(name), **extra}


def test_cloudflare_login_from_outside(client):
    found = me(client, outside())
    assert found.status_code == 200 and found.json()["name"] == ADMIN


def test_changes_from_outside_need_the_header(client):
    refused = client.post("/api/applications", json={"company": "Migros"}, headers=outside())
    assert refused.status_code == 403 and refused.json()["detail"] == "csrf"
    headers = outside(**{"X-Requested-With": "jobs"})
    allowed = client.post("/api/applications", json={"company": "Migros"}, headers=headers)
    assert allowed.status_code == 201


def test_unknown_to_the_hub_from_outside(client):
    response = me(client, outside("Nobody"))
    assert response.status_code == 403 and response.json()["detail"] == "no_access"


def test_logout_from_outside_is_cloudflares(client, monkeypatch):
    monkeypatch.setenv("HUB_PUBLIC_URL", "https://home.local.example.ch")
    assert client.get("/api/hub", headers=OUTSIDE).json()["logout_url"] == "/cdn-cgi/access/logout"


def test_hub_login_url(client, monkeypatch):
    monkeypatch.setenv("HUB_PUBLIC_URL", "https://home.local.example.ch")
    assert client.get("/api/hub").json() == {
        "login_url": "https://home.local.example.ch",
        "logout_url": "https://home.local.example.ch/logout",
    }


def test_removed_endpoints(client):
    headers = login(client)
    admin_id = me(client, headers).json()["id"]
    assert client.post("/api/token", json={"name": ADMIN, "pin": "1234"}).status_code in (404, 405)
    assert client.get("/api/users/public").status_code in (404, 405)
    assert client.post("/api/users", json={"name": "X", "pin": "1234"}, headers=headers).status_code in (404, 405)
    assert client.post("/api/me/pin", json={"current_pin": "1", "new_pin": "2"}, headers=headers).status_code in (
        404,
        405,
    )
    assert client.post(f"/api/users/{admin_id}/pin", json={"pin": "9999"}, headers=headers).status_code in (404, 405)


def test_own_email_and_reminders(client, admin_headers):
    response = client.patch(
        "/api/me", json={"email": " Papa@Example.CH ", "wants_reminders": True}, headers=admin_headers
    )
    assert response.status_code == 200
    assert (response.json()["email"], response.json()["wants_reminders"]) == ("papa@example.ch", True)
    assert client.patch("/api/me", json={"email": ""}, headers=admin_headers).json()["email"] is None
    assert client.patch("/api/me", json={"email": "keine-adresse"}, headers=admin_headers).status_code == 422


# The people from the hub: a parent there is admin here


def test_existing_admin_linked_at_the_switch(client, family_hub):
    before = row(ADMIN)
    assert before.hub_id is None
    login(client)
    after = row(ADMIN)
    assert (after.id, after.hub_id) == (before.id, family_hub.people[ADMIN].id)


def test_linking_needs_the_matching_role(client, family_hub):
    with database.SessionLocal() as db:
        db.add(models.User(name="Sohn", is_admin=False))
        db.add(models.User(name="Mama", is_admin=False))
        db.commit()
    family_hub.add("Sohn", "CHILD")
    # The hub calls Mama a parent: not the old non-admin row
    family_hub.add("Mama", "PARENT")
    login(client)
    assert row("Sohn").hub_id == family_hub.people["Sohn"].id
    with database.SessionLocal() as db:
        assert db.query(models.User).filter(models.User.hub_id.is_(None)).one().is_active is False


def test_old_rows_linked_by_name_only_at_the_switch(client, family_hub):
    with database.SessionLocal() as db:
        db.add(models.User(name="Beat", is_admin=False))
        db.commit()
    login(client)
    family_hub.add("Beat", "CHILD")
    login(client, "Beat")
    with database.SessionLocal() as db:
        rows = db.query(models.User).filter(models.User.name.like("Beat%")).all()
        assert len(rows) == 2 and {r.hub_id is None for r in rows} == {True, False}


def test_admin_follows_the_hub(client, family_hub):
    create_user(client, None, "Mama", is_admin=True)
    assert client.get("/api/users", headers=login(client, "Mama")).status_code == 200
    family_hub.set_role("Mama", "CHILD")
    assert client.get("/api/users", headers=login(client, "Mama")).status_code == 403


def test_names_and_admin_only_in_the_hub(client, admin_headers):
    sohn = create_user(client, None, "Sohn")
    refused = client.patch(f"/api/users/{sohn['id']}", json={"name": "Junior"}, headers=admin_headers)
    assert refused.status_code == 400 and refused.json()["detail"] == "from_hub"
    refused = client.patch(f"/api/users/{sohn['id']}", json={"is_admin": True}, headers=admin_headers)
    assert refused.status_code == 400 and refused.json()["detail"] == "from_hub"
    changed = client.patch(f"/api/users/{sohn['id']}", json={"email": "sohn@example.ch"}, headers=admin_headers)
    assert changed.status_code == 200 and changed.json()["email"] == "sohn@example.ch"


# E-mail addresses from the hub, when its tile for this app shares them (2026-10-30): one place to keep them


def test_addresses_come_from_the_hub_when_shared(client, family_hub):
    family_hub.share_email = True
    family_hub.emails[ADMIN] = "papa@example.ch"
    family_hub._changed()
    headers = login(client)
    found = me(client, headers).json()
    assert (found["email"], found["email_from_hub"]) == ("papa@example.ch", True)
    refused = client.patch("/api/me", json={"email": "other@example.ch"}, headers=headers)
    assert refused.status_code == 400 and refused.json()["detail"] == "from_hub"
    assert client.patch("/api/me", json={"wants_reminders": True}, headers=headers).status_code == 200


def test_no_address_in_the_hub_means_none_here(client, family_hub, admin_headers):
    client.patch("/api/me", json={"email": "alt@example.ch"}, headers=admin_headers)
    family_hub.share_email = True
    family_hub._changed()
    assert me(client, login(client)).json()["email"] is None


def test_without_sharing_the_app_keeps_its_own(client, admin_headers):
    client.patch("/api/me", json={"email": "papa@example.ch"}, headers=admin_headers)
    found = me(client, admin_headers).json()
    assert (found["email"], found["email_from_hub"]) == ("papa@example.ch", False)


# Removed in the hub: hidden with their data, until an admin deletes it


def test_removed_person_hidden_and_deleted(client, admin_headers):
    sohn = create_user(client, None, "Sohn")
    refused = client.delete(f"/api/users/{sohn['id']}", headers=admin_headers)
    assert refused.status_code == 409 and refused.json()["detail"] == "still_in_hub"
    remove_from_hub("Sohn")
    assert "Sohn" not in [u["name"] for u in client.get("/api/users", headers=admin_headers).json()]
    assert [u["name"] for u in client.get("/api/users/removed", headers=admin_headers).json()] == ["Sohn"]
    assert client.delete(f"/api/users/{sohn['id']}", headers=admin_headers).status_code == 204
    assert client.get("/api/users/removed", headers=admin_headers).json() == []


def test_the_people_list_asks_the_hub_now(client, family_hub, admin_headers):
    create_user(client, None, "Sohn")
    family_hub.access.discard("Sohn")  # changed in the hub, without the app hearing about it
    assert "Sohn" not in [u["name"] for u in client.get("/api/users", headers=admin_headers).json()]


def test_removed_person_gets_no_reminders(client, db, admin_headers):
    create_user(client, None, "Sohn", email="sohn@example.ch", wants_reminders=True)
    remove_from_hub("Sohn")
    client.get("/api/users", headers=admin_headers)
    assert "sohn@example.ch" not in reminders.recipients(db)


def test_suggestion_links_only_from_active_people(client, admin_headers, db, monkeypatch):
    monkeypatch.setenv("INBOUND_SECRET", INBOUND_SECRET)
    create_user(client, None, "Sohn", email="sohn@example.ch")
    remove_from_hub("Sohn")
    client.get("/api/users", headers=admin_headers)
    raw = build_mail(
        sender="Sohn <sohn@example.ch>", to="bewerbungen+vorschlag@example.ch", body="https://www.yousty.ch/x"
    )
    assert post_mail(client, raw).json()["status"] != "suggestions"
    assert db.query(models.Suggestion).count() == 0


# The database from before the hub gets the new columns on start


def test_upgrade_of_an_old_database(tmp_path):
    path = tmp_path / "old.db"
    with sqlite3.connect(path) as conn:
        conn.execute(
            "CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(50) NOT NULL UNIQUE,"
            " pin_hash VARCHAR NOT NULL, is_admin BOOLEAN NOT NULL, email VARCHAR(200),"
            " wants_reminders BOOLEAN NOT NULL, failed_logins INTEGER NOT NULL, locked_until DATETIME,"
            " created_at DATETIME NOT NULL)"
        )
        conn.execute(
            "INSERT INTO users (name, pin_hash, is_admin, email, wants_reminders, failed_logins, created_at)"
            " VALUES ('Papa', 'x', 1, 'papa@example.ch', 1, 0, '2026-10-01 10:00:00')"
        )
    engine = create_engine(f"sqlite:///{path}")
    upgrade.upgrade(engine)
    upgrade.upgrade(engine)  # a second start changes nothing
    with sqlite3.connect(path) as conn:
        columns = [r[1] for r in conn.execute("PRAGMA table_info(users)")]
        assert "pin_hash" not in columns and {"hub_id", "is_active", "email_from_hub", "theme"} <= set(columns)
        assert conn.execute("SELECT name, email, is_admin, is_active, hub_id FROM users").fetchall() == [
            ("Papa", "papa@example.ch", 1, 1, None)
        ]



def test_theme_follows_the_hub(client, family_hub):
    family_hub.add("Beat", "CHILD")
    assert me(client, login(client, "Beat")).json()["theme"] == "aurora"
    # Passed on as the hub sends it: the page decides what it can show
    family_hub.set_theme("Beat", "daely")
    assert me(client, login(client, "Beat")).json()["theme"] == "daely"

def test_missing_address_hint_points_to_the_hub(client, family_hub, db):
    from app import integrations
    from app.timeutil import utcnow

    create_user(client, None, "Sohn")
    remove_from_hub("Sohn")
    family_hub.share_email = True
    family_hub._changed()
    client.get("/api/users", headers=login(client))
    warnings = " ".join(integrations.status(db, utcnow())["inbound"]["warnings"])
    # Someone removed in the hub isn't listed; the address is added (and confirmed) in the hub
    assert "Ohne E-Mail-Adresse: Admin." in warnings and "Familien-Hub" in warnings and "Sohn" not in warnings


def test_outside_without_cloudflares_login(client):
    assert client.get("/api/me", headers=OUTSIDE).status_code == 401


def test_a_hub_cookie_beside_cloudflares_login_counts_for_nothing(client, family_hub):
    family_hub.add("Mia", "CHILD")
    client.cookies.set("hub_session", fake_hub.token("Mia"))
    assert client.get("/api/me", headers=outside()).json()["name"] == ADMIN
    assert client.get("/api/me", headers=outside(**bearer(fake_hub.token("Mia")))).json()["name"] == ADMIN
    client.cookies.clear()


def test_a_cloudflare_token_at_home_is_no_login(client):
    # Which login a request carries depends on where it came from, never on the token's text (security review
    # 2026-10-31): at home Cloudflare's token goes to the hub as a hub login, which it is not
    for text in (fake_hub.cloudflare_token(ADMIN), "cf:" + fake_hub.cloudflare_token(ADMIN)):
        assert client.get("/api/me", headers=bearer(text)).status_code == 401
        client.cookies.set("hub_session", text)
        assert client.get("/api/me").status_code == 401
        client.cookies.clear()


def test_the_people_list_from_outside_asks_the_hub_with_cloudflares_login(client, family_hub, monkeypatch):
    family_hub.add("Mia", "CHILD")
    asked = []
    ask = hub_client.client.fetch_people
    monkeypatch.setattr(hub_client.client, "fetch_people", lambda login: asked.append(login) or ask(login))
    found = client.get("/api/users", headers=outside(**bearer(fake_hub.token("Mia"))))
    assert found.status_code == 200 and "Mia" in [u["name"] for u in found.json()]
    assert asked and all(a.token == fake_hub.cloudflare_token(ADMIN) and a.outside_ip for a in asked)


def test_someone_unknown_outside_gets_in_once_the_hub_knows_them(client, family_hub):
    # A "not logged in" from outside may be a hub without Cloudflare's keys or a just-confirmed address: not kept
    assert client.get("/api/me", headers=outside("Mia")).status_code == 403
    family_hub.people["Mia"] = hub_client.HubPerson(id=99, name="Mia", role="CHILD", color=None, language="de")
    family_hub.access.add("Mia")
    assert client.get("/api/me", headers=outside("Mia")).status_code == 200


def test_changes_from_outside_need_the_header_for_uploads_and_deletes_too(client):
    upload = client.post(
        "/api/documents", files={"file": ("cv.pdf", b"%PDF", "application/pdf")}, data={"category": "cv"},
        headers=outside(),
    )
    assert upload.status_code == 403 and upload.json()["detail"] == "csrf"
    deleted = client.delete("/api/documents/1", headers=outside())
    assert deleted.status_code == 403 and deleted.json()["detail"] == "csrf"


# App integration review 2026-11-07: someone who only opens this app never opens the hub, which renews a login. In its
# last week the hub says so, and the page sends the browser through the hub once (frontend api.ts)
def test_a_login_in_its_last_week_is_renewed_through_the_hub(client, family_hub):
    assert "X-Hub-Renew" not in me(client, bearer(fake_hub.token(ADMIN))).headers
    family_hub.renewing.add(ADMIN)
    hub_client.client.forget()
    assert me(client, bearer(fake_hub.token(ADMIN))).headers["X-Hub-Renew"] == "1"
    # A login from outside is Cloudflare's: nothing for the hub to renew
    assert "X-Hub-Renew" not in me(client, outside()).headers


# App integration review 2026-11-07: a hub that stops answering just as someone's role changed is a 503, not an error
def test_hub_gone_while_the_role_changes(client, family_hub, monkeypatch):
    create_user(client, None, "Mama", is_admin=True)
    family_hub.set_role("Mama", "CHILD")
    hub_people.refresh(database.SessionLocal(), hub_client.Login(fake_hub.token(ADMIN)))

    def people_down(path, headers):
        if path.endswith("/people"):
            raise hub_client.HubUnavailable("down")
        return family_hub(path, headers)

    monkeypatch.setattr(hub_client.client, "transport", people_down)
    with database.SessionLocal() as db:
        db.query(models.User).filter(models.User.name == "Mama").update({"is_admin": True})
        db.commit()
    response = me(client, bearer(fake_hub.token("Mama")))
    assert response.status_code == 503 and response.json()["detail"] == "hub_unavailable"


# App integration review 2026-11-07 (as in the budget app): the first requests of someone given access come together;
# the one that finds another refreshing waits for it instead of answering "no access"
def test_a_new_persons_requests_at_the_same_moment(client, family_hub):
    family_hub.add("Mia", "CHILD")
    with hub_people._lock:
        hub_people._running = True

    def the_other_request():
        time.sleep(0.2)
        with database.SessionLocal() as db:
            hub_people._apply(db, hub_client.client.fetch_people(hub_client.Login(fake_hub.token("Mia"))))
        with hub_people._lock:
            hub_people._running = False
            hub_people._lock.notify_all()

    other = threading.Thread(target=the_other_request)
    other.start()
    try:
        assert me(client, bearer(fake_hub.token("Mia"))).status_code == 200
    finally:
        other.join()


# The person's look (light themes design 2026-11-29)

def test_theme_change_in_the_hub_is_seen_at_once(client, family_hub):
    # A person picks another look in the hub and comes back: the login is asked anew, but the people kept here are
    # younger than their refresh interval. Their stored theme must not win
    from dataclasses import replace

    headers = login(client)
    assert me(client, headers).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    hub_client.client.forget()
    assert me(client, headers).json()["theme"] == "pastel"


def test_a_look_that_differs_during_an_outage_keeps_the_person_in(client, family_hub):
    # The kept login (or its grace answer while the hub is down) can carry an older theme than the people kept here:
    # during an outage that must not turn into "hub can't be reached"
    headers = login(client)
    with database.SessionLocal() as db:
        db.query(models.User).filter(models.User.name == ADMIN).one().theme = "pastel"
        db.commit()
    family_hub.down = True
    response = me(client, headers)
    assert response.status_code == 200 and response.json()["theme"] == "pastel"


def test_a_look_the_kept_login_lags_behind_is_refreshed_once(client, family_hub, monkeypatch):
    # The people kept here already have the new theme, the login the client keeps (up to a minute, or its grace answer
    # during an outage) still the old one: one forced refresh can't settle that, so it isn't repeated on every request
    from dataclasses import replace

    headers = login(client)
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    with database.SessionLocal() as db:
        db.query(models.User).filter(models.User.name == ADMIN).one().theme = "pastel"
        db.commit()
    calls = []
    real = hub_client.client.fetch_people
    monkeypatch.setattr(hub_client.client, "fetch_people", lambda login_: calls.append(1) or real(login_))
    for _ in range(3):
        assert me(client, headers).status_code == 200
    assert len(calls) <= 1


def test_a_look_set_back_is_seen_at_once(client, family_hub):
    # A parent changes the look A to B in the hub: the login the person keeps still says A, one refresh is forced.
    # When they pick A again themselves, that must be forced anew, not mistaken for the old A
    from dataclasses import replace

    headers = login(client)
    assert me(client, headers).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    with database.SessionLocal() as db:
        db.query(models.User).filter(models.User.name == ADMIN).one().theme = "pastel"
        db.commit()
    assert me(client, headers).status_code == 200  # kept login lags: forced once
    hub_client.client.forget()
    assert me(client, headers).json()["theme"] == "pastel"  # login and people agree
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="aurora")
    hub_client.client.forget()
    assert me(client, headers).json()["theme"] == "aurora"


def test_a_skipped_forced_refresh_is_tried_again(client, family_hub, monkeypatch):
    # Another refresh was running and may have fetched the people from before the change: the skipped, forced one
    # must not count as done
    from dataclasses import replace

    headers = login(client)
    assert me(client, headers).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    hub_client.client.forget()
    real = hub_people.refresh
    skipped = []

    def refresh(db, login_, force=False):
        if force and not skipped:
            skipped.append(1)
            return False
        return real(db, login_, force)

    monkeypatch.setattr(hub_people, "refresh", refresh)
    assert me(client, headers).status_code == 200
    assert skipped
    assert me(client, headers).json()["theme"] == "pastel"


def test_two_logins_of_one_person_dont_take_turns(client, family_hub, monkeypatch):
    # Phone and tablet: the phone's login says the look the people kept here have, the tablet's kept login an older
    # one. The phone's requests must not make the tablet's force a hub call again each time, not even with the hub down
    from dataclasses import replace

    from app import auth

    assert me(client, login(client)).json()["theme"] == "aurora"
    family_hub.people[ADMIN] = replace(family_hub.people[ADMIN], theme="pastel")
    with database.SessionLocal() as db:
        db.query(models.User).filter(models.User.name == ADMIN).one().theme = "pastel"
        db.commit()
    hub_client.client.forget()
    real_session = hub_client.client.session
    real_people = hub_client.client.fetch_people
    calls = []

    def as_admin(login_):
        return hub_client.Login(fake_hub.token(ADMIN)) if login_.token == "tablet-tok" else login_

    def session(login_):
        found = real_session(as_admin(login_))
        if login_.token == "tablet-tok":
            found = replace(found, person=replace(found.person, theme="aurora"))
        return found

    def fetch_people(login_):
        if login_.token == "tablet-tok":
            calls.append(1)
        return real_people(as_admin(login_))

    monkeypatch.setattr(hub_client.client, "session", session)
    monkeypatch.setattr(hub_client.client, "fetch_people", fetch_people)
    phone, tablet = bearer(fake_hub.token(ADMIN)), bearer("tablet-tok")
    for _ in range(6):
        assert me(client, phone).status_code == 200
        assert me(client, tablet).status_code == 200
    assert len(calls) <= 1
    auth._forced_for.clear()
    calls.clear()
    family_hub.down = True
    for _ in range(6):
        assert me(client, phone).status_code == 200
        assert me(client, tablet).status_code == 200
    assert len(calls) <= 1

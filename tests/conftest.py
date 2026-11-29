import os
import sys
import tempfile
from pathlib import Path

# Point the app at a throwaway database and data folder before it is imported, so tests never touch ./data
_tmp = tempfile.mkdtemp()
os.environ["DATABASE_URL"] = f"sqlite:///{_tmp}/test.db"
os.environ["DATA_DIR"] = _tmp
os.environ["TZ"] = "Europe/Zurich"
# Optional integrations start switched off; tests that need them set the variables with monkeypatch
for _name in ("INBOUND_SECRET", "RESEND_API_KEY", "MAIL_FROM", "APP_URL"):
    os.environ.pop(_name, None)
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "backend"))
sys.path.insert(0, str(Path(__file__).resolve().parent))

import pytest  # noqa: E402
from fastapi.testclient import TestClient  # noqa: E402

import fake_hub  # noqa: E402
from app import database, hub, hub_people, models  # noqa: E402
from app.main import app  # noqa: E402
from helpers import ADMIN, login  # noqa: E402


@pytest.fixture(autouse=True)
def fresh_db(tmp_path, monkeypatch):
    """Every test starts like an installation from before the family hub: the admin "Admin" (not yet linked to the
    hub, which happens at the first login), and its own files folder."""
    monkeypatch.setenv("DATA_DIR", str(tmp_path))
    models.Base.metadata.drop_all(bind=database.engine)
    models.Base.metadata.create_all(bind=database.engine)
    with database.SessionLocal() as session:
        session.add(models.User(name=ADMIN, is_admin=True))
        session.commit()
    yield


@pytest.fixture(autouse=True)
def family_hub(monkeypatch):
    """A fake family hub instead of the real one (tests/fake_hub.py), with the parent Admin."""
    fake = fake_hub.FakeHub(hub.client, on_change=hub_people.forget)
    monkeypatch.setattr(fake_hub, "current", fake, raising=False)
    monkeypatch.setattr(hub.client, "transport", fake)
    fake.add(ADMIN, "PARENT")
    yield fake
    hub.client.forget()
    hub_people.forget()
    # Hub ids start at 1 in every test: no forced-refresh memory from the last one
    from app import auth

    auth._forced_for.clear()


@pytest.fixture
def db():
    with database.SessionLocal() as session:
        yield session


@pytest.fixture
def client():
    return TestClient(app)


@pytest.fixture
def admin_headers(client):
    return login(client)

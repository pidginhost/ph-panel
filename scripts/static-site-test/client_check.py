"""phclient's own PanelClient against the panel of the fixture, over HTTPS."""

import os
import sys
import time
from types import SimpleNamespace

from django.conf import settings

settings.configure(USE_I18N=False)

from op_phpanel import client  # noqa: E402

client._TEST_CA_BUNDLE = "/tmp/test-ca.pem"
panel = client.PanelClient(
    SimpleNamespace(
        name="fixture", api_url=os.environ["PANEL_URL"], credential=os.environ["SERVICE_TOKEN"], share_customer_contact=False
    )
)
REF, SITE, ACTOR = os.environ["SERVICE_REF"], "demo.example.test", "user:42"


def refused(call, status, code):
    try:
        call()
    except client.PanelRefused as error:
        assert (error.status, error.code) == (status, code), error
        print("refused:", error, "count", error.count, "paths", error.paths)
        return error
    raise AssertionError(f"not refused with {code}")


def confirmed():
    for _ in range(600):
        state = panel.get_revisions(REF)
        if not state.pending:
            print("confirmed:", state)
            return state
        time.sleep(0.1)
    raise AssertionError("the node did not confirm the choice")


def unavailable():
    state = panel.get_revisions(REF)
    print(state)
    assert state == client.Revisions(False, False, 0, False, None, None)
    try:
        panel.set_revisions(REF, True, on_behalf_of=ACTOR)
    except client.PanelRefused as error:
        print("refused:", error)
        assert (error.status, error.code) in ((409, "node_unsupported"), (404, "not_found"))
    else:
        raise AssertionError("turned on")
    releases = panel.list_releases(REF, SITE)
    print(releases)
    assert len(releases) == 2 and sum(r.live for r in releases) == 1
    assert not any(r.stored_bytes or r.incomplete for r in releases)


def revisions(incomplete_id):
    state = panel.get_revisions(REF)
    print(state)
    assert state.available and state.enabled and state.keep == 5 and not state.pending
    releases = panel.list_releases(REF, SITE)
    for release in releases:
        print(release)
    assert state.versions == len(releases) - 1 > 0 and state.bytes > 0
    earlier = [r for r in releases if not r.live]
    assert all(r.stored_bytes >= 0 for r in earlier) and any(r.stored_bytes > 0 for r in earlier)

    error = refused(lambda: panel.activate_release(REF, SITE, incomplete_id, on_behalf_of=ACTOR), 422, "revision_incomplete")
    assert error.count == 3 and set(error.paths) == {"about.html", "gone.html", "odd <b>'naïve'.html"}
    assert next(r for r in panel.list_releases(REF, SITE) if r.live).id != incomplete_id
    assert panel.activate_release(REF, SITE, incomplete_id, accept_incomplete=True, on_behalf_of=ACTOR) is True
    assert next(r for r in panel.list_releases(REF, SITE) if r.live).id == incomplete_id

    before = panel.get_revisions(REF)
    refused(lambda: panel.set_revisions(REF, False, on_behalf_of=ACTOR), 422, "confirmation_required")
    assert panel.get_revisions(REF) == before
    off = panel.set_revisions(REF, False, delete_versions=True, on_behalf_of=ACTOR)
    print("off:", off)
    assert off.available and not off.enabled and off.keep == 0 and off.pending
    off = confirmed()
    assert not off.enabled and off.versions == 0 and off.bytes < 100  # the script held for open pages
    assert [r.id for r in panel.list_releases(REF, SITE)] == [incomplete_id]
    on = panel.set_revisions(REF, True, on_behalf_of=ACTOR)
    print("on:", on)
    assert on.enabled and on.keep == 5 and on.pending
    assert confirmed().enabled


{"unavailable": unavailable, "revisions": revisions}[sys.argv[1]](*sys.argv[2:])
print("PASS: PanelClient,", sys.argv[1])

"""The guest finds its member's clone only in the file the host resolved."""

import json

import pytest


def test_member_clone_path_uses_only_the_resolved_file(tmp_path, monkeypatch):
    from guildbotics.utils.fileio import RESOLVED_GUEST_ENV, get_member_clone_path

    path = tmp_path / "resolved.json"
    clone = tmp_path / "host-chosen-clone"
    path.write_text(
        json.dumps(
            {"member": {"person_id": "aiko"}, "clone_paths": {"aiko": str(clone)}}
        )
    )
    monkeypatch.setenv(RESOLVED_GUEST_ENV, str(path))
    monkeypatch.delenv("GUILDBOTICS_WORKSPACE_ROOT", raising=False)
    assert get_member_clone_path("aiko") == clone
    with pytest.raises(ValueError, match="resolved member"):
        get_member_clone_path("someone")

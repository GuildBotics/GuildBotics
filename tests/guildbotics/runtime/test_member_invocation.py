from __future__ import annotations

from guildbotics.runtime.member_invocation import Work


def test_a_chat_threads_work_names_its_channel_and_thread():
    """What a run resumed in a chat thread's work replies to is read back from
    the work as the host keyed it; any other work names none."""
    assert Work("chat", "slack:U_BOT:C1:100.1").chat_thread() == ("C1", "100.1")
    assert Work("ticket", "https://example.test/1").chat_thread() == ("", "")
    assert Work("chat", "malformed").chat_thread() == ("", "")

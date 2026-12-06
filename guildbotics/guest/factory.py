"""Native adapter construction."""

from collections.abc import Callable

from guildbotics.guest.claude import ClaudeStreamJsonAdapter
from guildbotics.guest.codex import CodexAppServerAdapter
from guildbotics.guest.grok import GrokAcpAdapter
from guildbotics.intelligences.agent_runtime.models import AgentAdapter

#: The adapter of each AI CLI tool of the catalog, by the tool's name: the
#: host resolves a brain slot only to one of these.
_ADAPTERS: dict[str, Callable[[], AgentAdapter]] = {
    "codex": CodexAppServerAdapter,
    "claude": ClaudeStreamJsonAdapter,
    "grok": GrokAcpAdapter,
}


def create_native_adapter(name: str) -> AgentAdapter:
    return _ADAPTERS[name]()

"""The inference gateway a command's model slots reach, played by the test.

The host lends a command the gateway's URL and a placeholder key
(``ResolvedGuest.inference_urls`` / ``inference_keys``); the provider's SDK
then speaks its own HTTP API to it. :class:`ModelGateway` answers OpenAI's
chat completions and Jev's ``/systemone`` from what the test scripted, and
keeps every request it was sent.
"""

from __future__ import annotations

import json
import threading
from collections.abc import Callable
from dataclasses import dataclass
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


@dataclass
class GatewayRequest:
    """A request the gateway was sent."""

    path: str
    headers: dict[str, str]
    body: dict[str, Any]

    def prompt(self) -> str:
        """Every message of a chat completion request, as one text."""
        return "\n".join(
            str(message.get("content", "")) for message in self.body.get("messages", [])
        )


#: An answer: the content of the reply, or a status and error body.
Answer = str | dict[str, Any] | tuple[int, dict[str, Any]]


class ModelGateway:
    """The gateway, served over HTTP on the loopback.

    ``answer`` decides each reply from the request (a callable) or in turn
    (a list; its last answer from then on). A ``str`` is the assistant's
    content; a ``dict`` a Jev answer; a ``(status, body)`` pair a refusal.
    """

    def __init__(self) -> None:
        self.requests: list[GatewayRequest] = []
        self.answers: list[Answer] | Callable[[GatewayRequest], Answer] = ["answer"]
        self._lock = threading.Lock()
        self._server = ThreadingHTTPServer(("127.0.0.1", 0), self._handler())
        self._thread = threading.Thread(
            target=self._server.serve_forever, args=(0.02,), daemon=True
        )
        self._thread.start()

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self._server.server_address[1]}/v1"

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()

    def _answer(self, request: GatewayRequest) -> Answer:
        with self._lock:
            self.requests.append(request)
            if callable(self.answers):
                return self.answers(request)
            if len(self.answers) > 1:
                return self.answers.pop(0)
            return self.answers[0]

    def _handler(self) -> type[BaseHTTPRequestHandler]:
        gateway = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                request = GatewayRequest(
                    self.path, {k.lower(): v for k, v in self.headers.items()}, body
                )
                answer = gateway._answer(request)
                if isinstance(answer, tuple):
                    self._send(*answer)
                elif isinstance(answer, dict):
                    self._send(200, answer)
                else:
                    self._send(200, _completion(body.get("model", ""), answer))

            def _send(self, status: int, payload: Any) -> None:
                data = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, format: str, *args: Any) -> None:
                pass

        return Handler


def _completion(model: str, content: str) -> dict[str, Any]:
    return {
        "id": "chatcmpl-1",
        "object": "chat.completion",
        "created": 0,
        "model": model,
        "choices": [
            {
                "index": 0,
                "message": {"role": "assistant", "content": content},
                "finish_reason": "stop",
            }
        ],
        "usage": {"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
    }

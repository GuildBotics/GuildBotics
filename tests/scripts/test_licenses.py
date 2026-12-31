"""Run scripts/licenses.py on a small checkout, with a stand-in for the pages."""

import json
import os
import shutil
import subprocess
import sys
import threading
import tomllib
import zipfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
LINE = f"\n\n{'=' * 80}\n\n"
TODAY = "2030-01-10"
PAGE = "word " * 200
ELSEWHERE = {"os": ["none"], "optional": True, "dependencies": {"of-elsewhere": "*"}}


CLI = (
    "guildbotics/templates/environment/cli_provision.json#cli",
    "guildbotics/templates/locales/intelligences/cli_terms.json#tools.cli",
    "guildbotics/templates/locales/intelligences/cli_terms.json#uses",
)

SERVICES = "guildbotics/templates/locales/intelligences/service_terms.json"


def put(path, content):
    path.parent.mkdir(parents=True, exist_ok=True)
    text = (
        content if isinstance(content, str) else json.dumps(content, ensure_ascii=False)
    )
    path.write_text(text, encoding="utf-8", newline="\n")


def npm_package(root, name, version, text="MIT text", place="", **lock):
    path = f"{place}node_modules/{name}"
    record = root / "package-lock.json"
    packages = json.loads(record.read_text())["packages"] if record.exists() else {}
    packages[path] = {
        "version": version,
        "resolved": f"https://registry.test/{name}-{version}.tgz",
        "integrity": f"sha512-{name}{version}",
        "license": "MIT",
    } | lock
    # What the project needs itself, unless something else does.
    top = {p.removeprefix("node_modules/"): "*" for p in packages if p}
    for other in {"of-elsewhere", "shown", *(n for n in top if "node_modules/" in n)}:
        top.pop(other, None)
    optional = {n: top.pop(n) for n in ("tool", "elsewhere") if n in top}
    packages[""] = {"dependencies": top, "optionalDependencies": optional}
    put(record, {"packages": packages})
    shutil.rmtree(root / path, ignore_errors=True)
    put(root / path / "package.json", {})
    if text:
        put(root / path / "LICENSE", text)


def notices(root, *sections):
    title = "Third-party software in the GuildBotics screens"
    put(root / "desktop/dist/assets/licenses.txt", LINE.join([title, *sections, ""]))


def edit(path, old, new):
    text = path.read_text(encoding="utf-8")
    assert old in text
    put(path, text.replace(old, new))


def git(root, *args):
    subprocess.run(["git", *args], cwd=root, check=True, capture_output=True)


@pytest.fixture(scope="module")
def service():
    """The pages by path: a text, the status it fails with, or None if cut off.

    One that starts with a slash leads there.
    """
    served, asked = {"/terms": PAGE}, []

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            asked.append(self.path)
            page = served[self.path]
            if isinstance(page, str) and page.startswith("/"):
                self.send_response(301)
                self.send_header("Location", page)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            self.send_response(page if isinstance(page, int) else 200)
            self.send_header("Content-Type", "text/html")
            if page is None:
                self.send_header("Content-Length", "10")
            self.end_headers()
            if isinstance(page, str):
                body = f"<nav>{len(asked)}</nav><main><p id=one>{page}</p></main>"
                self.wfile.write(body.encode())

        def log_message(self, *args):
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever)
    thread.start()
    yield f"http://127.0.0.1:{server.server_port}", served, asked
    server.shutdown()
    thread.join()
    server.server_close()


class Checkout:
    def __init__(self, root, environment):
        self.root = root
        self.environment = environment

    def run(self, *args, today=TODAY):
        done = subprocess.run(
            [sys.executable, ROOT / "scripts/licenses.py", *args]
            + ["--root", self.root, "--today", today],
            env=os.environ | self.environment | {"PYTHONIOENCODING": "utf-8"},
            capture_output=True,
            encoding="utf-8",
        )
        return done.returncode, done.stdout + done.stderr

    def record(self, name, change):
        path = self.root / f"records/licenses/{name}.json"
        record = json.loads(path.read_text(encoding="utf-8"))
        change(record)
        put(path, record)

    def judge(self, license_name="MIT"):
        """Set the licenses that update left open, as a reviewer does."""

        def change(record):
            for name, entry in record["packages"].items():
                topic = "login" if name.startswith("outside:") else license_name
                entry["license"] = entry["license"] or topic

        self.record("packages", change)


@pytest.fixture(scope="module")
def reviewed(tmp_path_factory, service):
    """A checkout with a package of each kind, all of them reviewed."""
    url = service[0]
    base = tmp_path_factory.mktemp("licenses")
    root, proxy = base / "checkout", base / "proxy/example.test/lib/@v"
    module = "module example.test/lib\n"
    put(proxy / "list", "v1.0.0\n")
    put(proxy / "v1.0.0.info", {"Version": "v1.0.0"})
    put(proxy / "v1.0.0.mod", module)
    with zipfile.ZipFile(proxy / "v1.0.0.zip", "w") as archive:
        for name, text in {
            "go.mod": module,
            "lib.go": "package lib\n",
            "LICENSE": "MIT",
        }.items():
            archive.writestr(f"example.test/lib@v1.0.0/{name}", text)
    environment = {
        "GOPROXY": proxy.parents[2].as_uri(),
        "GOMODCACHE": str(base / "modules"),
        "GOFLAGS": "-modcacherw",
        "GONOSUMDB": "*",
        "GOWORK": "off",
        "GOTOOLCHAIN": "local",
    }

    twice = {"dependencies": {"twice": "*"}}
    npm_package(root, "shown", "1.0.0", **twice)
    npm_package(root, "tool", "1.0.0")
    needs = {"peerDependencies": {"shown": "*"}} | twice
    npm_package(root, "bare", "1.0.0", text="", **needs)
    npm_package(root, "elsewhere", "1.0.0", **ELSEWHERE)
    npm_package(root, "of-elsewhere", "1.0.0")
    shutil.rmtree(root / "node_modules/of-elsewhere")
    for parent in ("bare", "shown"):
        npm_package(root, "twice", "1.0.0", place=f"node_modules/{parent}/")
    notices(root, "shown 1.0.0\nLicense: MIT\n\nMIT text", "inner 2.0.0\n\nMIT text")
    put(
        root / "uv.lock",
        '[[package]]\nname = "guildbotics"\nversion = "0.1.0"\n'
        'source = { editable = "." }\n'
        'dependencies = [{ name = "py-lib", '
        "marker = \"platform_python_implementation != 'none'\" }, "
        '{ name = "other-system", marker = "sys_platform == \'none\'" }]\n'
        '[[package]]\nname = "other-system"\nversion = "1.0.0"\n'
        'source = { registry = "https://pypi.test" }\n'
        'dependencies = [{ name = "of-other-system" }]\n'
        '[[package]]\nname = "of-other-system"\nversion = "1.0.0"\n'
        'source = { registry = "https://pypi.test" }\n'
        '[[package]]\nname = "py-lib"\nversion = "1.0.0"\n'
        'source = { registry = "https://pypi.test" }\n'
        'wheels = [{ url = "https://pypi.test/py_lib.whl", hash = "sha256:00" }]\n',
    )
    put(root / "guildbotics/templates/environment/requirements.txt", "py-lib==1.0.0\n")
    information = root / ".venv/lib/site-packages/py_lib-1.0.0.dist-info"
    put(information / "METADATA", "Name: py-lib\nLicense-Expression: MIT\n")
    put(information / "licenses/LICENSE", "MIT text")
    put(root / "go.mod", "module guildbotics\n\ngo 1.24\n")
    put(
        root / "go/cmd/guildbotics/main.go",
        'package main\n\nimport _ "example.test/lib"\n\nfunc main() {}\n',
    )
    subprocess.run(
        ["go", "mod", "tidy"],
        cwd=root,
        check=True,
        env=os.environ | environment | {"GOFLAGS": "-mod=mod -modcacherw"},
    )
    put(root / "go/internal/licenses/components.json", {"components": []})
    put(
        root / "relay.go",
        "package relay\n\nfunc (r R) Relay(\n\tto string,\n) {\n\tkeep()\n}\n\n"
        "const setup = `first\n}\nlast`\n\nfunc Other() {\n\tfree()\n}\n",
    )
    put(
        root / "start/start.go",
        "package start\n\nfunc prepare() {\n\tinstall(chosen())\n}\n\n"
        "func report() {\n\tshow()\n}\n",
    )
    put(root / "screen/logo.svg", "<svg/>")
    put(root / "scripts/fetch.sh", "curl https://downloads.example.com/tool-1\n")
    put(
        root / "guildbotics/templates/environment/cli_provision.json",
        [{"name": "cli", "package": "@example/cli@1.0.0", "install": ""}],
    )
    put(
        root / "guildbotics/templates/locales/intelligences/cli_terms.json",
        {
            "uses": {"others": {"user": {"en": "It is prohibited.", "ja": "禁止。"}}},
            "tools": {
                "cli": {
                    "version": "1.0.0",
                    "links": [
                        {"label": {"en": name, "ja": name}, "url": f"{url}/terms"}
                        for name in ("Terms", "Prices")
                    ],
                    "sources": {"a": {"url": f"{url}/terms#one"}},
                    "routes": {
                        "login": {"id": "login", "offer": "choice", "sources": ["a"]},
                        "others": {"id": "login", "offer": "withheld", "sources": []},
                    },
                }
            },
        },
    )
    link = f"[the section]({url}/terms#one)"
    put(
        root / SERVICES,
        {
            "chat": {
                "basic": [{"en": f"See {link}.", "ja": f"{link}を見る。"}],
                "links": [
                    {"label": {"en": "By hand", "ja": "手動"}, "url": f"{url}/manual"}
                ],
            }
        },
    )
    put(
        root / "records/licenses/packages.json",
        {
            "accepted": {
                use: {"licenses": ["MIT"], "why": "its text is kept"}
                for use in ("screens", "hub", "environment", "development", "files")
            },
            "packages": {},
        },
    )
    topic = {"recheck": "Who can read it?", "checked": "2030-01-01", "by": "aiko"}
    put(
        root / "records/licenses/conditions.json",
        {
            "topics": {
                "login": topic
                | {
                    "judgment": "Only for its owner.",
                    "open": "#1",
                    "due": "2030-03-01",
                    "omitted": {
                        "the age": {"why": "asked there", "until": "asked here"}
                    },
                    "pages": [f"{url}/terms", f"{url}/manual"],
                    "code": [
                        "relay.go#Relay",
                        "relay.go#setup",
                        "start/#install(",
                        *CLI,
                        f"{SERVICES}#chat",
                    ],
                },
                "no-text": topic
                | {
                    "judgment": "Not handed to anyone.",
                    "due": "2030-06-01",
                    "pages": [],
                    "code": [],
                    "packages": ["npm:bare@1.0.0"],
                },
            },
            "pages": {
                f"{url}/terms": {"fetch": True},
                f"{url}/manual": {"due": "2030-02-01", "ask": "Is the price the same?"},
            },
            "reviewed": {},
        },
    )
    put(root / ".gitignore", "node_modules\n.venv\ndesktop/dist\n")
    git(root, "init", "-q")
    git(root, "add", "-A")
    identity = ("-c", "user.name=aiko", "-c", "user.email=aiko@example.test")
    git(root, *identity, "commit", "-qm", "start")
    made = Checkout(root, environment)
    assert made.run("update")[0] == 0
    assert made.run("update", "login", "no-text", f"{url}/terms")[0] == 0
    assert made.run("check")[0] == 1  # Nothing is accepted without a review.
    made.judge()
    return made


@pytest.fixture
def checkout(reviewed, tmp_path):
    shutil.copytree(reviewed.root, tmp_path / "checkout")
    return Checkout(tmp_path / "checkout", reviewed.environment)


@pytest.fixture
def pages(service):
    url, served, asked = service
    served["/terms"] = PAGE
    asked.clear()
    return url, served, asked


def test_reviewed_software_passes(checkout):
    status, report = checkout.run("check")

    assert status == 0, report
    assert "known (#1): login: Only for its owner." in report


def add_transitive(root):
    npm_package(root, "deep", "3.0.0")


def another_origin(root):
    npm_package(root, "tool", "1.0.0", resolved="https://mirror.test/tool.tgz")


def another_text(root):
    npm_package(root, "tool", "1.0.0", text="Another license")


def unreadable_text(root):
    shutil.rmtree(root / "node_modules/tool")


def no_text(root):
    npm_package(root, "tool", "1.0.0", text="")


def removed(root, path="node_modules/tool"):
    record = root / "package-lock.json"
    lock = json.loads(record.read_text())
    del lock["packages"][path]
    put(record, lock)


def one_copy_from_another_origin(root):
    mirror = "https://mirror.test/twice.tgz"
    npm_package(root, "twice", "1.0.0", place="node_modules/bare/", resolved=mirror)


def one_copy_removed(root):
    removed(root, "node_modules/bare/node_modules/twice")


def unreadable_copy(root):
    shutil.rmtree(root / "node_modules/bare/node_modules/twice")


def unreadable_peer(root):
    shutil.rmtree(root / "node_modules/shown")


def unreadable_required(root):
    npm_package(root, "tool", "1.0.0", os=["none"])
    unreadable_text(root)


def unreadable_python(root):
    shutil.rmtree(root / ".venv")


def python_for_some_systems(root):
    edit(root / "uv.lock", "platform_python_implementation", "sys_platform")


def lost_notice(root):
    notices(root, "shown 1.0.0\nLicense: MIT", "inner 2.0.0\n\nMIT text")


def newly_bundled(root):
    sections = (root / "desktop/dist/assets/licenses.txt").read_text().split(LINE)[1:-1]
    notices(root, *sections, "extra 1.0.0\n\nMIT text")


def excepted_in_screens(root):
    sections = (root / "desktop/dist/assets/licenses.txt").read_text().split(LINE)[1:-1]
    notices(root, *sections, "bare 1.0.0\n\nMIT text")


def python_metadata(root):
    information = root / ".venv/lib/site-packages/py_lib-1.0.0.dist-info"
    edit(information / "METADATA", "MIT", "GPL-3.0-only")


def new_asset(root):
    put(root / "screen/font.woff2", "font")
    git(root, "add", "screen")


def new_destination(root):
    edit(root / "scripts/fetch.sh", "tool-1", "tool-1 https://api.example.com/v1")


def new_image(root):
    edit(root / "scripts/fetch.sh", "tool-1", "tool-1\ndocker run golang:1.27.5-trixie")


def changed_relay(root):
    edit(root / "relay.go", "keep()", "keep()\n\tsend()")


def renamed_relay(root):
    edit(root / "relay.go", "Relay(", "Forward(")


def changed_setup(root):
    edit(root / "relay.go", "last", "other")


def unchosen_install(root):
    edit(root / "start/start.go", "chosen()", 'append(chosen(), "cli")')


def another_install(root):
    put(root / "start/the_rest.go", "package start\n\nfunc rest() { install(all) }\n")
    git(root, "add", "-A")


def moved_install(root):
    edit(root / "start/start.go", "install(", "fetch(")


def python_from_git(root):
    lock = (root / "uv.lock").read_text()
    source = 'source = { git = "https://git.test/x" }'
    put(root / "uv.lock", f'{lock}[[package]]\nname = "x"\nversion = "1"\n{source}\n')


def raised_cli(root):
    pins = root / "guildbotics/templates/environment/cli_provision.json"
    edit(pins, "cli@1.0.0", "cli@1.0.1")


def another_offer(root):
    edit(root / CLI[1].partition("#")[0], '"withheld"', '"offered"')


def unexplained_cli(root):
    edit(root / CLI[0].partition("#")[0], '"cli"', '"new"')


def cli_without_sources(root):
    terms = root / CLI[1].partition("#")[0]
    record = json.loads(terms.read_text(encoding="utf-8"))
    record["tools"]["cli"]["sources"] = {}
    for route in record["tools"]["cli"]["routes"].values():
        route["sources"] = []
    put(terms, record)


def unwatched_cli(root):
    edit(root / CLI[1].partition("#")[0], '"id": "login"', '"id": "no-text"')


def uncovered_source(root):
    terms = root / "guildbotics/templates/locales/intelligences/cli_terms.json"
    edit(terms, "/terms#one", "/other")


def lost_link(root):
    terms = root / CLI[1].partition("#")[0]
    record = json.loads(terms.read_text(encoding="utf-8"))
    del record["tools"]["cli"]["links"][0]
    put(terms, record)


def new_guidance(root):
    edit(root / CLI[1].partition("#")[0], '"uses": {', '"notes": {}, "uses": {')
    edit(root / CLI[1].partition("#")[0], '"tools": {', '"tools": {"new": {}, ')
    edit(root / SERVICES, '"chat": {', '"mail": {}, "chat": {')


def unknown_link(root):
    edit(root / SERVICES, "#one)を見る", "#one)と[別](https://example.test/new)を見る")
    edit(root / SERVICES, "#one).", "#one) and [more](https://example.test/new).")


def link_of_one_language(root):
    edit(root / SERVICES, "#one)を見る", "#two)を見る")


def text_of_one_language(root):
    edit(root / SERVICES, '"en": "By hand"', '"en": " "')


def unexplained_omission(root):
    edit(root / "records/licenses/conditions.json", ', "until": "asked here"', "")


def nothing_to_ask(root):
    edit(root / "records/licenses/conditions.json", "Is the price the same?", "")


def text_read_nowhere(root):
    edit(
        root / "records/licenses/conditions.json",
        '/terms": {',
        '/terms": {"text": "https://example.test/text", ',
    )


@pytest.mark.parametrize(
    ("change", "problem"),
    [
        (add_transitive, "npm:deep@3.0.0: new, for development"),
        (another_origin, "npm:tool@1.0.0: the same version has another origin"),
        (another_text, "npm:tool@1.0.0: its license texts changed"),
        (unreadable_text, "npm:tool@1.0.0: its license could not be read"),
        (one_copy_from_another_origin, "npm:bare/node_modules/twice@1.0.0: the same"),
        (one_copy_removed, "npm:bare/node_modules/twice@1.0.0: reviewed, but not"),
        (unreadable_copy, "npm:bare/node_modules/twice@1.0.0: its license could not"),
        (unreadable_peer, "npm:shown@1.0.0: its license could not be read"),
        (unreadable_required, "npm:tool@1.0.0: its license could not be read"),
        (unreadable_python, "python:py-lib@1.0.0: its license could not be read"),
        (python_for_some_systems, "python:py-lib@1.0.0: its license texts changed"),
        (no_text, "npm:tool@1.0.0: it has no license text"),
        (removed, "npm:tool@1.0.0: reviewed, but not used any more"),
        (lost_notice, "npm:shown@1.0.0: its notice in the screens changed"),
        (newly_bundled, "bundled:extra 1.0.0: new, for screens"),
        (excepted_in_screens, "npm:bare@1.0.0: it is used for screens, but was"),
        (python_metadata, "python:py-lib@1.0.0: it declares 'GPL-3.0-only'"),
        (new_asset, "file:screen/font.woff2: new, for files"),
        (new_destination, "outside:scripts/fetch.sh: it names"),
        (new_image, "golang:1.27.5-trixie"),
        (changed_relay, "login: relay.go#Relay changed. Who can read it?"),
        (renamed_relay, "login: relay.go#Relay is gone. Who can read it?"),
        (changed_setup, "login: relay.go#setup changed. Who can read it?"),
        (unchosen_install, "login: start/#install( changed. Who can read it?"),
        (another_install, "login: start/#install( changed. Who can read it?"),
        (moved_install, "login: start/#install( is gone. Who can read it?"),
        (python_from_git, "python:x@1: new, for development"),
        (raised_cli, "cli: its terms were read for 1.0.0, not for the pin"),
        (uncovered_source, "/other is not among the pages"),
        (lost_link, f"login: {CLI[1]} changed. Who can read it?"),
        (new_guidance, "cli_terms.json#tools.new: no topic watches it"),
        (new_guidance, "cli_terms.json#notes: no topic watches it"),
        (new_guidance, "service_terms.json#mail: no topic watches it"),
        (unknown_link, "https://example.test/new is not among the pages"),
        (link_of_one_language, "chat: the languages link to other pages"),
        (text_of_one_language, "chat: not in both languages: 手動"),
        (unexplained_omission, "login: it leaves out the age without a reason"),
        (nothing_to_ask, "/manual: nothing says what a person checks there"),
        (text_read_nowhere, "its text is read at https://example.test/text, which"),
        (another_offer, "login: " + CLI[1] + " changed. Who can read it?"),
        (unexplained_cli, "new: it has no terms, with routes and sources"),
        (cli_without_sources, "cli: it has no terms, with routes and sources"),
        (unwatched_cli, "cli: no topic no-text watches it, for its login"),
    ],
)
def test_a_change_without_a_review_fails(checkout, change, problem):
    change(checkout.root)

    status, report = checkout.run("check")

    assert status == 1
    assert problem in report


def test_a_change_names_the_routes_and_who_has_to_choose_again(checkout, pages):
    changed_relay(checkout.root)
    pages[1]["/terms"] = "Another text. " * 50
    told = (
        "Routes: cli login (choice), cli others (withheld). "
        "If the answer is new, who chose cli login has to choose again."
    )

    told += " Not told to people: the age, until asked here."
    assert told in checkout.run("check")[1]
    assert told in checkout.run("terms")[1]


def no_reason(record):
    del record["topics"]["no-text"]["judgment"]


def nobody_and_never(record):
    record["topics"]["no-text"] |= {"recheck": "", "by": "", "due": "never"}


def reworded(record):
    record["topics"]["login"]["judgment"] = "For everyone."


def nothing_watched(record):
    record["topics"]["login"]["code"] = {}


def topic_removed(record):
    del record["topics"]["login"]


@pytest.mark.parametrize(
    ("change", "topic", "problem"),
    [
        (no_reason, "no-text", "no-text: it has no judgment"),
        (nobody_and_never, "no-text", "no-text: it has no recheck, by, due"),
        (reworded, "login", "login: what it says or watches changed"),
        (nothing_watched, "login", "login: what it says or watches changed"),
        (topic_removed, "login", "login: what it says or watches changed"),
    ],
)
def test_a_changed_judgment_needs_a_review(checkout, change, topic, problem):
    checkout.record("conditions", change)
    status, report = checkout.run("check")
    assert status == 1
    assert problem in report

    # Accepting it does not make up for what an exception needs.
    assert checkout.run("update", topic)[0] == 0
    status, report = checkout.run("check")
    assert "what it says or watches changed" not in report
    assert ("it has no" in report) == ("it has no" in problem)


def test_licenses_are_not_accepted_without_a_reason(checkout):
    checkout.record("packages", lambda record: record["accepted"]["hub"].pop("why"))

    status, report = checkout.run("check")

    assert status == 1
    assert "hub: it accepts licenses without a reason" in report


def no_screens(root):
    (root / "desktop/dist/assets/licenses.txt").unlink()


def replaced_module(root):
    text = (root / "go.mod").read_text()
    put(
        root / "go.mod",
        f"{text}\nreplace example.test/lib => example.test/fork v1.0.0\n",
    )


@pytest.mark.parametrize(
    ("change", "problem"),
    [(no_screens, "FileNotFoundError"), (replaced_module, "go.mod replaces a module")],
)
def test_what_cannot_be_checked_is_not_a_pass(checkout, change, problem):
    change(checkout.root)

    status, report = checkout.run("check")

    assert status == 2
    assert "Not checked: " in report
    assert problem in report


def test_the_result_does_not_depend_on_the_system(checkout):
    information = checkout.root / ".venv/lib/site-packages/other_system-1.0.0.dist-info"
    put(information / "METADATA", "License-Expression: MIT\n")
    put(checkout.root / "node_modules/elsewhere/LICENSE", "Another text")

    assert checkout.run("check")[0] == 0


def test_a_change_of_other_code_needs_no_review(checkout):
    edit(checkout.root / "relay.go", "free()", "clear()")
    edit(checkout.root / "start/start.go", "show()", "hide()")
    test = "package start\n\nfunc TestInstall() {\n\tinstall(all)\n}\n"
    put(checkout.root / "start/start_test.go", test)
    git(checkout.root, "add", "-A")

    assert checkout.run("check")[0] == 0


def test_an_update_with_the_same_license_needs_no_review(checkout):
    npm_package(checkout.root, "tool", "1.1.0")

    assert checkout.run("update")[0] == 0

    assert checkout.run("check")[0] == 0


@pytest.mark.parametrize("change", [another_origin, lost_notice, new_destination])
def test_an_update_does_not_accept_a_change_in_place(checkout, change):
    change(checkout.root)

    assert checkout.run("update")[0] == 0

    status, report = checkout.run("check")
    assert status == 1
    assert "no one set its license yet" in report


@pytest.mark.parametrize("change", [unreadable_text, unreadable_python])
def test_an_update_stops_when_a_license_cannot_be_read(checkout, change):
    change(checkout.root)
    record = checkout.root / "records/licenses/packages.json"
    before = record.read_bytes()

    status, report = checkout.run("update")

    assert status == 2
    assert "no license could be read of " in report
    assert record.read_bytes() == before


def test_a_held_update_does_not_stop_the_others(checkout):
    record = checkout.root / "records/licenses/packages.json"
    before = record.read_bytes()
    npm_package(checkout.root, "elsewhere", "1.1.0", **ELSEWHERE)
    npm_package(checkout.root, "tool", "2.0.0", text="GPL", license="GPL-3.0-only")
    assert checkout.run("update")[0] == 0
    status, report = checkout.run("check")
    assert status == 1
    assert "npm:tool@2.0.0: no one set its license yet" in report
    assert "npm:elsewhere" not in report

    npm_package(checkout.root, "tool", "1.0.0")
    record.write_bytes(before)
    assert checkout.run("update")[0] == 0
    assert checkout.run("check")[0] == 0
    held = record.read_bytes()
    assert b"npm:elsewhere@1.1.0" in held

    # The next run on the same branch finds nothing new.
    assert checkout.run("update")[0] == 0
    assert record.read_bytes() == held


def test_a_record_cannot_excuse_a_license_that_cannot_be_read(checkout):
    unreadable_text(checkout.root)

    def excuse(record):
        record["packages"]["npm:tool@1.0.0"]["texts"] = None

    checkout.record("packages", excuse)

    assert checkout.run("check")[0] == 1


@pytest.mark.parametrize(
    ("lock", "status"), [({}, 0), ({"integrity": "sha512-other"}, 1)]
)
def test_another_copy_of_a_version_has_to_be_the_same(checkout, lock, status):
    npm_package(checkout.root, "twice", "1.0.0", **lock)
    assert checkout.run("update")[0] == 0

    assert checkout.run("check")[0] == status


def test_an_update_from_another_origin_waits_for_a_review(checkout):
    npm_package(checkout.root, "tool", "1.1.0", resolved="https://mirror.test/t.tgz")
    assert checkout.run("update")[0] == 0

    assert checkout.run("check")[0] == 1


def test_an_update_with_another_license_waits_for_a_review(checkout):
    npm_package(checkout.root, "tool", "2.0.0", text="GPL", license="GPL-3.0-only")
    assert checkout.run("update")[0] == 0
    status, report = checkout.run("check")
    assert status == 1
    assert "npm:tool@2.0.0: no one set its license yet" in report

    checkout.judge("GPL-3.0-only")
    status, report = checkout.run("check")
    assert status == 1
    assert "GPL-3.0-only is not accepted for development" in report

    npm_package(checkout.root, "tool", "2.0.1")
    assert checkout.run("update")[0] == 0
    checkout.judge()
    assert checkout.run("check")[0] == 0


def test_changed_code_passes_once_its_topic_is_reviewed(checkout):
    changed_relay(checkout.root)
    assert checkout.run("update")[0] == 0
    assert checkout.run("check")[0] == 1

    ledger = checkout.root / "records/licenses/conditions.json"

    def checked():
        return json.loads(ledger.read_text("utf-8"))["topics"]["login"]["checked"]

    before = checked()
    assert checkout.run("update", "login", today="2030-01-11")[0] == 0
    assert checked() == before
    assert checkout.run("check")[0] == 0

    assert (
        checkout.run("update", "login", "--terms-reviewed", today="2030-01-12")[0] == 0
    )
    assert checked() == "2030-01-12"


def test_a_topic_cannot_stop_watching_code_that_moved(checkout):
    renamed_relay(checkout.root)

    status, report = checkout.run("update", "login")

    assert status == 2
    assert "login: watch another place than relay.go#Relay" in report
    assert checkout.run("check")[0] == 1


def test_unchanged_terms_need_nobody(checkout, pages):
    status, report = checkout.run("terms")

    assert status == 0, report
    assert pages[2] == ["/terms"]
    assert "1 of 2 pages are as reviewed" in report
    by_hand = "/manual (login, told of chat): 2030-02-01. Is the price the same?"
    assert by_hand in report


def test_changed_terms_are_followed_until_they_are_reviewed(checkout, pages):
    base, served, _ = pages
    url = f"{base}/terms"
    served["/terms"] = "Effective January 9, 2030. No relaying. " * 20
    status, report = checkout.run("terms")
    assert status == 1
    told = f"{url} (login, told of chat, told of cli)"
    assert f"{told}: dated January 9, 2030, was -, reads " in report
    seen = report.partition("reads ")[2].split(".")[0]

    pending = {"since": TODAY, "until": "2030-01-20", "note": "asked in #2"}

    def wait(record):
        record["pages"][url]["pending"] = pending | {"hash": seen}
        record["topics"]["login"]["open"] = "#1, #2"

    checkout.record("conditions", wait)
    status, report = checkout.run("terms")
    assert status == 0
    known = f"since {TODAY}: asked in #2, until 2030-01-20, deadline -"
    assert f"changed {known}" in report
    assert "until their work is done (2):\n- #1: login\n- #2: login" in report
    status, report = checkout.run("check")
    assert status == 0, report
    status, report = checkout.run("terms", today="2030-01-20")
    assert status == 1
    assert f"reads {seen}." in report
    assert f" Known {known}" in report
    served["/terms"] += "More."
    assert checkout.run("terms")[0] == 1

    assert checkout.run("update", url)[0] == 0
    assert checkout.run("terms")[0] == 0


@pytest.mark.parametrize(
    "limit",
    [{"until": "2030-01-25"}, {"until": "2030-01-12", "deadline": "2030-01-11"}],
)
@pytest.mark.parametrize("name", ["login", "/manual"])
def test_nothing_waits_for_long_or_past_its_deadline(checkout, pages, limit, name):
    pending = {"since": TODAY, "until": "2030-01-24", "note": "asked in #2"}

    def wait(record):
        entries = record["topics"] | record["pages"]
        entries[name.replace("/", f"{pages[0]}/")]["pending"] = pending

    checkout.record("conditions", wait)
    status, report = checkout.run("terms")
    assert status == 0
    assert f": undecided since {TODAY}: asked in #2, until 2030-01-24" in report

    pending |= limit
    checkout.record("conditions", wait)
    status, report = checkout.run("terms")
    assert status == 1
    assert "Undecided (1):" in report
    assert f" Known since {TODAY}: asked in #2, until {limit['until']}" in report


def known_as(checkout, name, report):
    """Record a page as known, with the hash that terms names for it."""
    seen = report.partition("Its hash: ")[2].splitlines()[0].split(" Known")[0]
    pending = {"hash": seen, "since": TODAY, "until": "2030-01-11", "note": "#2"}

    def wait(record):
        record["pages"][name]["pending"] = pending

    checkout.record("conditions", wait)


def test_a_failure_is_known_the_next_day_and_ends_when_the_page_is_back(
    checkout, pages
):
    base, served, _ = pages
    good, served["/terms"] = served["/terms"], 503
    known_as(checkout, f"{base}/terms", checkout.run("terms")[1])
    assert checkout.run("terms")[0] == 0
    status, report = checkout.run("terms", today="2030-01-11")
    assert status == 1
    assert "Not checked, as they could not be read (1):" in report
    assert f"Known since {TODAY}: #2" in report

    # It does not hide that the page is gone.
    served["/terms"] = 404
    status, report = checkout.run("terms")
    assert status == 1
    assert "Dead links: find where the page went (1):" in report

    served["/terms"] = good
    status, report = checkout.run("terms", today="2030-01-11")
    assert status == 1
    assert "As reviewed again: take the pending entry out (1):" in report
    assert checkout.run("update", f"{base}/terms")[0] == 0
    assert checkout.run("terms")[0] == 0


def test_what_is_known_of_a_page_is_all_that_was_found_on_it(checkout, pages):
    base, served, _ = pages
    for language in ("を見る", "."):
        edit(checkout.root / SERVICES, f"#one){language}", f"#two){language}")
    status, report = checkout.run("terms")
    assert status == 1
    assert "): no section two" in report
    known_as(checkout, f"{base}/terms", report)
    assert checkout.run("terms")[0] == 0

    served["/terms"] = "Too short."
    status, report = checkout.run("terms")
    assert status == 1
    assert "Not checked, as they could not be read (1):" in report

    served["/terms"] = "Other words. " * 80
    status, report = checkout.run("terms")
    assert status == 1
    known_as(checkout, f"{base}/terms", report)
    status, report = checkout.run("terms")
    assert status == 0
    assert "Known, and waiting for a decision (2):" in report
    served["/terms"] += "More."
    assert checkout.run("terms")[0] == 1


def test_a_link_is_checked_apart_from_the_text(checkout, pages):
    base, served, _ = pages
    url = f"{base}/terms"
    served["/new"] = PAGE
    served["/terms"] = "/new"
    status, report = checkout.run("terms")
    assert status == 1
    assert "Links that lead elsewhere than when they were reviewed (1):" in report
    assert f"leads to {base}/new, was {url}" in report
    assert "Changed since the review" not in report
    assert checkout.run("update", url)[0] == 0
    assert checkout.run("terms")[0] == 0

    # A link that a new text names has to find its section, whatever changed.
    for language in ("を見る", "."):
        edit(checkout.root / SERVICES, f"#one){language}", f"#two){language}")
    status, report = checkout.run("terms")
    assert status == 1
    assert "Sections that are gone from their page: the link opens only its" in report
    assert "): no section two" in report
    status, report = checkout.run("update", url)
    assert status == 2
    assert f"{url}: it has no two" in report

    served["/new"] = 404
    status, report = checkout.run("terms")
    assert status == 1
    assert "Dead links" in report
    assert "HTTP Error 404" in report


def test_the_text_of_a_link_is_read_where_the_record_says(checkout, pages):
    """A page that shows its text only in a browser is still checked as a link."""
    base, served, _ = pages
    served["/terms"], served["/text"] = "Short.", PAGE

    def split(record):
        record["pages"][f"{base}/terms"]["text"] = f"{base}/text"
        record["pages"][f"{base}/text"] = {"fetch": True}

    checkout.record("conditions", split)
    assert checkout.run("update", f"{base}/terms", f"{base}/text")[0] == 0
    assert checkout.run("terms")[0] == 0
    served["/text"] += "More."
    report = checkout.run("terms")[1]
    assert f"decides nothing (1):\n- {base}/text" in report


@pytest.mark.parametrize(
    ("page", "problem"), [(503, "HTTP Error 503"), (None, "IncompleteRead")]
)
def test_an_unreadable_page_is_not_a_pass(checkout, pages, page, problem):
    pages[1]["/terms"] = page

    status, report = checkout.run("terms")

    assert status == 1
    assert "Not checked, as they could not be read (1):" in report
    assert problem in report


@pytest.mark.parametrize(("path", "lost"), [("/manual", "due"), ("/terms", "fetch")])
def test_a_page_is_fetched_only_when_it_says_so(checkout, pages, path, lost):
    told = "chat" if path == "/manual" else "chat, told of cli"
    url = pages[0] + path
    checkout.record("conditions", lambda record: record["pages"][url].pop(lost))

    status, report = checkout.run("check")
    assert status == 1
    assert f"{url}: it has no due" in report
    status, report = checkout.run("terms")
    assert status == 1
    unread = "a person has to read it, but it has no due"
    assert f"{url} (login, told of {told}): {unread}" in report
    status, report = checkout.run("update", url)
    assert status == 2
    assert f"{url}: a person has to read it, but it has no due" in report
    assert path not in pages[2]


def test_a_person_is_asked_when_a_check_is_due(checkout, pages):
    status, report = checkout.run("terms", today="2030-03-01")

    assert status == 1
    assert "Due for a check by a person (2):" in report
    assert "/manual (login, told of chat): 2030-02-01" in report
    assert "login: 2030-03-01. Who can read it?" in report
    assert "/manual" not in pages[2]


@pytest.mark.repo_policy
def test_every_pull_request_is_checked():
    pipeline = tomllib.loads((ROOT / ".guildbotics-ci.toml").read_text("utf-8"))
    (job,) = [job for job in pipeline["jobs"] if job["name"] == "licenses"]

    assert job["required"]
    assert not job.keys() & {"paths", "post_merge"}


def test_service_review_dates_trigger_desktop_checks():
    pipeline = tomllib.loads((ROOT / ".guildbotics-ci.toml").read_text("utf-8"))
    jobs = {job["name"]: job for job in pipeline["jobs"]}
    for name in ("desktop-quality", "desktop-e2e"):
        assert "records/licenses/conditions.json" in jobs[name]["paths"]

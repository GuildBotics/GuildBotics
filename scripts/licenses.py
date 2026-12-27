#!/usr/bin/env python3
"""Compare third-party software and the terms of services with their review.

    licenses.py check               what the checkout uses, against its review
    licenses.py update              write down the packages and files check found;
                                    the new and changed ones wait for a license
    licenses.py update REVIEWED..   accept these topics with the code they watch,
                                    their removal, or these pages, as they are now
    licenses.py terms               the services' pages and the due dates, today

The review is in records/licenses. check and update need the installed packages
(npm ci, uv sync --all-extras --all-groups) and the built screens (npm run build
--workspace desktop); check uses no service. The exit status is 1 when something
needs a review, and 2 when nothing could be checked.
"""

import argparse
import ast
import datetime
import functools
import hashlib
import html
import http.client
import json
import os
import re
import subprocess
import sys
import tomllib
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.parse import urlsplit

PACKAGES = "records/licenses/packages.json"
CONDITIONS = "records/licenses/conditions.json"
CLI_TERMS = "guildbotics/templates/locales/intelligences/cli_terms.json"
CLI_PINS = "guildbotics/templates/environment/cli_provision.json"
NOTICES = "desktop/dist/assets/licenses.txt"

TEXT = re.compile(r"(un)?licen[sc]e|copying|notice|copyright|patents|third-party", re.I)
CODE = {".js", ".cjs", ".mjs", ".ts", ".py", ".go", ".json"}
ASSET = re.compile(r"(?i)\.(svg|css|png|jpe?g|gif|ico|webp|woff2?|[ot]tf|zip|gz|wasm)$")
# Nothing in these is used outside a test, or it is a text about others.
DATE = re.compile(r"\d{4}-\d\d-\d\d")
SOME = "not on every system"
UNUSED = re.compile(
    r"(^|/)(tests?|testdata|__tests__|e2e|records|locales|licenses|third_party_licenses)/|_test\.go$|\.test\.tsx?$"
    r"|\.(md|lock|txt)$|(^|/)(package-lock\.json|go\.(mod|sum)|\.gitignore)$"
)
# What a file downloads, runs or connects to.
OUTSIDE = re.compile(
    r"""(?:https?|wss?)://(?!127\.|json-schema\.org|www\.w3\.org|github\.com/GuildBotics/)"""
    r"""(?:[\w-]+\.)+(?!(?:test|invalid|internal)\b)[a-z]+[^\s"'`<>)\\,|]*"""
    r"""|\buses: [\w-]+/\S+@\S+|^FROM .+|\bARG \w+=\S+|\b[0-9a-f]{64}\b"""
    r"""|\b(?:ghcr|docker)\.io/[^\s"'`)]+|\b\w+:[\w.-]+-bookworm\b"""
    r"""|\b[\w-]{2,40}==\d[\d.]*|\bnpx (?:--?\S+ )*[\w@/.-]+""",
    re.M,
)


def digest(data: bytes) -> str:
    return hashlib.sha256(data.replace(b"\r\n", b"\n")).hexdigest()[:12]


def run(root: Path, *command: str, **environment: str) -> str:
    done = subprocess.run(
        command,
        cwd=root,
        env=os.environ | environment,
        capture_output=True,
        encoding="utf-8",
    )
    if done.returncode:
        raise RuntimeError(f"{' '.join(command[:4])}: {done.stderr.strip()}")
    return done.stdout


# --- What the checkout uses


def texts(files) -> list[str]:
    return sorted({digest(file.read_bytes()) for file in files if file.is_file()})


def license_files(directory: Path) -> list[str] | None:
    if not directory.is_dir():
        return None
    return texts(
        file
        for file in directory.iterdir()
        if TEXT.match(file.name) and file.suffix not in CODE
    )


def reached(start, needs) -> set[str]:
    found: set[str] = set()
    queue = [*start]
    while queue:
        if (at := queue.pop()) not in found:
            found.add(at)
            queue += needs(at)
    return found


def installed_everywhere(lock: dict) -> set[str]:
    """The paths npm installs on every system, by what needs them."""

    def needs(path: str):
        kinds = "dependencies devDependencies optionalDependencies peerDependencies"
        for name in {n for kind in kinds.split() for n in lock[path].get(kind, {})}:
            # The nearest one counts, as when Node.js looks for it.
            above = path
            while (
                at := f"{above}/node_modules/{name}".strip("/")
            ) not in lock and above:
                above = above.rpartition("node_modules/")[0].rstrip("/")
            if at in lock and not (
                lock[at].get("optional") and lock[at].keys() & {"os", "cpu", "libc"}
            ):
                yield at

    return reached((path for path in lock if "node_modules/" not in path), needs)


def npm(root: Path) -> dict:
    sections = (root / NOTICES).read_text("utf-8").split(f"\n\n{'=' * 80}\n\n")
    # The order of the comments in a section is that of the build.
    notices = {
        section.partition("\n")[0]: digest(
            "\n".join(sorted(section.split("\n"))).encode()
        )
        for section in sections[1:]
        if section
    }
    found = {}
    lock = json.loads((root / "package-lock.json").read_text("utf-8"))["packages"]
    everywhere = installed_everywhere(lock)
    shown = set()
    for path, entry in lock.items():
        if "node_modules/" not in path or entry.get("link"):
            continue
        title = f"{path.rpartition('node_modules/')[2]} {entry['version']}"
        shown.add(title)
        # Each place has its own copy.
        place = path.removeprefix("node_modules/")
        found[f"npm:{place}@{entry['version']}"] = {
            "use": "development",
            "declared": entry.get("license", ""),
            "source": urlsplit(entry["resolved"]).netloc,
            "locked": digest(f"{entry['resolved']} {entry.get('integrity')}".encode()),
            "texts": license_files(root / path) if path in everywhere else SOME,
        } | ({"use": "screens", "notice": notices[title]} if title in notices else {})
    # Those that came inside another package.
    return found | {
        f"bundled:{title}": {"use": "screens", "notice": notice}
        for title, notice in notices.items()
        if title not in shown
    }


def python(root: Path) -> dict:
    listed = root / "guildbotics/templates/environment/requirements.txt"
    shipped = set(
        re.findall(r"(?m)^([\w.-]+)(?:\[.*?\])?==", listed.read_text("utf-8"))
    )
    installed = {
        re.sub(r"[-_.]+", "-", path.name.split("-")[0]).lower(): path
        for path in (root / ".venv").glob("**/site-packages/*.dist-info")
    }
    packages = tomllib.loads((root / "uv.lock").read_text("utf-8"))["package"]
    # uv installs the others only on the systems they name.
    needed = {
        package["name"]: [
            need["name"]
            for needs in (
                package.get("dependencies", []),
                *package.get("optional-dependencies", {}).values(),
                *package.get("dev-dependencies", {}).values(),
            )
            for need in needs
            if not re.search(
                r"sys_platform|platform_(system|machine)|os_name",
                need.get("marker", ""),
            )
        ]
        for package in packages
    }
    itself = [p["name"] for p in packages if "editable" in p["source"]]
    everywhere = reached(itself, needed.__getitem__)
    found = {}
    for package in packages:
        if "editable" in package["source"]:
            continue
        name = package["name"]
        files = [*package.get("wheels", []), *filter(None, [package.get("sdist")])]
        entry = found[f"python:{name}@{package['version']}"] = {
            "use": "environment" if name in shipped else "development",
            "source": " ".join(package["source"].values()),
            "locked": digest(
                "\n".join(sorted(f["url"] + f["hash"] for f in files)).encode()
            ),
        }
        entry["texts"] = None if name in everywhere else SOME
        if name in everywhere and (information := installed.get(name)):
            entry["declared"] = "; ".join(
                re.findall(
                    r"(?m)^(?:License-Expression|License|Classifier: License ::)[: ]+(.+)",
                    (information / "METADATA").read_text("utf-8"),
                )
            )
            entry["texts"] = texts(
                file
                for file in information.rglob("*")
                if TEXT.match(file.name)
                or "licenses" in file.relative_to(information).parts
            )
    return found


def go(root: Path) -> dict:
    components = json.loads(
        (root / "go/internal/licenses/components.json").read_text("utf-8")
    )["components"]
    client = {part["name"] for part in components if part["kind"] == "module"}
    listed = ("-f", "{{with .Module}}{{.Path}}{{end}}", "./go/cmd/guildbotics")
    hub = run(
        *(root, "go", "list", "-e", "-deps", "-tags", "embed_runtime", *listed),
        GOOS="linux",
        CGO_ENABLED="1",
    ).split()
    module = json.loads(run(root, "go", "mod", "edit", "-json"))
    if module.get("Replace"):
        raise ValueError("go.mod replaces a module, which this does not follow")
    downloaded = run(
        *(root, "go", "mod", "download", "-json"),
        *(f"{module['Path']}@{module['Version']}" for module in module["Require"]),
    )
    return {
        f"go:{module['Path']}@{module['Version']}": {
            "use": "client"
            if module["Path"] in client
            else "hub"
            if module["Path"] in hub
            else "development",
            "locked": digest(module["Sum"].encode()),
            "texts": license_files(Path(module["Dir"])),
        }
        for module in json.loads(f"[{downloaded.replace('}\n{', '},{')}]")
    }


def files(root: Path) -> dict:
    found = {}
    for path in run(root, "git", "ls-files", "-z").split("\0")[:-1]:
        data = (root / path).read_bytes() if (root / path).is_file() else b""
        if UNUSED.search(path):
            continue
        if ASSET.search(path):
            found[f"file:{path}"] = {"use": "files", "content": digest(data)}
        elif names := sorted(set(OUTSIDE.findall(data.decode("utf-8", "replace")))):
            found[f"outside:{path}"] = {"use": "outside", "names": names}
    return found


def survey(root: Path) -> dict:
    with ThreadPoolExecutor() as pool:
        parts = pool.map(lambda part: part(root), (npm, python, go, files))
        return {name: entry for part in parts for name, entry in part.items()}


# --- The code the terms were judged on


def declaration(file: Path, name: str) -> str:
    """The source of the top-level declarations and the methods of a name.

    In JSON the name is a path, of keys and of the names of list entries.
    """
    source = file.read_text("utf-8")
    if file.suffix == ".json":
        value = json.loads(source)
        for part in name.split("."):
            value = (
                value.get(part)
                if isinstance(value, dict)
                else [entry for entry in value or [] if entry["name"] == part]
            )
        return json.dumps(value) if value else ""
    if file.suffix == ".py":
        return "\n".join(
            text
            for node in ast.walk(ast.parse(source))
            if (text := ast.get_source_segment(source, node))
            if getattr(node, "name", "") == name
            or (
                isinstance(node, ast.Assign | ast.AnnAssign)
                and re.match(rf"{name}\b(?!\.)", text)
            )
        )
    found, inside, text, quoted = [], False, False, 0
    head = re.compile(
        r"(export )?((func( \([^)]*\))?|function|type|var|const) )?"
        rf"{re.escape(name)}\b(?!\.)|\t{re.escape(name)}( \w+)? += "
    )
    for line in source.splitlines():
        first = not inside
        if first and not head.match(line):
            continue
        found.append(line)
        quoted ^= line.count("`") & 1
        text = bool(quoted) if first else text
        if first or text or line.startswith(("}", ")", "]")):
            inside = bool(quoted) or line.endswith(("{", "(", "["))
        else:
            inside = True
    return "\n".join(found)


@functools.cache
def judged(root: Path, place: str) -> str | None:
    """The hash of a file, a directory/, a file#declaration or a directory/#text.

    The last is every Go function under the directory that has the text, as a
    call: a decision is only as good as what each caller does with it.
    """
    path, _, name = place.partition("#")
    if name and path.endswith("/"):
        sources = [
            (root / file).read_text("utf-8")
            for file in run(root, "git", "ls-files", path).splitlines()
            if file.endswith(".go") and not UNUSED.search(file)
        ]
        functions = re.findall(r"(?ms)^func (?:[^\n]*\}$|.*?^\})", "\n".join(sources))
        found = [function for function in functions if name in function]
        return digest("\n".join(found).encode()) if found else None
    if name:
        source = declaration(root / path, name) if (root / path).is_file() else ""
        return digest(source.encode()) if source else None
    names = run(root, "git", "ls-files", path).splitlines()
    contents = [f"{n} {digest((root / n).read_bytes())}" for n in names]
    return digest("\n".join(contents).encode()) if contents else None


# --- check and update


def judgment(topic: dict) -> str:
    """The hash of what a topic says and watches, without what follows from it."""
    said = {key: topic[key] for key in topic.keys() - {"code", "checked", "pending"}}
    said["code"] = sorted(topic["code"])
    return digest(json.dumps(said, sort_keys=True).encode())


def due_of(page: dict) -> str | None:
    """When a person reads a page next, or None for one that may be fetched.

    Only a page that says so is fetched. "" is a missing date.
    """
    if page.get("fetch") is True and "due" not in page:
        return None
    due = page.get("due", "")
    return due if DATE.match(due) else ""


def load(root: Path, name: str) -> dict:
    return json.loads((root / name).read_text("utf-8"))


def write(root: Path, name: str, record: dict) -> None:
    """One line for each entry, so that a diff shows what was reviewed."""
    groups = (
        f"{json.dumps(group)}: {{\n"
        + ",\n".join(
            f"  {json.dumps(key)}: {json.dumps(value, ensure_ascii=False)}"
            for key, value in sorted(entries.items())
        )
        + "\n}"
        for group, entries in record.items()
    )
    text = "{\n" + ",\n".join(groups) + "\n}\n"
    (root / name).write_text(text, encoding="utf-8", newline="\n")


def changes(was: dict, now: dict) -> list[str]:
    said = {
        "use": "it is used for {now}, but was reviewed for {was}",
        "declared": "it declares {now!r}, but was reviewed with {was!r}",
        "source": "it comes from {now}, but was reviewed from {was}",
        "locked": "the same version has another origin or content",
        "texts": "its license texts changed",
        "notice": "its notice in the screens changed",
        "content": "its content changed",
        "names": "it names {now}, but was reviewed with {was}",
    }
    return [
        "its license could not be read"
        if value is None
        else said[key].format(was=was.get(key), now=value)
        for key, value in now.items()
        if value is None or value != was.get(key)
    ]


def routes(tools: dict, topics: list[str], page: str = "") -> str:
    """What the topics or the page mean for the uses of the AI CLIs."""
    offers = {
        f"{tool} {use}": route["offer"]
        for tool, terms in tools.items()
        for use, route in terms["routes"].items()
        if route["id"] in topics
        or page
        in {terms["sources"][s]["url"].partition("#")[0] for s in route["sources"]}
    }
    said = f" Routes: {', '.join(f'{r} ({o})' for r, o in offers.items())}."
    if chosen := [route for route, offer in offers.items() if offer == "choice"]:
        said += (
            f" If the answer is new, who chose {', '.join(chosen)} has to choose again."
        )
    return said if offers else ""


def check(root: Path) -> int:
    record, conditions = load(root, PACKAGES), load(root, CONDITIONS)
    reviewed, topics, pages = (
        record["packages"],
        conditions["topics"],
        conditions["pages"],
    )
    accepted = {use: entry["licenses"] for use, entry in record["accepted"].items()}
    accepted["outside"] = [*topics, "no terms"]
    tools = load(root, CLI_TERMS)["tools"]
    excepted = {name for topic in topics.values() for name in topic.get("packages", [])}
    now = survey(root)
    problems = []
    for name, entry in now.items():
        was = reviewed.get(name)
        if was is None:
            problems.append(f"{name}: new, for {entry['use']}")
            continue
        problems += [f"{name}: {change}" for change in changes(was, entry)]
        if not was["license"]:
            problems.append(f"{name}: no one set its license yet")
        elif was["license"] not in accepted[entry["use"]] and name not in excepted:
            problems.append(
                f"{name}: {was['license']} is not accepted for {entry['use']}"
            )
        if entry.get("texts") == [] and "notice" not in entry and name not in excepted:
            problems.append(f"{name}: it has no license text")
    problems += [
        f"{name}: reviewed, but not used any more"
        for name in sorted((reviewed.keys() | excepted) - now.keys())
    ]
    for topic, entry in topics.items():
        if moved := [
            f"{place} {'changed' if seen else 'is gone'}"
            for place, was in entry["code"].items()
            if (seen := judged(root, place)) != was
        ]:
            problems.append(
                f"{topic}: {', '.join(moved)}. {entry.get('recheck')}"
                f"{routes(tools, [topic])}"
            )
    for topic in sorted(topics.keys() | conditions["reviewed"].keys()):
        entry = topics.get(topic)
        if (entry and judgment(entry)) != conditions["reviewed"].get(topic):
            problems.append(
                f"{topic}: what it says or watches changed since its review"
            )
        needed = {"judgment": "", "recheck": "", "by": "", "checked": DATE, "due": DATE}
        if entry and (
            missing := [
                key
                for key, form in needed.items()
                if not (value := entry.get(key)) or not re.match(form, value)
            ]
        ):
            problems.append(f"{topic}: it has no {', '.join(missing)}")
    problems += [
        f"{url}: it has no due" for url, page in pages.items() if due_of(page) == ""
    ]
    problems += [
        f"{use}: it accepts licenses without a reason"
        for use, entry in record["accepted"].items()
        if not entry.get("why")
    ]
    cited = [(topic, url) for topic, entry in topics.items() for url in entry["pages"]]
    for tool in json.loads((root / CLI_PINS).read_text("utf-8")):
        terms = tools.get(tool["name"], {})
        if not terms.get("routes") or not terms.get("sources"):
            problems.append(f"{tool['name']}: it has no terms, with routes and sources")
            continue
        problems += [
            f"{tool['name']}: no topic {route['id']} watches it, for its {use}"
            for use, route in terms["routes"].items()
            if f"{CLI_PINS}#{tool['name']}"
            not in topics.get(route["id"], {"code": {}})["code"]
        ]
        cited += [(tool["name"], source["url"]) for source in terms["sources"].values()]
        if not re.search(
            rf"[@ ]{re.escape(terms['version'])}\s",
            f"{tool['package']}\n{tool['install']}\n",
        ):
            problems.append(
                f"{tool['name']}: its terms were read for {terms['version']}, not for the pin"
            )
    problems += [
        f"{who}: {url} is not among the pages"
        for who, url in cited
        if url.partition("#")[0] not in pages
    ]

    print(f"commit {run(root, 'git', 'rev-parse', 'HEAD').strip()}")
    print(f"{len(now)} packages and files, {len(topics)} topics")
    for topic, entry in topics.items():
        if "open" in entry:
            print(f"known ({entry['open']}): {topic}: {entry.get('judgment')}")
    if problems:
        print(f"\nTo review ({len(problems)}):")
        print("\n".join(f"- {problem}" for problem in problems))
        print("\nHow: section 7 of .agents/skills/update-dependencies/SKILL.md")
    return bool(problems)


def update(root: Path) -> int:
    record = load(root, PACKAGES)
    old, now = record["packages"], survey(root)
    if unread := [name for name, entry in now.items() if None in entry.values()]:
        raise ValueError(f"no license could be read of {', '.join(unread)}")

    def package(name: str) -> str:
        kind, _, place = name.partition(":")
        return f"{kind}:{place.rpartition('node_modules/')[2]}"

    def terms_of(name: str, entry: dict) -> str:
        facts = [entry.get(fact) for fact in ("use", "source", "declared", "texts")]
        return json.dumps([package(name).rpartition("@")[0], *facts])

    # Another version with the same terms needs no review. Without a record of
    # them, as for a file, or in the same version, any change does.
    same = {
        terms_of(name, e): e["license"]
        for name, e in old.items()
        if "declared" in e or isinstance(e.get("texts"), list)
    }
    locked = {package(name): e["locked"] for name, e in old.items() if "locked" in e}

    def license_of(name: str, entry: dict) -> str:
        known = locked.get(package(name), entry.get("locked"))
        if name in old or known != entry.get("locked"):
            return ""
        return same.get(terms_of(name, entry), "")

    record["packages"] = {
        name: old[name]
        if name in old and not changes(old[name], entry)
        else entry | {"license": license_of(name, entry)}
        for name, entry in now.items()
    }
    write(root, PACKAGES, record)
    return 0


def accept(root: Path, today: str, reviewed: list[str]) -> int:
    conditions = load(root, CONDITIONS)
    for name in reviewed:
        if conditions["reviewed"].pop(name, None) and name not in conditions["topics"]:
            continue
        entry = conditions["topics"].get(name) or conditions["pages"][name]
        if name in conditions["topics"]:
            conditions["reviewed"][name] = judgment(entry)
            entry["code"] = {place: judged(root, place) for place in entry["code"]}
            if gone := [place for place, seen in entry["code"].items() if not seen]:
                raise ValueError(f"{name}: watch another place than {', '.join(gone)}")
        elif due_of(entry) == "":
            raise ValueError(f"{name}: a person has to read it, but it has no due")
        elif due_of(entry) is None:
            entry["hash"], entry["dated"] = read(name)
            print(f"{name} reads {entry['hash']}")
        entry["checked"] = today
        entry.pop("pending", None)
    write(root, CONDITIONS, conditions)
    return 0


# --- terms


def read(url: str) -> tuple[str, str]:
    """The hash of a page's words, and the date it gives itself."""
    request = urllib.request.Request(
        url, headers={"User-Agent": "Mozilla/5.0 (compatible)", "Accept-Language": "en"}
    )
    with urllib.request.urlopen(request, timeout=30) as reply:
        body, kind = reply.read(), reply.headers.get_content_type()
    if kind != "text/html":
        return digest(body), ""
    page = body.decode("utf-8", "replace")
    main = re.search(r"(?is)<main\b.*</main>", page)
    markup = r"(?is)<(script|style|svg|noscript|template)\b.*?</\1>|<!--.*?-->|<[^>]+>"
    words = " ".join(
        html.unescape(re.sub(markup, " ", main[0] if main else page)).split()
    )
    if len(words) < 500:
        raise ValueError("the page shows its text only in a browser")
    dated = re.search(
        r"(?i)(?:effective|updated)[^.]{0,20}?(\w+ \d{1,2},? \d{4}|\d{4}-\d\d-\d\d)",
        words,
    )
    return digest(words.encode()), dated[1] if dated else ""


def terms(root: Path, today: str) -> int:
    conditions = load(root, CONDITIONS)
    topics, pages = conditions["topics"], conditions["pages"]
    tools = load(root, CLI_TERMS)["tools"]
    lines: dict[str, list[str]] = {}

    def look(url: str) -> tuple[str, str, str]:
        page = pages[url]
        if (due := due_of(page)) == "":
            return "unreadable", "a person has to read it, but it has no due", ""
        if due:
            return ("due" if due <= today else "earlier"), due, ""
        try:
            seen, dated = read(url)
        except (OSError, ValueError, http.client.HTTPException) as error:
            return "unreadable", str(error), ""
        if seen == page.get("hash"):
            return "same", "", seen
        dates = f"dated {dated or '-'}, was {page.get('dated') or '-'}"
        return "changed", f"{dates}, reads {seen}", seen

    def add(state: str, name: str, detail: str, pending: dict, seen: str = "") -> None:
        if (
            state not in ("same", "earlier")
            and pending.get("hash", "") == seen
            and pending.get("until", "") > today
        ):
            detail = f"{state} since {pending['since']}: {pending['note']}"
            state = "waiting"
        lines.setdefault(state, []).append(f"{name}: {detail}")

    with ThreadPoolExecutor(8) as pool:
        for url, (state, detail, seen) in zip(
            pages, pool.map(look, pages), strict=True
        ):
            users = [name for name, entry in topics.items() if url in entry["pages"]]
            name = f"{url} ({', '.join(users) or 'cli_terms.json'})"
            about = f".{routes(tools, users, url)}" if state == "changed" else ""
            add(state, name, detail + about, pages[url].get("pending", {}), seen)
    for topic, entry in topics.items():
        if entry["due"] <= today:
            add(
                "due",
                topic,
                f"{entry['due']}. {entry['recheck']}{routes(tools, [topic])}",
                entry.get("pending", {}),
            )
    print(f"commit {run(root, 'git', 'rev-parse', 'HEAD').strip()}, {today}")
    print(f"{len(lines.get('same', []))} of {len(pages)} pages are as reviewed")
    for state, title in {
        "changed": "Changed since the review: read them, a change alone decides nothing",
        "unreadable": "Not checked, as they could not be read",
        "due": "Due for a check by a person",
        "waiting": "Known, and waiting for a decision",
        "earlier": "Not read automatically: the last review counts until they are due",
    }.items():
        if state in lines:
            print(f"\n{title} ({len(lines[state])}):")
            print("\n".join(f"- {line}" for line in lines[state]))
    return bool(lines.keys() & {"changed", "unreadable", "due"})


def main() -> int:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("command", choices=("check", "update", "terms"))
    parser.add_argument("reviewed", nargs="*")
    parser.add_argument(
        "--root", type=Path, default=Path(__file__).resolve().parents[1]
    )
    parser.add_argument("--today", default=datetime.date.today().isoformat())
    args = parser.parse_args()
    try:
        if args.command == "check":
            return check(args.root)
        if args.command == "update":
            if args.reviewed:
                return accept(args.root, args.today, args.reviewed)
            return update(args.root)
        return terms(args.root, args.today)
    except (
        *(OSError, LookupError, ValueError, RuntimeError),
        http.client.HTTPException,
    ) as error:
        print(f"Not checked: {type(error).__name__}: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())

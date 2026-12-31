#!/usr/bin/env python3
"""Compare third-party software and the terms of services with their review.

    licenses.py check               what the checkout uses, against its review
    licenses.py update              write down the packages and files check found;
                                    the new and changed ones wait for a license
    licenses.py update REVIEWED..   accept these topics with the code they watch,
                                    their removal, or these pages, as they are now
    licenses.py terms               the services' pages, whether their links still
                                    lead there, and the due dates, today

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
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.parse import urlsplit

PACKAGES = "records/licenses/packages.json"
CONDITIONS = "records/licenses/conditions.json"
CLI_TERMS = "guildbotics/templates/locales/intelligences/cli_terms.json"
SERVICE_TERMS = "guildbotics/templates/locales/intelligences/service_terms.json"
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
LINK = re.compile(r"\]\((https?://[^)\s]+)\)")
# What a file downloads, runs or connects to.
OUTSIDE = re.compile(
    r"""(?:https?|wss?)://(?!127\.|json-schema\.org|www\.w3\.org|github\.com/GuildBotics/)"""
    r"""(?:[\w-]+\.)+(?!(?:test|invalid|internal)\b)[a-z]+[^\s"'`<>)\\,|]*"""
    r"""|\buses: [\w-]+/\S+@\S+|^FROM .+|\bARG \w+=\S+|\b[0-9a-f]{64}\b"""
    r"""|\b(?:ghcr|docker)\.io/[^\s"'`)]+|\b\w+:[\w.-]+-(?:bookworm|trixie)\b"""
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


def load(root: Path, name: str) -> dict:
    return json.loads((root / name).read_text("utf-8"))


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


# --- The pages people open


def guidance(root: Path) -> dict[str, dict]:
    """What people read, by the tool, the service or "common" it is told of."""
    terms = load(root, CLI_TERMS)
    return (
        {"common": {"basic": terms.get("common", [])}}
        | terms["tools"]
        | load(root, SERVICE_TERMS)
    )


def opened(root: Path) -> dict[str, set[str]]:
    """Who names each link that people open, with its section."""
    found: dict[str, set[str]] = {}
    for who, told in guidance(root).items():
        named = {link["url"] for link in told.get("links", [])}
        named |= {source["url"] for source in told.get("sources", {}).values()}
        for paragraph in (*told.get("basic", []), *told.get("details", [])):
            named |= {url for text in paragraph.values() for url in LINK.findall(text)}
        for url in named:
            found.setdefault(url, set()).add(who)
    return found


def mistold(root: Path) -> list[str]:
    """What one language tells and the other does not, by its links and texts."""
    problems = []
    for who, told in guidance(root).items():
        labels = [link["label"] for link in told.get("links", [])]
        paragraphs = [*told.get("basic", []), *told.get("details", [])]
        for text in (*paragraphs, *labels):
            en, ja = text.get("en", ""), text.get("ja", "")
            if not en.strip() or not ja.strip():
                problems.append(f"{who}: not in both languages: {en.strip() or ja}")
            elif sorted(LINK.findall(en)) != sorted(LINK.findall(ja)):
                problems.append(f"{who}: the languages link to other pages: {en}")
    return problems


def unwatched(root: Path, topics: dict) -> list[str]:
    """What people read that could change with no review of it."""
    shared, services = load(root, CLI_TERMS), load(root, SERVICE_TERMS)
    shown = [f"{CLI_TERMS}#tools.{name}" for name in shared.pop("tools")]
    shown += [f"{CLI_TERMS}#{part}" for part in shared]
    shown += [f"{SERVICE_TERMS}#{name}" for name in services]
    watched = {place for topic in topics.values() for place in topic["code"]}
    return [f"{place}: no topic watches it" for place in shown if place not in watched]


# --- check and update


def judgment(topic: dict) -> str:
    """The hash of what a topic says and watches, without what follows from it."""
    follows = {"code", "checked", "pending", "open"}
    said = {key: topic[key] for key in topic.keys() - follows}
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


def left_out(topics: dict, names: list[str]) -> str:
    """What the guidance does not tell of the topics, and until when."""
    told = "; ".join(
        f"{item}, until {entry['until']}"
        for name in names
        for item, entry in topics[name].get("omitted", {}).items()
    )
    return f" Not told to people: {told}." if told else ""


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
                f"{routes(tools, [topic])}{left_out(topics, [topic])}"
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
            f"{topic}: it leaves out {item} without a reason and an end"
            for item, left in (entry or {}).get("omitted", {}).items()
            if not left.get("why") or not left.get("until")
        ]
    problems += [
        f"{url}: it has no due" for url, page in pages.items() if due_of(page) == ""
    ]
    problems += [
        f"{url}: nothing says what a person checks there"
        for url, page in pages.items()
        if due_of(page) and not page.get("ask")
    ]
    problems += [
        f"{url}: its text is read at {page['text']}, which is not among the pages"
        for url, page in pages.items()
        if page.get("text", url) not in pages
    ]
    problems += mistold(root) + unwatched(root, topics)
    problems += [
        f"{use}: it accepts licenses without a reason"
        for use, entry in record["accepted"].items()
        if not entry.get("why")
    ]
    cited = [(topic, url) for topic, entry in topics.items() for url in entry["pages"]]
    cited += [(who, url) for url, names in opened(root).items() for who in names]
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
        if not re.search(
            rf"[@ ]{re.escape(terms['version'])}\s",
            f"{tool['package']}\n{tool['install']}\n",
        ):
            problems.append(
                f"{tool['name']}: its terms were read for {terms['version']}, not for the pin"
            )
    problems += [
        f"{who}: {url} is not among the pages"
        for who, url in sorted(cited)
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


def accept(root: Path, today: str, reviewed: list[str], terms_reviewed: bool) -> int:
    conditions, links = load(root, CONDITIONS), sections(root)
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
            page = Page(name)
            if lost := links.get(name, set()) - page.sections:
                raise ValueError(f"{name}: it has no {', '.join(sorted(lost))}")
            entry.pop("leads", None)
            if page.leads != name:
                entry["leads"] = page.leads
                print(f"{name} leads to {page.leads}")
            if "text" not in entry:
                entry["hash"], entry["dated"] = page.read()
                print(f"{name} reads {entry['hash']}")
        if name in conditions["pages"] or terms_reviewed:
            entry["checked"] = today
        entry.pop("pending", None)
    write(root, CONDITIONS, conditions)
    return 0


# --- terms


class Page:
    """A page as it is now: where its link leads, its sections and its words."""

    def __init__(self, url: str):
        request = urllib.request.Request(
            url,
            headers={"User-Agent": "Mozilla/5.0 (compatible)", "Accept-Language": "en"},
        )
        with urllib.request.urlopen(request, timeout=30) as reply:
            self.body, self.leads = reply.read(), reply.geturl()
            self.html = reply.headers.get_content_type() == "text/html"
        self.text = self.body.decode("utf-8", "replace") if self.html else ""
        self.sections = {
            # GitHub puts this before the ones of a file it shows.
            html.unescape(name).removeprefix("user-content-")
            for name in re.findall(
                r"""<[^>]*?\s(?:id|name)=["']?([^"'\s>]+)""", self.text
            )
        }

    def read(self) -> tuple[str, str]:
        """The hash of its words, and the date it gives itself."""
        if not self.html:
            return digest(self.body), ""
        main = re.search(r"(?is)<main\b.*</main>", self.text)
        markup = (
            r"(?is)<(script|style|svg|noscript|template)\b.*?</\1>|<!--.*?-->|<[^>]+>"
        )
        words = " ".join(
            html.unescape(re.sub(markup, " ", main[0] if main else self.text)).split()
        )
        # A help page counts the days since its last change, which changes daily.
        words = re.sub(r"\bUpdated:? [\w ]{1,20} ago\b", "", words)
        if len(words) < 500:
            raise ValueError("the page shows its text only in a browser")
        dated = re.search(
            r"(?i)(?:effective|updated)[^.]{0,20}?(\w+ \d{1,2},? \d{4}|\d{4}-\d\d-\d\d)",
            words,
        )
        return digest(words.encode()), dated[1] if dated else ""


def sections(root: Path) -> dict[str, set[str]]:
    """The sections that the links people open name, by their page."""
    found: dict[str, set[str]] = {}
    for url in opened(root):
        page, _, section = url.partition("#")
        if section:
            found.setdefault(page, set()).add(section)
    return found


def terms(root: Path, today: str) -> int:
    conditions = load(root, CONDITIONS)
    topics, pages = conditions["topics"], conditions["pages"]
    tools = load(root, CLI_TERMS)["tools"]
    lines: dict[str, list[str]] = {}
    follow: dict[str, list[str]] = {}
    latest = datetime.date.fromisoformat(today) + datetime.timedelta(days=14)

    links = sections(root)
    openers: dict[str, set[str]] = {}
    for url, names in opened(root).items():
        openers.setdefault(url.partition("#")[0], set()).update(names)

    def look(url: str) -> list[tuple[str, str, str]]:
        """What became of the link, apart from what became of its text."""
        page = pages[url]
        if (due := due_of(page)) == "":
            return [("unreadable", "a person has to read it, but it has no due", "")]
        if due:
            state = "due" if due <= today else "earlier"
            return [(state, f"{due}. {page.get('ask')}", "")]
        found = []
        try:
            now = Page(url)
            if now.leads != (was := page.get("leads", url)):
                found.append(("moved", f"leads to {now.leads}, was {was}", now.leads))
            if lost := sorted(links.get(url, set()) - now.sections):
                gone = ", ".join(lost)
                found.append(("lost", f"no section {gone}", gone))
            if "text" in page:
                return found or [("same", "", "")]
            seen, dated = now.read()
        except urllib.error.HTTPError as error:
            if error.code in (404, 410):
                return [("dead", str(error), "dead")]
            return [("unreadable", str(error), "unread")]
        except (OSError, ValueError, http.client.HTTPException) as error:
            return [*found, ("unreadable", str(error), "unread")]
        if seen != page.get("hash"):
            dates = f"dated {dated or '-'}, was {page.get('dated') or '-'}"
            found.append(("changed", f"{dates}, reads {seen}", seen))
        return found or [("same", "", seen)]

    def add(state: str, name: str, detail: str, pending: dict, seen: str = "") -> None:
        """Sort a finding. One that is known waits, but not past its deadline."""
        if state != "same" and seen and f"reads {seen}" not in detail:
            detail += f". Its hash: {seen}"
        if pending:
            deadline = pending.get("deadline", "")
            known = f"since {pending['since']}: {pending['note']}, "
            known += f"until {pending['until']}, deadline {deadline or '-'}"
            last = min(latest.isoformat(), deadline or "9999")
            if state == "earlier":
                state = "undecided"
            if state == "same":
                state, detail = "settled", f"waited {known}"
            elif pending.get("hash", "") == seen and today < pending["until"] <= last:
                state, detail = "waiting", f"{state} {known}"
            else:
                detail += f" Known {known}"
        lines.setdefault(state, []).append(f"{name}: {detail}")

    with ThreadPoolExecutor(8) as pool:
        for url, found in zip(pages, pool.map(look, pages), strict=True):
            users = [name for name, entry in topics.items() if url in entry["pages"]]
            told = sorted(openers.get(url, ()))
            name = f"{url} ({', '.join(users + [f'told of {who}' for who in told])})"
            # A page waits as a whole, whatever was found on it.
            seen = ", ".join(key for *_, key in found if key)
            for state, detail, _ in found:
                about = (
                    f".{routes(tools, users, url)}{left_out(topics, users)}"
                    if state == "changed"
                    else ""
                )
                pending = pages[url].get("pending", {})
                add(state, name, detail + about, pending, seen)
    for topic, entry in topics.items():
        for ticket in filter(None, entry.get("open", "").split(", ")):
            follow.setdefault(ticket, []).append(topic)
        if entry["due"] <= today or "pending" in entry:
            add(
                "due" if entry["due"] <= today else "undecided",
                topic,
                f"{entry['due']}. {entry['recheck']}{routes(tools, [topic])}"
                f"{left_out(topics, [topic])}",
                entry.get("pending", {}),
            )
    if follow:
        lines["open"] = [f"{who}: {', '.join(names)}" for who, names in follow.items()]
    print(f"commit {run(root, 'git', 'rev-parse', 'HEAD').strip()}, {today}")
    print(f"{len(lines.get('same', []))} of {len(pages)} pages are as reviewed")
    for state, title in {
        "dead": "Dead links: find where the page went",
        "lost": "Sections that are gone from their page: the link opens only its top",
        "moved": "Links that lead elsewhere than when they were reviewed",
        "changed": "Changed since the review: read them, a change alone decides nothing",
        "unreadable": "Not checked, as they could not be read",
        "due": "Due for a check by a person",
        "undecided": "Undecided",
        "settled": "As reviewed again: take the pending entry out",
        "waiting": "Known, and waiting for a decision",
        "open": "Tickets to follow until their work is done",
        "earlier": "Not read automatically: the last review counts until they are due",
    }.items():
        if state in lines:
            print(f"\n{title} ({len(lines[state])}):")
            print("\n".join(f"- {line}" for line in lines[state]))
    return bool(lines.keys() - {"same", "waiting", "open", "earlier"})


def main() -> int:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("command", choices=("check", "update", "terms"))
    parser.add_argument("reviewed", nargs="*")
    parser.add_argument(
        "--terms-reviewed",
        action="store_true",
        help="Record a fresh review of the terms for every named topic.",
    )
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
                return accept(args.root, args.today, args.reviewed, args.terms_reviewed)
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

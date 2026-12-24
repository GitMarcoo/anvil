#!/usr/bin/env python3
"""Sends Claude Code sessions from this Mac to Brain2.

Only projects listed in the config are read. Secrets are removed here, before
anything leaves the Mac. Runs from launchd every 30 minutes; safe to run by hand:

    brain2-collect.py --dry-run     # show what would be sent, send nothing
    brain2-collect.py               # send new and changed sessions

In an Anvil sandbox, every project is included and no config is needed:

    BRAIN2_INGEST_TOKEN=... brain2-collect.py --source anvil --all-projects \
        --url https://brain2.example.com/ingest

Or, so the token never enters the sandbox, print the scrubbed envelope of one
transcript and let the Anvil server send it:

    brain2-collect.py --source anvil --print <transcript.jsonl>

Config: ~/.config/brain2/collect.json. Token: macOS Keychain, service
"brain2-ingest", or BRAIN2_INGEST_TOKEN. Python 3.9 standard library only, so the Mac's own python3 works.
"""

import argparse
import gzip
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.request
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from scrub import scrub, scrub_all  # noqa: E402

SOURCE = "claude-code-mac"  # --source changes it
CONFIG = Path.home() / ".config/brain2/collect.json"
STATE = Path.home() / ".local/state/brain2/collect-state.json"
PROJECTS = Path.home() / ".claude/projects"
RESULT_CHARS = 2000
SUMMARY_CHARS = 300
REMINDER = re.compile(r"<system-reminder>.*?</system-reminder>", re.S)
# Slash commands and their output, not something the user wrote.
WRAPPER = re.compile(r"^\s*<(command-[a-z-]+|local-command-[a-z-]+|bash-[a-z-]+)>", re.S)


def project_name(cwd, fallback):
    """The repository name from the git remote, else the folder name.

    Anvil checks every repository out as .../repo, so the folder says nothing there.
    """
    if not cwd:
        return fallback
    try:
        remote = subprocess.run(
            ["git", "-C", cwd, "remote", "get-url", "origin"],
            capture_output=True, text=True, timeout=10,
        ).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        remote = ""
    name = re.sub(r"\.git$", "", remote.rstrip("/")).rsplit("/", 1)[-1].rsplit(":", 1)[-1]
    return name or Path(cwd).name or fallback


def project_key(folder):
    """~/.claude/projects/-Users-me-IdeaProjects-x becomes IdeaProjects-x."""
    home = re.sub(r"[/.]", "-", str(Path.home())) + "-"
    return folder[len(home):] if folder.startswith(home) else folder.lstrip("-")


def summarize_input(name, data, counts=None):
    # Scrubbed before it is cut short, so a secret cut in half is still found.
    # (Anvil's copy; Brain2's own collector scrubs after cutting.)
    if not isinstance(data, dict):
        return scrub(str(data), counts)[:SUMMARY_CHARS]
    for field in ("command", "file_path", "notebook_path", "path", "pattern", "url", "query"):
        if isinstance(data.get(field), str):
            return scrub(data[field], counts)[:SUMMARY_CHARS]
    return scrub(json.dumps(data, ensure_ascii=False), counts)[:SUMMARY_CHARS]


def result_text(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(b.get("text", "") for b in content if isinstance(b, dict))
    return ""


def convert(record, tool_names, counts=None):
    """One transcript record as a list of envelope content blocks."""
    content = record.get("message", {}).get("content")
    if isinstance(content, str):
        content = [{"type": "text", "text": content}]
    blocks = []
    for block in content or []:
        kind = block.get("type") if isinstance(block, dict) else None
        if kind == "text":
            text = REMINDER.sub("", block.get("text") or "").strip()
            if text and not WRAPPER.match(text):
                blocks.append({"type": "text", "text": text})
        elif kind == "tool_use":
            tool_names[block.get("id")] = block.get("name")
            blocks.append({
                "type": "tool_call",
                "name": block.get("name"),
                "input_summary": summarize_input(block.get("name"), block.get("input"), counts),
            })
        elif kind == "tool_result":
            text = scrub(REMINDER.sub("", result_text(block.get("content"))).strip(), counts)
            blocks.append({
                "type": "tool_result",
                "name": tool_names.get(block.get("tool_use_id")),
                "truncated": len(text) > RESULT_CHARS,
                "text": text[:RESULT_CHARS],
            })
        elif kind == "image":
            blocks.append({"type": "text", "text": "[image]"})
        # thinking blocks and anything unknown are left out
    return blocks


def envelope(path, project, private):
    """The session in brain2.ingest/v1 form, or None when there is nothing to send."""
    records = []
    with open(path, encoding="utf-8", errors="replace") as file:
        for line in file:
            try:
                records.append(json.loads(line))
            except ValueError:
                continue
    title, meta, models, messages, unknown, tool_names = None, {}, set(), [], 0, {}
    counts = {}
    for record in records:
        kind = record.get("type")
        if kind == "ai-title":
            title = record.get("aiTitle") or title
            continue
        if kind not in ("user", "assistant"):
            unknown += 1
            continue
        if record.get("isSidechain") or record.get("isMeta") or record.get("isCompactSummary"):
            continue
        if not meta:
            meta = record
        model = record.get("message", {}).get("model")
        if model and not model.startswith("<"):
            models.add(model)
        blocks = convert(record, tool_names, counts)
        if blocks and record.get("uuid"):
            messages.append({
                "id": record["uuid"],
                "parent_id": record.get("parentUuid"),
                "role": record.get("message", {}).get("role") or kind,
                "timestamp": record.get("timestamp"),
                "content": blocks,
            })
    if not messages:
        return None
    first = next(
        (b["text"] for m in messages if m["role"] == "user"
         for b in m["content"] if b["type"] == "text"),
        "",
    )
    if "#no-brain2" in first:
        return None
    item = {
        "schema": "brain2.ingest/v1",
        "kind": "coding_session",
        "source": SOURCE,
        "external_id": meta.get("sessionId") or path.stem,
        "created_at": messages[0]["timestamp"],
        "updated_at": messages[-1]["timestamp"],
        "retention": "full",
        "external_processing": "deny" if private else "allow",
        "metadata": {
            "title": scrub(title, counts) if title
            # Scrubbed before it is cut, or part of a secret could stay.
            else scrub(first.splitlines()[0], counts)[:80] if first else "Untitled session",
            "app": {"name": "claude-code", "version": meta.get("version")},
            "models": sorted(models),
            "cwd": meta.get("cwd"),
            "git": {"branch": meta.get("gitBranch")},
            "projects": [project_name(meta.get("cwd"), project)],
            "private": private,
            "unknown_records": unknown,
        },
        "messages": scrub_all(messages, counts),
    }
    item["metadata"]["redactions"] = counts
    return item


def token():
    if os.environ.get("BRAIN2_INGEST_TOKEN"):
        return os.environ["BRAIN2_INGEST_TOKEN"]
    try:
        return subprocess.run(
            ["security", "find-generic-password", "-s", "brain2-ingest", "-a", SOURCE, "-w"],
            check=True, capture_output=True, text=True,
        ).stdout.strip()
    except (OSError, subprocess.CalledProcessError):
        sys.exit("No token in the Keychain. Run install.sh, or seal-ingest.sh on this Mac.")


def send(url, secret, item):
    body = gzip.compress(json.dumps(item, ensure_ascii=False).encode())
    request = urllib.request.Request(
        url.rstrip("/") + "/v1/items",
        body,
        {
            "Authorization": f"Bearer {secret}",
            "Content-Type": "application/json",
            "Content-Encoding": "gzip",
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=120) as response:
            return json.load(response).get("status", "ok")
    except urllib.error.HTTPError as error:
        if error.code == 409:
            return "forgotten"  # removed on the server on purpose; don't send again
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--dry-run", action="store_true", help="show what would be sent")
    parser.add_argument("--source", default=SOURCE, help=f"source name (default {SOURCE})")
    parser.add_argument("--all-projects", action="store_true", help="include every project")
    parser.add_argument("--url", help="ingest URL, instead of the one in the config")
    parser.add_argument("--print", dest="print_file", metavar="TRANSCRIPT",
                        help="print one transcript's envelope as JSON, send nothing")
    args = parser.parse_args()
    globals()["SOURCE"] = args.source

    if args.print_file:
        path = Path(args.print_file)
        item = envelope(path, path.parent.name, False)
        if item is None:
            sys.exit(3)  # nothing to send: empty, or #no-brain2
        json.dump(item, sys.stdout, ensure_ascii=False)
        return

    config = json.loads(CONFIG.read_text()) if CONFIG.exists() else {}
    if args.url:
        config["url"] = args.url
    if "url" not in config and not args.dry_run:
        sys.exit(f"No url: create {CONFIG} (see install.sh) or pass --url.")
    modes = config.get("projects", {})
    state = json.loads(STATE.read_text()) if STATE.exists() else {}
    secret = None if args.dry_run else token()
    sent = failed = 0

    for folder in sorted(PROJECTS.iterdir()) if PROJECTS.is_dir() else []:
        key = project_key(folder.name)
        mode = modes.get(key, "include" if args.all_projects else "leave-out")
        if mode not in ("include", "private") or not folder.is_dir():
            continue
        for path in sorted(folder.glob("*.jsonl")):
            stat = path.stat()
            mark = f"{stat.st_size}:{stat.st_mtime_ns}"
            seen = f"{SOURCE}:{path}"
            if state.get(seen) == mark and not args.dry_run:
                continue
            item = envelope(path, key.split("-", 1)[-1], mode == "private")
            if item is None:
                state[seen] = mark
                continue
            if args.dry_run:
                print(f"{mode:8} {item['metadata']['projects'][0][:24]:24} {item['metadata']['title'][:50]:50} "
                      f"{len(item['messages']):4} messages, redacted {item['metadata']['redactions'] or 'nothing'}")
                continue
            try:
                status = send(config["url"], secret, item)
            except (OSError, ValueError) as error:
                failed += 1
                print(f"failed {path.name}: {error}", file=sys.stderr)
                continue
            state[seen] = mark
            sent += status == "archived"
    if not args.dry_run:
        STATE.parent.mkdir(parents=True, exist_ok=True)
        tmp = STATE.with_suffix(".tmp")
        tmp.write_text(json.dumps(state, indent=1))
        os.replace(tmp, STATE)
        print(f"{sent} sessions sent, {failed} failed.")
    sys.exit(1 if failed else 0)


if __name__ == "__main__":
    main()

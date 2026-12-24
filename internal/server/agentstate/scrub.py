"""Removes secrets from text before it is stored.

Shared by the Mac collector, which scrubs before anything leaves the Mac, and
the ingest service, which scrubs again. Patterns catch known token formats and
values assigned to names like password or token. A password typed as plain
text in a sentence is not caught.
"""

import re

PATTERNS = [
    ("private-key", re.compile(
        r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\Z)", re.S
    )),
    ("livesync-setup-uri", re.compile(r"obsidian://setuplivesync\?\S+")),
    ("anthropic-key", re.compile(r"\bsk-ant-[A-Za-z0-9_-]{20,}")),
    ("openai-key", re.compile(r"\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,}")),
    ("github-token", re.compile(r"\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})")),
    ("gitlab-token", re.compile(r"\bglpat-[A-Za-z0-9_-]{20,}")),
    ("slack-token", re.compile(r"\bxox[abposr]-[A-Za-z0-9-]{10,}")),
    ("aws-key", re.compile(r"\b(?:AKIA|ASIA)[0-9A-Z]{16}\b")),
    ("jwt", re.compile(r"\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}")),
    ("age-key", re.compile(r"\bAGE-SECRET-KEY-1[0-9A-Z]{50,}")),
]
# user:password@ in URLs, or a token alone (16 or more characters with a digit;
# git@ and other names stay). The scheme and host stay.
URL_LOGIN = re.compile(
    r"\b([a-z][a-z0-9+.-]{0,30}://)(?!\[REDACTED)"
    r"(?:[^\s/:@]*:[^\s/@]+|(?=[^\s/:@]*[0-9])[^\s/:@]{16,}:?)@"
)
# Authorization headers and similar.
BEARER = re.compile(
    r"(?i)\b(bearer|basic|authorization[\"'\\]*\s*[:=]\s*[\"'\\]*token)\s+[A-Za-z0-9._~+/=-]{16,}"
)
# password=..., "api_key": "...", TOKEN: ... The name stays, the value goes. A
# quoted value runs to its closing quote; in JSON inside a string the quotes are
# escaped themselves (\"), and the same number of backslashes closes it.
# Only the name from its keyword on is matched, as what comes before it stays
# anyway, and repeats have a limit: long text must not take quadratic time.
NAME = (
    r"(?i)((?:(?:password|passwd|passphrase|secret|token|api[_-]?key|private[_-]?key|access[_-]?key"
    r"|credential)[A-Za-z0-9_.-]{0,128}|[_.-]pass)(?:\\{0,16}[\"'])?[ \t]{0,16}[:=][ \t]{0,16})"
)
QUOTED = re.compile(
    NAME + r"(?P<open>(?P<slashes>\\{0,16})(?P<quote>[\"']))"
    r"(?P<value>(?:(?!(?P=slashes)(?P=quote))(?:\\.|[^\\\r\n])){8,}?)(?P=slashes)(?P=quote)"
)
# Without quotes it can have escaped characters (\$, \!); an escaped quote ends
# it, and a \n in JSON is hidden with it, but doesn't start one.
ASSIGNED = re.compile(
    NAME + r"(?P<value>(?!\\+[nrt])(?:[^\s\"',;(){}\[\]<>\\]|\\+[^\s\"'\\]){8,})"
)
# Long random-looking strings: upper and lower case and digits, 40+ characters.
RANDOM = re.compile(
    r"(?<![A-Za-z0-9+_=-])(?=[A-Za-z0-9+_=-]*[A-Z])(?=[A-Za-z0-9+_=-]*[a-z])"
    r"(?=[A-Za-z0-9+_=-]*[0-9])[A-Za-z0-9+_=-]{40,}"
)


def looks_random(value):
    """Not a name made of words, like -Users-me-GolandProjects-Anvil."""
    parts = [part for part in re.split(r"[-_]", value) if part]
    return not (len(parts) >= 4 and max(map(len, parts)) < 20)


def looks_secret(value):
    """A value worth hiding: not a plain word, a variable or a placeholder."""
    if value.startswith(("$", "%", "<", "os.", "env.", "process.", "REDACTED", "[REDACTED")):
        return False
    if re.fullmatch(r"[a-z_]+|[A-Z_]+|\*+|x+|\.+", value):
        return False
    return True


def scrub(text, counts=None):
    """Returns text with secrets replaced by [REDACTED:kind]."""
    if not text:
        return text

    def mark(kind, keep=""):
        if counts is not None:
            counts[kind] = counts.get(kind, 0) + 1
        return f"{keep}[REDACTED:{kind}]"

    for kind, pattern in PATTERNS:
        text = pattern.sub(lambda m, kind=kind: mark(kind), text)
    text = URL_LOGIN.sub(lambda m: mark("url-login", m.group(1)) + "@", text)
    text = BEARER.sub(lambda m: mark("auth-header", m.group(1) + " "), text)
    text = QUOTED.sub(
        lambda m: mark("assigned-secret", m.group(1) + m["open"]) + m["open"]
        if looks_secret(m["value"]) else m.group(0),
        text,
    )
    text = ASSIGNED.sub(
        lambda m: mark("assigned-secret", m.group(1))
        if looks_secret(m["value"]) else m.group(0),
        text,
    )
    text = RANDOM.sub(
        lambda m: mark("random-string") if looks_random(m.group(0)) else m.group(0), text
    )
    return text


def scrub_all(value, counts=None):
    """Scrubs every string inside lists and dicts."""
    if isinstance(value, str):
        return scrub(value, counts)
    if isinstance(value, list):
        return [scrub_all(item, counts) for item in value]
    if isinstance(value, dict):
        return {key: scrub_all(item, counts) for key, item in value.items()}
    return value

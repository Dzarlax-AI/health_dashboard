#!/usr/bin/env python3
"""Reject text that describes a private deployment in this public repository.

The repository is public. Production hostnames, server paths, internal
addresses, database and container names, and the names of the people whose
profiles a deployment serves belong in the private deployment repository,
not here.

Checks:
  * generic rules (server home paths, internal IPv4 outside the example
    ranges used by tests, subdomains of the maintainer's domain);
  * exact denied terms, stored only as SHA-256 hashes of the lower-cased
    word in scripts/leak-guard/denied-sha256.txt, so the list itself does
    not disclose them. More terms can be supplied without committing them,
    one per line, in the LEAK_GUARD_TERMS environment variable or the file
    named by LEAK_GUARD_TERMS_FILE.

Usage:
  scripts/check-public-leaks.py              # every tracked file
  scripts/check-public-leaks.py FILE...      # only these files
  scripts/check-public-leaks.py --staged     # staged content, as it will be committed
  scripts/check-public-leaks.py --stdin NAME # text on stdin (commit message)
  scripts/check-public-leaks.py --hash WORD  # print the hash line for WORD

A finding names the file, the line and the rule, never the matched text.
A line may opt out with the marker `leak-guard: allow` when the match is
intentional. Paths in scripts/leak-guard/allow-paths.txt are skipped.
"""
import fnmatch
import hashlib
import ipaddress
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
GUARD_DIR = os.path.join(ROOT, "scripts", "leak-guard")
HASH_FILE = os.path.join(GUARD_DIR, "denied-sha256.txt")
ALLOW_FILE = os.path.join(GUARD_DIR, "allow-paths.txt")
ALLOW_MARKER = "leak-guard: allow"
MAX_BYTES = 2_000_000

RULES = [
    ("server-path", re.compile(r"/root/[A-Za-z0-9_.-]"),
     "a path in a server home directory; write <deploy-dir> instead"),
    ("maintainer-subdomain", re.compile(r"\b[a-z0-9-]+\.dzarlax\.dev\b", re.I),
     "a deployment hostname; use example.com or ${HEALTH_HOST}"),
]

IPV4 = re.compile(r"(?<![\d.])(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})(?![\d.])")
# Example ranges tests may use freely.
EXAMPLE_NETS = [ipaddress.ip_network(n) for n in (
    "10.0.0.0/16", "172.16.0.0/16", "192.168.0.0/23", "100.64.0.0/16",
    "127.0.0.0/8", "0.0.0.0/8", "169.254.0.0/16",
    "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
)]
INTERNAL_NETS = [ipaddress.ip_network(n) for n in (
    "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10",
)]

WORD = re.compile(r"[\w.-]+", re.UNICODE)
PIECE = re.compile(r"[._-]+")


def sha(word):
    return hashlib.sha256(word.encode("utf-8")).hexdigest()


def load_hashes():
    hashes = set()
    if os.path.exists(HASH_FILE):
        for line in open(HASH_FILE, encoding="utf-8"):
            line = line.split("#", 1)[0].strip()
            if line:
                hashes.add(line.lower())
    extra = os.environ.get("LEAK_GUARD_TERMS", "")
    path = os.environ.get("LEAK_GUARD_TERMS_FILE")
    if path:
        # A configured list that cannot be read must not pass as "no findings".
        try:
            with open(path, encoding="utf-8") as stream:
                extra += "\n" + stream.read()
        except (OSError, UnicodeDecodeError) as err:
            sys.exit(f"leak-guard: cannot read LEAK_GUARD_TERMS_FILE: {type(err).__name__}")
    for term in extra.splitlines():
        term = term.strip().lower()
        if term and not term.startswith("#"):
            hashes.add(sha(term))
    return hashes


def load_allow():
    pats = []
    if os.path.exists(ALLOW_FILE):
        for line in open(ALLOW_FILE, encoding="utf-8"):
            line = line.split("#", 1)[0].strip()
            if line:
                pats.append(line)
    return pats


def allowed(path, pats):
    return any(fnmatch.fnmatch(path, p) for p in pats)


def internal_ip(text):
    try:
        ip = ipaddress.ip_address(text)
    except ValueError:
        return False
    if any(ip in n for n in EXAMPLE_NETS):
        return False
    return any(ip in n for n in INTERNAL_NETS)


def scan_text(name, text, hashes):
    findings = []
    for no, line in enumerate(text.splitlines(), 1):
        if ALLOW_MARKER in line:
            continue
        for rule, rx, hint in RULES:
            if rx.search(line):
                findings.append((name, no, rule, hint))
        for m in IPV4.finditer(line):
            if internal_ip(m.group(1)):
                findings.append((name, no, "internal-address",
                                 "an internal address of a deployment; use 10.0.0.10 or 100.64.0.10"))
                break
        if hashes:
            for m in WORD.finditer(line):
                token = m.group(0).strip(".-").lower()
                if not token:
                    continue
                cands = {token, *[p for p in PIECE.split(token) if p]}
                hit = next((c for c in cands if sha(c) in hashes), None)
                if hit:
                    findings.append((name, no, "denied-term " + sha(hit)[:8],
                                     "a private name (person, host, database or container); "
                                     "use a neutral one such as health_tenant_a or example.com"))
                    break
    return findings


def tracked_files():
    out = subprocess.run(["git", "-C", ROOT, "ls-files", "-z"], check=True,
                         capture_output=True).stdout
    return [p for p in out.decode("utf-8").split("\0") if p]


def read(path):
    full = os.path.join(ROOT, path)
    if not os.path.isfile(full) or os.path.islink(full) or os.path.getsize(full) > MAX_BYTES:
        return None
    with open(full, "rb") as stream:
        return decode(stream.read())


def decode(data):
    if b"\0" in data[:8192]:
        return None
    return data.decode("utf-8", errors="replace")


def git_out(*args):
    return subprocess.run(["git", "-C", ROOT, *args], check=True, capture_output=True).stdout


def staged_files():
    out = git_out("diff", "--cached", "--name-only", "--diff-filter=ACMR", "-z")
    return [p for p in out.decode("utf-8").split("\0") if p]


def read_staged(path):
    """Text of the index blob: what the commit will hold, not the working copy."""
    entry = git_out("--literal-pathspecs", "ls-files", "-s", "-z", "--", path).decode("utf-8")
    mode, blob = entry.split()[:2]
    if mode not in ("100644", "100755") or int(git_out("cat-file", "-s", blob)) > MAX_BYTES:
        return None
    return decode(git_out("cat-file", "blob", blob))


def main(argv):
    if argv[:1] == ["--hash"] and len(argv) == 2:
        print(sha(argv[1].strip().lower()))
        return 0
    hashes = load_hashes()
    findings = []
    if argv[:1] == ["--stdin"]:
        name = argv[1] if len(argv) > 1 else "<stdin>"
        findings = scan_text(name, sys.stdin.read(), hashes)
    else:
        pats = load_allow()
        own = {"scripts/leak-guard/denied-sha256.txt"}
        load = read
        if argv == ["--staged"]:
            paths, load = staged_files(), read_staged
        elif argv:
            paths = [os.path.relpath(os.path.abspath(p), ROOT) for p in argv]
        else:
            paths = tracked_files()
        for path in paths:
            if path in own or path.startswith("vendor/") or allowed(path, pats):
                continue
            text = load(path)
            if text is not None:
                findings.extend(scan_text(path, text, hashes))
    for name, no, rule, hint in findings:
        print(f"{name}:{no}: [{rule}] {hint}")
    if findings:
        print(f"\nleak-guard: {len(findings)} finding(s). This repository is public: keep "
              "deployment details and people's names in the private deployment repository. "
              f"An intentional match can carry the marker '{ALLOW_MARKER}' on its line.",
              file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

#!/usr/bin/env python3
"""Select the DB tests of the insight light lane (make test-db-insight-light).

  regex PACKAGE   print an anchored go test -run regex for internal/PACKAGE
  list PACKAGE    print the selected test names, one per line

A test is selected when its _test.go file imports a light package
(LIGHT_PACKAGES) or its file name names an insight surface (NAME_WORDS).
Nothing is listed by hand, so a new test in such a file joins the lane by
itself. internal/storage skips scripts/storage-test-quarantine.txt, like the
storage shards. Packages that are light themselves (ai, conclusion, ...) and
internal/notify run whole and need no selection.

Keep LIGHT_PACKAGES in step with scripts/insight-light-paths.sh.
"""

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LIGHT_PACKAGES = ("ai", "insight", "conclusion", "copylint", "screens")
NAME_WORDS = ("insight", "story", "report", "morning", "brief", "phras",
              "narrat", "letter", "conclusion", "journal", "advice", "memory",
              "i18n", "screen")
SELECTABLE = ("storage", "ui")

IMPORT = re.compile(r'"health-receiver/internal/(%s)"' % "|".join(LIGHT_PACKAGES))
TEST = re.compile(r"^func (Test[A-Za-z0-9_]+)\(", re.M)


def quarantine() -> set[str]:
    path = ROOT / "scripts/storage-test-quarantine.txt"
    return {line.strip() for line in path.read_text().splitlines()
            if line.strip() and not line.startswith("#")}


def select(package: str) -> list[str]:
    if package not in SELECTABLE:
        sys.exit(f"unknown package {package!r}; expected one of {SELECTABLE}")
    skip = quarantine() if package == "storage" else set()
    names: set[str] = set()
    for path in sorted((ROOT / "internal" / package).glob("*_test.go")):
        text = path.read_text()
        if IMPORT.search(text) or any(w in path.name for w in NAME_WORDS):
            names.update(TEST.findall(text))
    names -= skip
    if not names:
        sys.exit(f"no insight tests selected in internal/{package}")
    return sorted(names)


def main() -> None:
    if len(sys.argv) != 3 or sys.argv[1] not in ("regex", "list"):
        sys.exit(__doc__)
    names = select(sys.argv[2])
    if sys.argv[1] == "list":
        print("\n".join(names))
    else:
        print("^(" + "|".join(names) + ")$")


if __name__ == "__main__":
    main()

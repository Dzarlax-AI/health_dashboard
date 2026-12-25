# Leak guard

This repository is public. `scripts/check-public-leaks.py` rejects text that
describes a private deployment: server home paths, internal addresses outside
the example ranges, deployment hostnames, and exact private names (people,
hosts, databases, containers).

The `Public Leak Guard` CI job scans the tracked files and the new commit
messages; for a pull request also its branch name, title and description as
they were when the run started. A later edit of the description is not
rescanned. `make leak-guard` scans the tracked files only. CI runs after the
push, so the optional hooks below are the only check before text is public.

- `denied-sha256.txt` holds only SHA-256 hashes of lower-cased denied words.
  Add one with `scripts/check-public-leaks.py --hash WORD`; do not write the
  word itself in the repository, a commit message or a pull request.
- Extra terms can stay out of the repository entirely: the CI job reads the
  `LEAK_GUARD_TERMS` secret (one term per line), and a local run reads
  `LEAK_GUARD_TERMS` or the file named by `LEAK_GUARD_TERMS_FILE` (an
  unreadable file is an error).
- `allow-paths.txt` lists paths that are skipped for now.
- An intentional match can carry `leak-guard: allow` on its line.
- Optional hooks for staged content and commit messages:
  `git config core.hooksPath scripts/git-hooks`.

Use neutral values instead: `example.com`, `${HEALTH_HOST}`, `health_tenant_a`,
`10.0.0.10`, `100.64.0.10`, `<deploy-dir>`. Real deployment files live in the
private deployment repository.

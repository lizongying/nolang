#!/usr/bin/env python3
"""Nolang release helper (read-only by default, mutation only on `apply`).

Repo-agnostic: the repo root is auto-detected from the current working
directory via `git rev-parse --show-toplevel`. Nothing about a specific
project or user is hardcoded; `--repo` overrides the detection.

Subcommands
-----------
status   Read-only snapshot of the repo: branch, origin, HEAD, ahead/behind
         vs the upstream (computed from local refs; --fetch refreshes first),
         last tag, dirty working tree and recent commits. One fixed command
         instead of ad-hoc `git status && git rev-parse ...` chains. No
         network unless --fetch is passed.
plan     Resolve the version to release, list commits since the last tag and
         print the exact commands to run. Never mutates the repo.
         First checks whether the highest local tag has a *published* release
         (/releases/tags/<tag>); if not, the tag push action failed, so it
         REUSES that tag instead of bumping +1 and prints force re-push
         commands. When the repo has no vX.Y.Z tag at all (fresh repo), the
         initial version is INITIAL_VERSION (v0.1.0) instead of an error.
         A dirty working tree is NOT a blocker: pending changes are reported,
         but are NEVER staged automatically -- add only the paths the user
         confirms belong to the release (explicit-path `git add`, never -A).
apply    Prepend a `## vX.Y.Z` section to HISTORY.md and mirror it into the
         docs history pages (CN `docs/docs/history.md` + EN i18n). Enforces
         English, conventional-commit style.
verify   Run ./history.sh with no arguments and print what GitHub Actions will
         publish as the release body.
body     Print the `## vX.Y.Z` section from HISTORY.md (version heading + bullets)
         to stdout -- intended as the release commit message via `git commit -F`.
         Defaults to the topmost (newest) section when --version is omitted.
tag      Create the release tag idempotently (skips if it already points at
         HEAD; --force retargets an existing tag for failed-release reuse).
sync-docs
         Mirror every `## vX.Y.Z` section from HISTORY.md into the docs
         history pages (CN + EN i18n); creates missing target files.
         Idempotent; safe to re-run.

Usage
-----
    release.py status [--repo DIR] [--fetch] [--commits N]
    release.py plan  [--repo DIR] [--version v0.2.33] [--no-release-check]
    release.py apply --version v0.2.33 --body-file /tmp/notes.md [--repo DIR]
    release.py tag   [--repo DIR] [--version v0.2.33] [--force]
    release.py verify [--repo DIR]
    release.py body   [--repo DIR] [--version v0.2.33]
    release.py sync-docs [--repo DIR] [--dry-run]

Exit codes
----------
0   ok
1   bad input / usage error / not a git repo
2   BLOCKED: only on the --update-existing path when a brand-new section would
    be needed (reserved); a dirty working tree is no longer a blocker
3   BLOCKED: changelog body is not English / not conventional-commit style
"""

from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys

TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
HEADER_RE = re.compile(r"^## ")
HISTORY_FILE = "HISTORY.md"
# First release of a repo that has no vX.Y.Z tag yet (instead of refusing).
INITIAL_VERSION = "v0.1.0"
# `status --fetch` must never hang forever (offline / awaiting key approval).
FETCH_TIMEOUT_SECONDS = 120
# Docs history mirrors: CN root docs + English i18n. Each target keeps its own
# locale frontmatter / title / intro prefix; the `## vX.Y.Z` bullet bodies are
# identical (English conventional-commit lines) across locales.
DOCS_HISTORY_TARGETS = [
    {
        "path": "docs/docs/history.md",
        "prefix": (
            "---\n"
            "sidebar_position: 2\n"
            "---\n\n"
            "# 更新日誌\n\n"
            "本頁面收錄 Nolang 各版本的發布紀錄，與倉庫根目錄的 `HISTORY.md` 保持一致。\n\n"
        ),
    },
    {
        "path": "docs/i18n/en/docusaurus-plugin-content-docs/current/history.md",
        "prefix": (
            "---\n"
            "sidebar_position: 2\n"
            "---\n\n"
            "# Changelog\n\n"
            "This page collects Nolang release records for each version, "
            "kept consistent with the root `HISTORY.md`.\n\n"
        ),
    },
]
# Any CJK codepoint (CJK punctuation, kanji/hanzi ranges, fullwidth forms).
CJK_RE = re.compile(
    "[　-〿㐀-䶿一-鿿豈-﫿︰-﹏＀-￯]"
)
# Conventional commit: "- type(scope): description" (scope optional).
CONVENTIONAL_RE = re.compile(
    r"^- (feat|fix|refactor|perf|docs|test|build|ci|chore)"
    r"(\([a-z0-9_.,/+*-]+\))?: \S"
)
ALLOWED_TYPES = "feat|fix|refactor|perf|docs|test|build|ci|chore"
# Inline code spans (`...`), whose contents MDX treats as literal text.
CODE_SPAN_RE = re.compile(r"`[^`]*`")
# The changelog body is mirrored into docs/*.md, which Docusaurus compiles as
# MDX. A bare `{...}` outside a code span is parsed as a JSX expression and
# fails the docs build (e.g. `{tag,data}` -> "ReferenceError: tag is not
# defined"). Fenced/quoted spans are safe; reject only unquoted braces.
BARE_BRACE_CHARS_RE = re.compile(r"[{}]")


def bare_mdx_braces(line: str) -> bool:
    """True when `line` has a `{` or `}` outside any backtick code span."""
    return bool(BARE_BRACE_CHARS_RE.search(CODE_SPAN_RE.sub("", line)))


def detect_repo(explicit: str | None) -> str:
    """Resolve the repo root: --repo if given, else the git toplevel of cwd."""
    start = os.path.abspath(explicit) if explicit else os.getcwd()
    out = subprocess.run(
        ["git", "rev-parse", "--show-toplevel"],
        cwd=start,
        capture_output=True,
        text=True,
    )
    if out.returncode != 0:
        where = explicit if explicit else "the current directory"
        raise SystemExit(f"not inside a git repository: {where}")
    return out.stdout.strip()


def remote_url(repo: str) -> str:
    """URL of `origin`, or '' when there is no origin."""
    out = subprocess.run(
        ["git", "remote", "get-url", "origin"],
        cwd=repo,
        capture_output=True,
        text=True,
    )
    return "" if out.returncode != 0 else out.stdout.strip()


RELEASE_FILES = (HISTORY_FILE, *(t["path"] for t in DOCS_HISTORY_TARGETS))


def releases_url(repo: str, version: str) -> str:
    """Human-browsable URL for the tag on the hosting service, or '' if unknown."""
    url = remote_url(repo)
    if not url:
        return ""
    if url.startswith("git@") and ":" in url:
        host, path = url[4:].split(":", 1)
        url = f"https://{host}/{path}"
    url = url.rstrip("/")
    if url.endswith(".git"):
        url = url[: -len(".git")]
    return f"{url}/releases/tag/{version}"


def run(repo: str, *args: str, strip: bool = True) -> str:
    """Run git in `repo`.

    `strip=False` is required for porcelain output: the leading status space of
    the FIRST line is significant (` M path` vs `M  path`) and would be lost.
    """
    out = subprocess.run(
        ["git", *args],
        cwd=repo,
        capture_output=True,
        text=True,
        check=True,
    )
    return out.stdout.strip() if strip else out.stdout


def parse_version(v: str) -> tuple[int, int, int]:
    m = TAG_RE.match(v)
    if not m:
        raise SystemExit(
            f"invalid version {v!r}: expected vMAJOR.MINOR.PATCH, e.g. v0.2.33")
    return int(m.group(1)), int(m.group(2)), int(m.group(3))


def normalize_version(raw: str) -> str:
    """Expand a partial version into a full `vMAJOR.MINOR.PATCH` tag.

    0.2.33 -> v0.2.33    v0.2.33 -> v0.2.33
    0.2    -> v0.2.0     v0.2    -> v0.2.0
    1      -> v1.0.0     v1      -> v1.0.0
    """
    s = raw.strip()
    if s.startswith(("v", "V")):
        s = s[1:]
    if not s:
        raise SystemExit("empty version")
    parts = s.split(".")
    if len(parts) > 3:
        raise SystemExit(
            f"invalid version {raw!r}: too many dot-separated parts")
    nums: list[int] = []
    for p in parts:
        if not p.isdigit():
            raise SystemExit(
                f"invalid version {raw!r}: {p!r} is not a number; "
                "expected vMAJOR.MINOR.PATCH (minor and patch default to 0)"
            )
        nums.append(int(p))
    while len(nums) < 3:
        nums.append(0)
    return "v%d.%d.%d" % (nums[0], nums[1], nums[2])


def _try(cmd: list[str]) -> subprocess.CompletedProcess | None:
    """Run cmd, returning None when the binary is missing (e.g. no gh/curl)."""
    try:
        return subprocess.run(cmd, capture_output=True, text=True)
    except FileNotFoundError:
        return None


def github_owner_repo(repo: str) -> tuple[str, str] | None:
    """Parse (owner, name) from a GitHub origin URL, or None for non-GitHub remotes."""
    url = remote_url(repo)
    if not url:
        return None
    if url.startswith("git@") and ":" in url:
        host, path = url[4:].split(":", 1)
        url = f"https://{host}/{path}"
    m = re.search(r"github\.com[:/]+([^/]+)/([^/]+?)(?:\.git)?/?$", url)
    if not m:
        return None
    return m.group(1), m.group(2)


def tag_release_state(repo: str, tag: str) -> bool | None:
    """Does a GitHub Release exist for `tag`?

    Returns:
      True  -> published (the tag push action succeeded)
      False -> no release for that tag (the action failed, or the repo has
               published none yet)
      None  -> cannot tell (non-GitHub remote / offline / private without auth)

    Asks about the exact tag rather than reading /releases/latest. The local
    tag is already known, so the per-tag endpoint is directly addressable and
    unambiguous: `latest` is ranked by *publish time*, so an unrelated release
    (nolang ships toolchain releases such as `llvm-22.1.8-windows`) can take it
    over and say nothing about the version tag.

    Only the HTTP status is needed, so the body is discarded
    (--compressed + -o /dev/null: ~18.6 KB -> ~2.3 KB).

    `gh` is consulted to confirm a 404 when it can actually answer -- a `gh`
    that is installed but unauthenticated (HTTP 401) must not override curl.
    """
    orr = github_owner_repo(repo)
    if not orr:
        return None
    owner, name = orr
    endpoint = f"repos/{owner}/{name}/releases/tags/{tag}"
    curl = _try(
        ["curl", "-s", "--compressed", "-o", os.devnull, "-w", "%{http_code}",
         f"https://api.github.com/{endpoint}"]
    )
    if curl is not None and curl.returncode == 0:
        code = curl.stdout.strip()
        if code == "200":
            return True
        if code == "404":
            # An anonymous 404 is authoritative for a public repo; a private
            # repo returns the same 404, so let an authenticated `gh` override
            # it when it can.
            gh = _try(["gh", "api", endpoint, "--jq", ".tag_name"])
            if gh is not None and gh.returncode == 0:
                return True
            return False
        return None
    gh = _try(["gh", "api", endpoint, "--jq", ".tag_name"])
    if gh is not None:
        if gh.returncode == 0:
            return True
        if "Not Found" in gh.stderr or "404" in gh.stderr:
            return False
    return None


def all_tags(repo: str) -> list[tuple[int, int, int]]:
    raw = run(repo, "tag", "--list", "v*").splitlines()
    vers = [parse_version(t.strip()) for t in raw if TAG_RE.match(t.strip())]
    return sorted(vers)


def resolve_version(
    repo: str, requested: str | None, *, check_release: bool = True
) -> tuple[str, str | None, str]:
    """Return (version, previous_version, failed_release).

    failed_release is '' normally. When it is set (a release tag), it means the
    highest local tag has no published release -- the tag push action failed.
    In that case `version` reuses the current highest tag instead of bumping +1,
    and the caller must force re-push that tag.
    """
    vers = all_tags(repo)
    if not vers:
        # No vX.Y.Z tag anywhere: this is a fresh repo. Start at INITIAL_VERSION
        # instead of refusing. An explicit --version still wins (normalized).
        return (normalize_version(requested) if requested else INITIAL_VERSION), None, ""
    prev_tuple = vers[-1]
    prev = "v%d.%d.%d" % prev_tuple
    if requested:
        # Expand partial input: "0.3" -> "v0.3.0", "0.2.33" -> "v0.2.33".
        requested = normalize_version(requested)
        if parse_version(requested) in vers:
            raise SystemExit(
                f"tag {requested} already exists; choose another version")
        return requested, prev, ""
    # Default flow: before bumping +1, check whether the highest local tag was
    # actually published. If it was not, the release action failed and the tag
    # must be reused (not bumped) so re-pushing retriggers CI.
    if check_release and tag_release_state(repo, prev) is False:
        return prev, prev, prev
    nxt = "v%d.%d.%d" % (prev_tuple[0], prev_tuple[1], prev_tuple[2] + 1)
    if nxt in ["v%d.%d.%d" % v for v in vers]:
        raise SystemExit(
            f"computed next version {nxt} already exists; pass --version explicitly")
    return nxt, prev, ""


def dirty_files(repo: str) -> list[str]:
    """Porcelain status lines (empty list == clean working tree)."""
    raw = run(repo, "status", "--porcelain", strip=False)
    return [s for s in raw.splitlines() if s.strip()]


def status_path(line: str) -> str:
    """Porcelain line -> path (status codes occupy the first 3 chars)."""
    return line[3:].strip().strip('"')


def lint_body(body: str) -> tuple[list[str], list[str], list[str]]:
    """Return (cjk_lines, non_conventional_lines, bare_mdx_brace_lines)."""
    cjk, off, braces = [], [], []
    for line in body.split("\n"):
        s = line.strip()
        if not s:
            continue
        if CJK_RE.search(line):
            cjk.append(line)
        if not CONVENTIONAL_RE.match(s):
            off.append(line)
        if bare_mdx_braces(line):
            braces.append(line)
    return cjk, off, braces


def upsert_section(text: str, version: str, body: str) -> tuple[str, bool]:
    """Insert or replace the `## version` section in `text`.

    Returns (new_text, existed). When the section already exists its body is
    replaced in place; otherwise the block is prepended before the first
    `## ` header (preserving any frontmatter / intro that precedes it).
    `body` is the raw bullet text.
    """
    pat = re.compile(rf"^## {re.escape(version)}\s*$")
    lines = text.split("\n")
    hdr = None
    for i, line in enumerate(lines):
        if pat.match(line):
            hdr = i
            break
    block = [f"## {version}", "", body, ""]
    if hdr is not None:
        nxt = len(lines)
        for j in range(hdr + 1, len(lines)):
            if HEADER_RE.match(lines[j]):
                nxt = j
                break
        new_lines = lines[:hdr] + block + lines[nxt:]
        return "\n".join(new_lines), True
    insert_at = len(lines)
    for i, line in enumerate(lines):
        if HEADER_RE.match(line):
            insert_at = i
            break
    new_lines = lines[:insert_at] + block + lines[insert_at:]
    return "\n".join(new_lines), False


def extract_sections(text: str) -> list[tuple[str, str]]:
    """Return every `## vX.Y.Z` section as (version, body) in file order."""
    sections: list[tuple[str, str]] = []
    cur_v: str | None = None
    cur_body: list[str] = []
    for line in text.split("\n"):
        m = re.match(r"^## (v\d+\.\d+\.\d+)\s*$", line)
        if m:
            if cur_v is not None:
                sections.append((cur_v, "\n".join(cur_body).strip("\n")))
            cur_v = m.group(1)
            cur_body = []
        elif cur_v is not None:
            cur_body.append(line)
    if cur_v is not None:
        sections.append((cur_v, "\n".join(cur_body).strip("\n")))
    return sections


def _ensure_docs_file(repo: str, target: dict) -> str:
    """Return the docs file path, creating it (with its locale prefix) if missing."""
    path = os.path.join(repo, target["path"])
    if not os.path.exists(path):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(target["prefix"])
        print(f"created {path}")
    return path


def _sync_docs_file(repo: str, version: str, body: str) -> None:
    """Idempotently add/replace `version` in every docs history target (mirror)."""
    for target in DOCS_HISTORY_TARGETS:
        path = _ensure_docs_file(repo, target)
        with open(path, encoding="utf-8") as fh:
            text = fh.read()
        new_text, existed = upsert_section(text, version, body)
        if new_text == text:
            print(
                f"{target['path']} already current for {version}; no docs change")
            continue
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(new_text)
        print(f"{'updated' if existed else 'prepended'} {version} in {path}")


def cmd_status(args: argparse.Namespace) -> int:
    """Print a compact repo snapshot (read-only; network only with --fetch).

    This is the fixed pre-flight probe: branch, origin, HEAD, ahead/behind vs
    the upstream, last tag, dirty working tree and the last N commits. It
    replaces ad-hoc `git status && git rev-parse && git fetch && ...` chains
    that agents otherwise compose from scratch on every run.
    """
    repo = args.repo

    def say(label: str, value: str) -> None:
        print(f"{label + ':':<15}{value}")

    def git(*argv: str) -> subprocess.CompletedProcess:
        return subprocess.run(
            ["git", *argv], cwd=repo, capture_output=True, text=True)

    branch = run(repo, "rev-parse", "--abbrev-ref", "HEAD")
    say("repo", repo)
    say("branch", branch)
    say("origin", remote_url(repo) or "(none)")

    head = git("log", "-1", "--format=%h %s")
    say("head", head.stdout.strip() if head.returncode == 0 else "(unborn)")

    if args.fetch:
        try:
            fetched = subprocess.run(
                ["git", "fetch", "origin"], cwd=repo,
                capture_output=True, text=True, timeout=FETCH_TIMEOUT_SECONDS)
        except subprocess.TimeoutExpired:
            say("fetch", f"TIMED OUT after {FETCH_TIMEOUT_SECONDS}s; "
                         "sync below may be stale")
        else:
            if fetched.returncode == 0:
                say("fetch", "ok (origin refs refreshed)")
            else:
                err = (fetched.stderr or fetched.stdout).strip().splitlines()
                detail = err[-1] if err else f"rc={fetched.returncode}"
                say("fetch", f"FAILED ({detail}); sync below may be stale")

    up = git("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
    ref = up.stdout.strip() if up.returncode == 0 else ""
    if not ref and branch != "HEAD":
        cand = f"origin/{branch}"
        if git("rev-parse", "--verify", "--quiet", cand).returncode == 0:
            ref = cand
    if ref:
        counts = git("rev-list", "--left-right", "--count", f"{ref}...HEAD")
        if counts.returncode == 0:
            behind, ahead = counts.stdout.split()
            stale = "" if args.fetch else "  (local refs; --fetch to refresh)"
            say("sync", f"{ahead} ahead, {behind} behind {ref}{stale}")
        else:
            say("sync", f"cannot compare with {ref}")
    else:
        hint = "" if args.fetch else " (run --fetch to refresh remote refs)"
        say("sync", f"no upstream/remote ref known{hint}")

    desc = git("describe", "--tags", "--abbrev=0")
    say("last tag", desc.stdout.strip() if desc.returncode == 0 else "(none)")

    dirty = dirty_files(repo)
    if dirty:
        say("working tree", f"{len(dirty)} uncommitted change(s)")
        for line in dirty[:50]:
            print(f"  {line}")
        if len(dirty) > 50:
            print(f"  ... {len(dirty) - 50} more")
    else:
        say("working tree", "clean")

    n = max(args.commits, 0)
    if n:
        log = git("log", f"-{n}", "--oneline")
        lines = log.stdout.strip().splitlines() if log.returncode == 0 else []
        print(f"log (last {len(lines)}):")
        for line in lines:
            print(f"  {line}")
    return 0


def cmd_plan(args: argparse.Namespace) -> int:
    repo = args.repo

    version, prev, failed_release = resolve_version(
        repo, args.version, check_release=not args.no_release_check
    )

    print(f"repo:     {repo}")
    print(f"branch:   {run(repo, 'rev-parse', '--abbrev-ref', 'HEAD')}")
    print(f"origin:   {remote_url(repo) or '(none)'}")
    print(f"last tag: {prev or '(none)'}")
    print(f"next tag: {version}")
    if args.version and args.version.strip() != version:
        print(f"note:     {args.version.strip()} normalized to {version}")
    print()

    dirty = dirty_files(repo)
    if dirty:
        print(
            f"working tree: {len(dirty)} uncommitted change(s) -- a dirty tree is NOT a blocker;")
        print("              nothing is auto-staged: add only the paths you confirm")
        print("              belong to this release (explicit `git add`, never -A).")
        for s in dirty[:40]:
            print(f"  {s}")
        if len(dirty) > 40:
            print(f"  ... {len(dirty) - 40} more")
    else:
        print("working tree: clean")
    print()

    if failed_release:
        print("!!! RELEASE CHECK: the previous tag push FAILED its release action !!!")
        print(f"    highest local tag: {version}")
        print(
            f"    no published release found at /releases/tags/{failed_release}")
        print(
            f"    {version} was pushed but no GitHub Release was created -- CI failed.")
        print(
            f"    => REUSE {version} (do NOT bump +1) and force re-push it to retrigger CI.")
        print(
            f"    `git tag -f {version}` moves the tag onto HEAD, so any commits after")
        print(
            f"    {version} fold into the SAME release -- UPDATE the {version} HISTORY.md")
        print(
            f"    entry (apply --update-existing), do NOT add a new version section.")
        print()

    if prev:
        commits = run(repo, "log", "--no-merges", "--format=%h %s",
                      f"{prev}..HEAD").splitlines()
        since = prev
    else:
        commits = run(repo, "log", "--no-merges", "--format=%h %s",
                      "HEAD").splitlines()
        since = "repo start (no tag)"
    print(f"commits since {since}: {len(commits)}")
    for c in commits[:200]:
        print(f"  {c}")
    if len(commits) > 200:
        print(f"  ... {len(commits) - 200} more")
    print()

    branch = run(repo, "rev-parse", "--abbrev-ref", "HEAD")
    url = releases_url(repo, version)
    script = os.path.abspath(__file__)

    if failed_release:
        print("--- force re-push commands (after user confirmation) ---")
        print(f"cd {repo}")
        print(
            f"# 1. fold the commits above into the existing {version} HISTORY.md entry:")
        print(
            f"python3 {script} apply --version {version} --update-existing --body-file /tmp/notes.md")
        print(
            f"python3 {script} body --version {version} > /tmp/release-msg.txt   # commit message = HISTORY.md entry")
        print(f"git add {' '.join(RELEASE_FILES)}")
        print("# then, ONLY if user-confirmed, explicitly add other paths from the dirty list above")
        print("git commit -F /tmp/release-msg.txt")
        print(
            f"python3 {script} tag --version {version} --force   # retarget the tag at HEAD (now incl. new commits)")
        print(
            f"git push origin {branch}             # push the new commit(s)")
        print(
            f"git push origin :refs/tags/{version}   # delete the stale remote tag")
        print(
            f"git push origin {version}            # re-push to retrigger the release action")
        if url:
            print(f"# release page: {url}")
        return 0

    print("--- commands to run after confirmation ---")
    print(f"cd {repo}")
    print(
        f"python3 {script} body --version {version} > /tmp/release-msg.txt   # commit message = HISTORY.md entry")
    print(f"git add {' '.join(RELEASE_FILES)}")
    print("# then, ONLY if user-confirmed, explicitly add other paths from the dirty list above")
    print("git commit -F /tmp/release-msg.txt")
    print(f"python3 {script} tag --version {version}")
    print(f"git push origin {branch}")
    print(f"git push origin {version}")
    if url:
        print(f"# release page: {url}")
    return 0


def cmd_apply(args: argparse.Namespace) -> int:
    repo = args.repo
    if args.update_existing:
        # Releasing a reused tag: the version already exists as a tag, so skip
        # resolve_version's "already exists" guard and just normalize.
        version = normalize_version(args.version)
    else:
        version, _, _ = resolve_version(repo, args.version)
    if args.version.strip() != version:
        print(f"note: {args.version.strip()} normalized to {version}")

    if args.body_file:
        with open(args.body_file, encoding="utf-8") as fh:
            body = fh.read()
    else:
        body = sys.stdin.read()
    body = body.strip("\n")
    if not body.strip():
        raise SystemExit("refusing to write an empty changelog entry")

    # Changelog body must be English, conventional-commit style.
    cjk, off, braces = lint_body(body)
    if braces:
        # Docs-site build safety, not a language rule: --allow-non-english must
        # not bypass it. Bare `{...}` is compiled as a JSX expression by MDX.
        print("BLOCKED: bare `{...}` in changelog breaks the Docusaurus/MDX docs build.",
              file=sys.stderr)
        print("  wrap the literal in backticks, e.g. `{tag,data}`.", file=sys.stderr)
        for line in braces[:20]:
            print(f"  bare-brace: {line}", file=sys.stderr)
        return 3
    if cjk and not args.allow_non_english:
        print("BLOCKED: HISTORY.md entries must be written in English.",
              file=sys.stderr)
        for line in cjk[:20]:
            print(f"  non-English: {line}", file=sys.stderr)
        print("Rewrite them in English (or pass --allow-non-english).", file=sys.stderr)
        return 3
    if off and not args.allow_non_english:
        print("BLOCKED: every bullet must follow '- type(scope): description'.", file=sys.stderr)
        print(f"  allowed types: {ALLOWED_TYPES}", file=sys.stderr)
        for line in off[:20]:
            print(f"  off-format: {line}", file=sys.stderr)
        print("Rewrite them (or pass --allow-non-english).", file=sys.stderr)
        return 3

    # --- root HISTORY.md ---
    root_path = os.path.join(repo, HISTORY_FILE)
    with open(root_path, encoding="utf-8") as fh:
        root_text = fh.read()

    root_new, existed = upsert_section(root_text, version, body)
    if existed and not args.update_existing:
        raise SystemExit(
            f"{HISTORY_FILE} already has a section for {version}; "
            "pass --update-existing to rewrite it (used when re-releasing a tag "
            "whose release action failed)"
        )
    if args.dry_run:
        sys.stdout.write(root_new)
        return 0
    with open(root_path, "w", encoding="utf-8") as fh:
        fh.write(root_new)
    print(f"prepended {version} to {root_path}")

    # --- docs/docs/history.md (keep the docs site in sync) ---
    _sync_docs_file(repo, version, body)

    # After the writes, HISTORY.md and the docs history mirrors are updated.
    # Any OTHER pending changes are no longer a blocker -- but nothing is
    # auto-staged: only user-confirmed paths get an explicit `git add`.
    dirty = dirty_files(repo)
    extra = [
        s for s in dirty
        if status_path(s) not in (
            HISTORY_FILE,
            *(t["path"] for t in DOCS_HISTORY_TARGETS),
        )
    ]
    if extra:
        print(
            f"note: {len(extra)} other uncommitted change(s) present; these are NOT")
        print("      auto-staged -- add only those you confirm belong to the release:")
        for s in extra[:20]:
            print(f"  {s}")
        if len(extra) > 20:
            print(f"  ... {len(extra) - 20} more")
    print(f"working tree ready -- stage explicitly with: git add {' '.join(RELEASE_FILES)}")
    return 0


def cmd_tag(args: argparse.Namespace) -> int:
    """Create the release tag idempotently.

    A tag may already exist -- created by a post-commit hook, a concurrent
    session, or a previous aborted run. If it already points at HEAD we skip
    instead of failing with 'already exists'. With --force an existing tag is
    retargeted at HEAD -- only for re-releasing a tag whose CI action failed.
    """
    repo = args.repo
    if args.version:
        version = normalize_version(args.version)
    else:
        version, _, _ = resolve_version(repo, None)
    head = run(repo, "rev-parse", "HEAD")

    listed = subprocess.run(
        ["git", "tag", "-l", version], cwd=repo,
        capture_output=True, text=True,
    ).stdout.strip()
    if listed == version:
        pointed = subprocess.run(
            ["git", "rev-list", "-n", "1", version], cwd=repo,
            capture_output=True, text=True,
        ).stdout.strip()
        if pointed == head:
            print(f"tag {version} already exists and points to HEAD; skipping")
            return 0
        if args.force:
            subprocess.run(["git", "tag", "-f", version], cwd=repo, check=True)
            print(f"force-retargeted tag {version} onto HEAD")
            return 0
        raise SystemExit(
            f"tag {version} already exists and points to {pointed[:8]}, not HEAD "
            f"({head[:8]}); pass --force only when re-releasing a failed release"
        )
    subprocess.run(["git", "tag", version], cwd=repo, check=True)
    print(f"created tag {version}")
    return 0


def cmd_verify(args: argparse.Namespace) -> int:
    repo = args.repo
    script = os.path.join(repo, "history.sh")
    if not os.path.exists(script):
        raise SystemExit(f"missing {script}")
    out = subprocess.run(
        ["bash", script],
        cwd=repo,
        capture_output=True,
        text=True,
        check=True,
    )
    print("--- release body GitHub Actions will publish ---")
    print(out.stdout.strip())
    return 0


def cmd_body(args: argparse.Namespace) -> int:
    """Print a HISTORY.md version section for use as the release commit message.

    Emits the version heading (e.g. `vX.Y.Z`) followed by a blank line and the
    exact bullet body, so `git commit -F` records the changelog entry itself as
    the commit message. Defaults to the topmost (newest) section when --version
    is omitted; never mutates the repo.
    """
    repo = args.repo
    root_path = os.path.join(repo, HISTORY_FILE)
    if not os.path.exists(root_path):
        raise SystemExit(f"missing {root_path}")
    with open(root_path, encoding="utf-8") as fh:
        text = fh.read()
    sections = extract_sections(text)
    if not sections:
        raise SystemExit("no `## vX.Y.Z` section found in HISTORY.md")
    if args.version:
        version = normalize_version(args.version)
        body = next((b for v, b in sections if v == version), None)
        if body is None:
            raise SystemExit(f"no section for {version} in {HISTORY_FILE}")
    else:
        version, body = sections[0]
    sys.stdout.write(f"{version}\n\n{body.strip()}\n")
    return 0


def cmd_sync_docs(args: argparse.Namespace) -> int:
    """Catch up every docs history target so it mirrors HISTORY.md.

    Idempotent: existing sections are rewritten in place, missing ones are
    inserted (processed oldest-first so the newest lands on top). Missing
    target files are created with their locale prefix first.
    """
    repo = args.repo
    root_path = os.path.join(repo, HISTORY_FILE)
    if not os.path.exists(root_path):
        print(f"{HISTORY_FILE} not found; nothing to sync")
        return 0
    with open(root_path, encoding="utf-8") as fh:
        root_text = fh.read()
    sections = extract_sections(root_text)
    if not sections:
        print("no version sections found in HISTORY.md; nothing to sync")
        return 0
    for target in DOCS_HISTORY_TARGETS:
        _ensure_docs_file(repo, target)
        path = os.path.join(repo, target["path"])
        with open(path, encoding="utf-8") as fh:
            text = fh.read()
        for version, body in reversed(sections):
            text, _ = upsert_section(text, version, body)
        if args.dry_run:
            sys.stdout.write(f"--- {target['path']} ---\n")
            sys.stdout.write(text)
            continue
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(text)
        print(
            f"synced {len(sections)} version sections from {HISTORY_FILE} "
            f"into {path}")
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument(
        "--repo",
        help="repo root; defaults to the git toplevel of the current directory",
    )
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser(
        "status",
        help="read-only repo snapshot: branch, sync, last tag, dirty tree, log",
    )
    p.add_argument(
        "--fetch",
        action="store_true",
        help="run `git fetch origin` first so ahead/behind uses fresh refs "
             "(network; an SSH origin may trigger key-access approval)",
    )
    p.add_argument(
        "--commits",
        type=int,
        default=5,
        help="how many recent commits to list (default 5; 0 to skip)",
    )
    p.set_defaults(func=cmd_status)

    p = sub.add_parser("plan", help="read-only release plan")
    p.add_argument(
        "--version", help="explicit version; partial forms are expanded (0.3 -> v0.3.0)")
    p.add_argument(
        "--no-release-check",
        action="store_true",
        help="skip the online release check (offline / non-GitHub remote)",
    )
    p.set_defaults(func=cmd_plan)

    a = sub.add_parser("apply", help="prepend a version section to HISTORY.md")
    a.add_argument("--version", required=True,
                   help="partial forms are expanded (0.3 -> v0.3.0)")
    a.add_argument("--body-file", help="file containing the changelog bullets")
    a.add_argument("--dry-run", action="store_true",
                   help="print the resulting HISTORY.md instead of writing")
    a.add_argument(
        "--allow-non-english",
        action="store_true",
        help="skip the English / conventional-commit lint (do not use by default)",
    )
    a.add_argument(
        "--update-existing",
        action="store_true",
        help="rewrite the body of an existing `## version` section instead of "
             "prepending a new one (fold new commits into a reused release)",
    )
    a.set_defaults(func=cmd_apply)

    v = sub.add_parser("verify", help="show the release body CI will produce")
    v.set_defaults(func=cmd_verify)

    b = sub.add_parser(
        "body",
        help="print a HISTORY.md version section (commit message for git commit -F)",
    )
    b.add_argument(
        "--version",
        help="which section to print; defaults to the topmost (newest) one",
    )
    b.set_defaults(func=cmd_body)

    t = sub.add_parser("tag", help="create the release tag idempotently")
    t.add_argument(
        "--version",
        help="explicit version; partial forms are expanded (0.3 -> v0.3.0); "
             "defaults to the next tag from resolve_version",
    )
    t.add_argument(
        "--force",
        action="store_true",
        help="retarget an existing tag at HEAD (failed-release reuse only)",
    )
    t.set_defaults(func=cmd_tag)

    s = sub.add_parser(
        "sync-docs",
        help="mirror every HISTORY.md version section into docs/docs/history.md",
    )
    s.add_argument(
        "--dry-run", action="store_true",
        help="print the resulting docs/docs/history.md instead of writing",
    )
    s.set_defaults(func=cmd_sync_docs)

    args = ap.parse_args()
    args.repo = detect_repo(args.repo)
    return args.func(args)


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env python3
"""covermerge: merge main() subprocess coverage data into the gate profile.

Herald's three process entry files (cmd/heraldd, examples/quickstart,
worker-sdk/go/example) have their main() invoked only by OS-launched processes,
so their blocks are always zero in a `go test` profile. The
TestMainProcessSuccessPath in each package runs the main success path for real
in a `go build -cover` subprocess and persists the subprocess textfmt dump to
$HERALD_MAIN_COVERDIR. This tool merges those measured counts back into the main
profile: entry blocks move from "registered exemption" to "genuinely non-zero" —
measured, not computed.

Anti-false-green (anti-empty-report) contract: all violations are hard failures,
not warnings:

1. Every --expect entry (`<import path>`) must exist in the merged result, and
   its file basename must be main.go — entry files are identified by basename,
   never by hard-coded line numbers;
2. Every child dump must contain at least one non-zero count block — an empty
   dump / GOCOVERDIR that wrote no files must not be silently skipped;
3. Every --expect entry must have at least one non-zero block in a child dump —
   the subprocess must actually have reached the entry file's code;
4. Blocks present in a child dump must exist in the main profile — block-set
   drift means the toolchains/code disagree; better to fail than to assemble a
   profile of unclear contract.

Usage (repository root):

    # Paths must be absolute: go test runs each test binary with the package's
    # source directory as cwd, so relative paths scatter dumps across package dirs.
    export HERALD_MAIN_COVERDIR="$PWD/build/maincover"
    go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
    python3 tools/covermerge.py coverage.out build/maincover/*.cov \\
        --expect github.com/cuihairu/herald/cmd/heraldd/main.go \\
        --expect github.com/cuihairu/herald/examples/quickstart/main.go \\
        --expect github.com/cuihairu/herald/worker-sdk/go/example/main.go \\
        -o coverage.merged.out
"""
import argparse
import posixpath
import re
import sys
from pathlib import Path

# profile line: path:startLine.startCol,endLine.endCol numStmts count
BLOCK = r"^(?P<path>.+?):(?P<sl>\d+)\.(?P<sc>\d+),(?P<el>\d+)\.(?P<ec>\d+) (?P<stmts>\d+) (?P<count>\d+)$"


def key(m):
    return (m["path"], m["sl"], m["sc"], m["el"], m["ec"])


def parse(profile: Path):
    """Return (mode, {key: (numStmts, count)}); duplicate lines for a key take
    the max count (the same block is reported once per package's -coverpkg test
    binary)."""
    mode = None
    blocks: dict[tuple, tuple[int, int]] = {}
    for line in profile.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line:
            continue
        if line.startswith("mode:"):
            mode = line.split(":", 1)[1]
            continue
        m = re.match(BLOCK, line)
        if not m:
            raise SystemExit(f"covermerge: unparseable profile line in {profile}: {line!r}")
        k = key(m)
        stmts, count = int(m["stmts"]), int(m["count"])
        if k in blocks:
            stmts = blocks[k][0]
            if stmts != int(m["stmts"]):
                raise SystemExit(f"covermerge: inconsistent stmts for {k}")
            count = max(count, blocks[k][1])
        blocks[k] = (stmts, count)
    if mode is None:
        raise SystemExit(f"covermerge: {profile} has no mode line")
    return mode, blocks


def main() -> int:
    ap = argparse.ArgumentParser(add_help=False)
    ap.add_argument("main_profile")
    ap.add_argument("child_profiles", nargs="+")
    ap.add_argument("--expect", action="append", default=[],
                    help="必须被子进程数据覆盖到的入口文件 import 路径（可多次）")
    ap.add_argument("-o", "--out", required=True)
    args = ap.parse_args()

    mode, main_blocks = parse(Path(args.main_profile))
    merged = dict(main_blocks)

    for cp in args.child_profiles:
        cmode, child = parse(Path(cp))
        nonzero = {k for k, (_, c) in child.items() if c > 0}
        # anti-false-green 2: an empty dump (GOCOVERDIR wrote no data) must not pass silently.
        if not nonzero:
            raise SystemExit(f"covermerge: {cp} has no non-zero blocks — "
                             "child process data missing or empty; refusing to merge")
        # anti-false-green 4: block-set drift means the toolchains/code disagree.
        unknown = set(child) - set(merged)
        if unknown:
            sample = sorted(unknown)[0]
            raise SystemExit(f"covermerge: {cp} contains {len(unknown)} block(s) absent "
                             f"from the main profile (e.g. {sample}); toolchain or code "
                             "mismatch — refusing to merge")
        for k, (stmts, count) in child.items():
            _, old = merged[k]
            merged[k] = (stmts, max(old, count))
        print(f"covermerge: merged {cp} (mode {cmode}): {len(child)} blocks, "
              f"{len(nonzero)} non-zero")

    # anti-false-green 1 + 3: identify entry files by basename and require real
    # coverage by subprocess data.
    for expect in args.expect:
        if posixpath.basename(expect) != "main.go":
            raise SystemExit(f"covermerge: --expect {expect} is not a main.go by basename")
        entry_nonzero = nonzero_union(args.child_profiles, expect)
        if not entry_nonzero:
            raise SystemExit(f"covermerge: entry {expect} has no non-zero block in any "
                             "child dump; the subprocess never reached it")
        print(f"covermerge: entry {expect} covered by child run ({len(entry_nonzero)} blocks)")

    out = Path(args.out)
    with out.open("w", encoding="utf-8") as f:
        f.write(f"mode: {mode}\n")
        for k in sorted(merged):
            path, sl, sc, el, ec = k
            stmts, count = merged[k]
            f.write(f"{path}:{sl}.{sc},{el}.{ec} {stmts} {count}\n")

    gained = sum(1 for k in merged if main_blocks.get(k, (0, 0))[1] == 0 and merged[k][1] > 0)
    print(f"covermerge: wrote {out} — {len(merged)} blocks, {gained} block(s) "
          "rescued from zero by subprocess runs")
    return 0


def nonzero_union(child_paths, expect):
    """The set of non-zero blocks belonging to the expect entry file across all child dumps."""
    result = set()
    for cp in child_paths:
        for line in Path(cp).read_text(encoding="utf-8").splitlines():
            m = re.match(BLOCK, line.strip())
            if not m:
                continue
            if m["path"] == expect and int(m["count"]) > 0:
                result.add(key(m))
    return result


if __name__ == "__main__":
    sys.exit(main())

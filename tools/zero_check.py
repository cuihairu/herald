#!/usr/bin/env python3
"""Zero-block checker: Herald coverage acceptance tool.

Parses a Go coverprofile, aggregates by (file, block) taking the max count
reported by each test binary (the same block is reported once per package's
tests; without aggregation the verdict is wrong), lists the genuinely
zero-count blocks, and classifies them into two exemption channels:
1. In-place source annotation: the 7 lines above the block's start line plus
   2 lines inside the block contain a qualifying keyword
   (Defensive / Unreachable / not callable / Coverage note, case-insensitive,
   matched after normalizing comments across lines);
2. KNOWN_UNCOVERABLE.md registration: entry format
   `- <import path>:<line> — reason` (path and line inside backticks).

A zero block with neither is unadjudicated and exits 1.

--gate N: adds a gate on top of GREEN — "equivalent statement coverage after
excluding blocks registered in KNOWN_UNCOVERABLE must be >= N". Equivalent
coverage = (total statements - all zero-block statements) / (total statements -
registered zero-block statements), i.e. registered blocks are removed from both
numerator and denominator (the same contract as the ledger's "100% after
excluding registered items"); in-place annotated blocks are not excluded — to
hold --gate 100 you must add a test or register in the ledger.
Usage (repository root):

    go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
    python3 tools/zero_check.py coverage.out --gate 100
"""
import argparse
import collections
import re
import sys
from pathlib import Path

KEYS = ("defensive", "unreachable", "not callable", "coverage note")
LEDGER = "KNOWN_UNCOVERABLE.md"


def load_ledger(root: Path) -> set[tuple[str, int]]:
    """Parse `- `import/path.go:LINE` — reason` entries into a set."""
    entries = set()
    path = root / LEDGER
    if not path.exists():
        return entries
    pat = re.compile(r"^\s*-\s+`([^`:]+):(\d+)`")
    for line in path.read_text(encoding="utf-8").splitlines():
        m = pat.match(line)
        if m:
            entries.add((m.group(1), int(m.group(2))))
    return entries


def main() -> int:
    ap = argparse.ArgumentParser(add_help=False)
    ap.add_argument("profile")
    ap.add_argument("--gate", type=float, default=None, metavar="N",
                    help="等效语句覆盖率门禁（排除台账登记块后），如 --gate 100")
    args = ap.parse_args()
    prof = Path(args.profile)
    root = Path.cwd()

    mod = "github.com/cuihairu/herald"
    gomod = root / "go.mod"
    if gomod.exists():
        for line in gomod.read_text(encoding="utf-8").splitlines():
            if line.startswith("module "):
                mod = line.split()[1]
                break

    # (file, start.col, end.col) -> [max count, numStmts]. The key must be the
    # full block span: a one-line if's condition block and branch-body block
    # share a start line (`x.go:71.8,71.48` condition vs `x.go:71.48,74.3`
    # branch body); aggregating by start line alone and taking max lets the
    # always-traversed condition block mask a same-start-line zero block as
    # non-zero, hiding a real gap from the gate.
    # Same contract as tools/covermerge.py.
    blocks: dict[tuple[str, str, str, str, str], list[int]] = collections.defaultdict(lambda: [0, 0])
    pat = re.compile(r"^(.+?):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$")
    for line in prof.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line or line.startswith("mode:"):
            continue
        m = pat.match(line)
        if not m:
            continue
        key = (m.group(1), m.group(2), m.group(3), m.group(4), m.group(5))
        blocks[key][0] = max(blocks[key][0], int(m.group(7)))
        blocks[key][1] = max(blocks[key][1], int(m.group(6)))

    ledger = load_ledger(root)
    # Ledger and in-place annotation windows still match by (file, start line);
    # zero blocks sharing a start line are simply deduplicated. Statement totals,
    # however, must go back to the full block span: looking up the 2-tuples in
    # `zero` against the 5-tuple keys of `blocks` silently misses every time
    # (defaultdict even inserts fake (0, 0) entries), driving both gate numerator
    # and denominator to zero and always reporting 100% false green — this is
    # exactly how it broke before.
    zero = sorted({(k[0], int(k[1])) for k, (c, _) in blocks.items() if c == 0})
    zero_full = {k for k, (c, _) in blocks.items() if c == 0}
    unknown, exempted = [], []
    for fn, sln in zero:
        if (fn, sln) in ledger:
            exempted.append((fn, sln))
            continue
        rel = fn[len(mod) + 1:] if fn.startswith(mod + "/") else fn
        try:
            src = (root / rel).read_text(encoding="utf-8").splitlines()
        except OSError:
            unknown.append((fn, sln, "SRC NOT FOUND"))
            continue
        lo = max(0, sln - 8)
        hi = min(len(src), sln + 2)
        window = "\n".join(src[lo:hi]).lower()
        window = re.sub(r"\n\s*//\s*", " ", window)
        if not any(key in window for key in KEYS):
            unknown.append((fn, sln, src[sln - 1].strip() if sln - 1 < len(src) else "?"))

    print(f"blocks: {len(blocks)}, zero blocks: {len(zero)} "
          f"(annotated: {len(zero) - len(exempted) - len(unknown)}, ledger-exempted: {len(exempted)})")

    if unknown:
        print("--- UNANNOTATED zero blocks (cover with a test, annotate in place, or register in "
              f"{LEDGER}) ---")
        for fn, sln, note in unknown:
            print(f"{fn}:{sln}  [{note}]")
        return 1

    if args.gate is not None:
        total = sum(s for _, s in blocks.values())
        exempted_set = set(exempted)
        zero_stmts = sum(s for _, s in (blocks[k] for k in zero_full))
        excluded = sum(s for k, (_, s) in blocks.items()
                       if k in zero_full and (k[0], int(k[1])) in exempted_set)
        denominator = total - excluded
        equivalent = 100.0 * (denominator - (zero_stmts - excluded)) / denominator if denominator else 100.0
        print(f"equivalent stmt coverage (ledger blocks excluded): "
              f"{equivalent:.2f}%  (gate: >= {args.gate:g}%)")
        # Float safety: keep the 99.99999 vs 100 comparison error within 0.005 pp.
        if equivalent + 0.005 < args.gate:
            print("--- GATE FAILED: equivalent coverage below gate. Test the gap, or register "
                  f"justified blocks in {LEDGER} (in-place annotation alone does not count "
                  "toward the gate) ---")
            for fn, sln in exempted:
                print(f"excluded: {fn}:{sln}")
            return 1

    print("GREEN")
    return 0


if __name__ == "__main__":
    sys.exit(main())

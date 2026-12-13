#!/usr/bin/env python3
"""Compare a Prometheus text snapshot with the official PPU exporter baseline.

Usage:
  python3 hack/compare-exporter-metrics.py \
      docs/reference/official-ppu-exporter-metrics.txt /tmp/operator.txt

The reference file is sanitized (gpu/UUID labels are reference values), so
matching is done by the `gpu` label, not by UUID. URLs are also accepted.
"""
import argparse
import re
import sys
import urllib.request

METRIC_RE = re.compile(r"^([A-Za-z_:][A-Za-z0-9_:]*)(?:\{(.*)\})?\s+(\S+)$")
LABEL_RE = re.compile(r'([A-Za-z_][A-Za-z0-9_]*)="((?:[^"\\]|\\.)*)"')


def read_source(src):
    if src.startswith(("http://", "https://")):
        with urllib.request.urlopen(src, timeout=20) as r:
            return r.read().decode("utf-8", "replace")
    with open(src, encoding="utf-8") as f:
        return f.read()


def parse(text):
    families = {}
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        m = METRIC_RE.match(line)
        if not m:
            continue
        name, labels, value = m.group(1), m.group(2), m.group(3)
        lab = dict(LABEL_RE.findall(labels or ""))
        families.setdefault(name, []).append((lab, value))
    return families


def pick(families, name, gpu):
    for lab, value in families.get(name, []):
        if lab.get("gpu", "") == gpu:
            return value
    return None


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("reference")
    ap.add_argument("live", nargs="?", default="-")
    ap.add_argument("--gpu", default="0", help="gpu label to compare (default 0)")
    ap.add_argument("--abs-tol", type=float, default=2.0, help="absolute value tolerance")
    ap.add_argument("--rel-tol", type=float, default=0.02, help="relative value tolerance")
    args = ap.parse_args()

    live_text = sys.stdin.read() if args.live == "-" else read_source(args.live)
    ref = parse(read_source(args.reference))
    live = parse(live_text)

    missing = sorted(set(ref) - set(live))
    extra = sorted(set(live) - set(ref))
    common = sorted(set(ref) & set(live))

    print(f"families: reference={len(ref)} live={len(live)} common={len(common)}")
    if missing:
        print("missing in live :", ", ".join(missing))
    if extra:
        print("extra in live   :", ", ".join(extra))

    diffs = 0
    for name in common:
        r = pick(ref, name, args.gpu)
        l = pick(live, name, args.gpu)
        if r is None or l is None:
            continue
        try:
            rf, lf = float(r), float(l)
            if abs(rf - lf) > max(args.abs_tol, abs(rf) * args.rel_tol):
                print(f"value diff {name}: reference={r} live={l}")
                diffs += 1
        except ValueError:
            if r != l:
                print(f"value diff {name}: reference={r} live={l}")
                diffs += 1

    print(f"value differences (gpu={args.gpu}): {diffs}")
    return 1 if missing else 0


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env python3
"""Compare Tordex with Torrentio on 50 titles: latency, stream count, overlap.

    python3 scripts/compare.py [--tordex http://127.0.0.1:7000] [--delay 1]

Standard library only. Tordex is asked twice per title (first = possibly
cold, second = response cache); Torrentio once, with --delay seconds between
its requests to be polite to the public instance. The overlap column is the
share of Torrentio's torrents (by infohash) that Tordex also returned.
Results depend on what Tordex has ingested so far.
"""
import argparse
import base64
import json
import statistics
import time
import urllib.request

MOVIES = """tt0111161 tt0068646 tt0468569 tt0109830 tt1375666 tt0133093 tt0816692
tt0137523 tt0120737 tt0110912 tt1160419 tt15239678 tt0114369 tt0102926 tt0076759
tt0088763 tt0167260 tt0172495 tt0407887 tt0482571 tt0209144 tt0078748 tt0103064
tt0910970 tt0114709 tt2380307 tt4154796 tt1745960 tt15398776 tt1517268 tt6751668
tt0245429 tt1853728 tt0361748 tt0993846""".split()
EPISODES = """tt0903747:1:1 tt0903747:5:14 tt0944947:1:1 tt0944947:8:6 tt0386676:2:1
tt4574334:1:1 tt0108778:1:1 tt2861424:1:1 tt7366338:1:1 tt0475784:1:1
tt5180504:1:1 tt2442560:1:1 tt1475582:1:1 tt3581920:1:1 tt11280740:1:1""".split()
TITLES = [("movie", m) for m in MOVIES] + [("series", e) for e in EPISODES]

UA = "tordex-compare/1"


def fetch(url, timeout):
    req = urllib.request.Request(url, headers={"User-Agent": UA})
    start = time.perf_counter()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            body = json.load(r)
        err = None
    except Exception as e:  # noqa: BLE001 - report any failure as a row
        body, err = {}, type(e).__name__
    ms = (time.perf_counter() - start) * 1000
    streams = body.get("streams") or []
    hashes = {s["infoHash"].lower() for s in streams if s.get("infoHash")}
    return ms, len(streams), hashes, err


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(round(p / 100 * (len(xs) - 1))))] if xs else float("nan")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--tordex", default="http://127.0.0.1:7000")
    ap.add_argument("--torrentio", default="https://torrentio.strem.fun")
    ap.add_argument("--delay", type=float, default=1.0, help="seconds between Torrentio requests")
    ap.add_argument("--timeout", type=float, default=20.0)
    a = ap.parse_args()
    # Max results, so counts aren't capped at the default 50.
    cfg = base64.urlsafe_b64encode(json.dumps({"n": 200}).encode()).decode().rstrip("=")

    rows = []
    print(f"{'title':<18} {'tordex 1st':>10} {'2nd':>7} {'n':>4} | {'torrentio':>9} {'n':>4} | overlap")
    for typ, tid in TITLES:
        t1, n, th, terr = fetch(f"{a.tordex}/{cfg}/stream/{typ}/{tid}.json", a.timeout)
        t2, _, _, _ = fetch(f"{a.tordex}/{cfg}/stream/{typ}/{tid}.json", a.timeout)
        r, rn, rh, rerr = fetch(f"{a.torrentio}/stream/{typ}/{tid}.json", a.timeout)
        ov = len(th & rh) / len(rh) if rh else None
        rows.append(dict(t1=t1, t2=t2, n=n, r=r, rn=rn, ov=ov, terr=terr, rerr=rerr))
        print(f"{tid:<18} {t1:>8.0f}ms {t2:>5.0f}ms {n:>4} | {r:>7.0f}ms {rn:>4} | "
              f"{'-' if ov is None else f'{ov:.0%}'}{'  tordex ' + terr if terr else ''}{'  torrentio ' + rerr if rerr else ''}")
        time.sleep(a.delay)

    ok_t = [x for x in rows if not x["terr"]]
    ok_r = [x for x in rows if not x["rerr"]]
    print("\nsummary")
    print(f"  tordex    first: median {statistics.median([x['t1'] for x in ok_t]):.0f} ms, p95 {pct([x['t1'] for x in ok_t], 95):.0f} ms;"
          f" repeat: median {statistics.median([x['t2'] for x in ok_t]):.0f} ms; errors {len(rows) - len(ok_t)}")
    if ok_r:
        print(f"  torrentio median {statistics.median([x['r'] for x in ok_r]):.0f} ms, p95 {pct([x['r'] for x in ok_r], 95):.0f} ms; errors {len(rows) - len(ok_r)}")
    print(f"  streams   tordex median {statistics.median([x['n'] for x in ok_t]):.0f}, "
          f"torrentio median {statistics.median([x['rn'] for x in ok_r]) if ok_r else 0:.0f}; "
          f"titles with 0 tordex streams: {sum(1 for x in ok_t if x['n'] == 0)}")
    ovs = [x["ov"] for x in rows if x["ov"] is not None]
    if ovs:
        print(f"  overlap   median {statistics.median(ovs):.0%} of torrentio's torrents also in tordex")


if __name__ == "__main__":
    main()

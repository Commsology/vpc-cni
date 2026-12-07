#!/usr/bin/env python3
"""Measuring tool for ha.sh (scenario T11).

  ha-tool.py probe <url> <out-file> <interval-s> <seconds>
      Request the URL every interval, append "<epoch> ok" or "<epoch> fail" per try.
  ha-tool.py gaps <file> <from-epoch> <to-epoch>
      Print the longest time in seconds between two successes inside the window.
      A line is a success when it has one field, or its second field is "ok".
      Exit 1 when the last success is more than 1 s before the end of the window
      (the series did not recover).
"""
import sys
import time
import urllib.request


def probe(url, out, interval, seconds):
    end = time.time() + seconds
    with open(out, "a", buffering=1) as f:
        while time.time() < end:
            started = time.time()
            try:
                with urllib.request.urlopen(url, timeout=1) as r:
                    status = "ok" if r.status == 200 else "fail"
            except Exception:
                status = "fail"
            f.write("%.3f %s\n" % (time.time(), status))
            time.sleep(max(0, interval - (time.time() - started)))


def successes(path):
    times = []
    for line in open(path):
        parts = line.split()
        if parts and (len(parts) == 1 or parts[1] == "ok"):
            try:
                times.append(float(parts[0]))
            except ValueError:
                pass
    return times


def gaps(path, start, stop):
    inside = [t for t in successes(path) if start <= t <= stop]
    points = [start] + inside + [stop]
    longest = max(b - a for a, b in zip(points, points[1:]))
    print("%.1f" % longest)
    return 1 if not inside or stop - inside[-1] > 1.0 else 0


if __name__ == "__main__":
    if len(sys.argv) == 6 and sys.argv[1] == "probe":
        probe(sys.argv[2], sys.argv[3], float(sys.argv[4]), float(sys.argv[5]))
    elif len(sys.argv) == 5 and sys.argv[1] == "gaps":
        sys.exit(gaps(sys.argv[2], float(sys.argv[3]), float(sys.argv[4])))
    else:
        sys.exit(__doc__)

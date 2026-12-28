#!/usr/bin/env python3
"""macOS only: compare packaged desktops with empty, disposable workspaces."""
import argparse
import ctypes as c
import os
from pathlib import Path
import select
from statistics import median
import subprocess
import tempfile
import time


class Usage(c.Structure):
    # <sys/resource.h>, rusage_info_v0. These are bytes, not page counts.
    _fields_ = [("uuid", c.c_ubyte * 16)] + [
        (name, c.c_uint64) for name in
        ("user", "system", "idle_wakeups", "interrupts", "pageins",
         "wired", "rss", "footprint", "start", "exit")]


def sample(executable, seconds):
    env = {k: v for k, v in os.environ.items() if not k.startswith("WMPF_")}
    with tempfile.TemporaryDirectory(prefix="wmpf-bench-") as root:
        args = [executable, "-root", root]
        if not seconds:
            args.append("-selfcheck")
        start = time.monotonic()
        with subprocess.Popen(args, env=env, stdout=subprocess.PIPE) as proc:
            try:
                if seconds:
                    # Normal GUI, not a modified build. Only sample our own PID.
                    time.sleep(seconds)
                    if proc.poll() is not None:
                        raise RuntimeError("desktop exited before the sample")
                    usage = Usage()
                    lib = c.CDLL("/usr/lib/libproc.dylib", use_errno=True)
                    if lib.proc_pid_rusage(proc.pid, 0, c.byref(usage)) != 0:
                        raise OSError(c.get_errno(), "proc_pid_rusage")
                    return {"rss_MiB": usage.rss / 2**20,
                            "footprint_MiB": usage.footprint / 2**20}
                if not select.select([proc.stdout], [], [], 20)[0]:
                    raise TimeoutError("no desktop ready signal")
                line = proc.stdout.readline().strip()
                elapsed = time.monotonic() - start
                if line != b"macOS desktop ready" or proc.wait(timeout=8) != 0:
                    raise RuntimeError("desktop selfcheck failed")
                return {"ready_ms": elapsed * 1000}
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("apps", type=Path, nargs="+")
    parser.add_argument("-n", "--runs", type=int, default=5)
    parser.add_argument("--resident", type=int, default=0, metavar="SECONDS",
                        help="sample main process after SECONDS instead of timing ready")
    args = parser.parse_args()
    if args.runs < 1 or args.resident < 0:
        parser.error("invalid sample count or time")
    apps = [app.resolve() / "Contents/MacOS/WMPFWorkbench" for app in args.apps]
    values = [{} for _ in apps]
    for turn in range(args.runs):
        order = range(len(apps))
        for idx in (order if turn % 2 == 0 else reversed(order)):
            row = sample(apps[idx], args.resident)
            for key, value in row.items():
                values[idx].setdefault(key, []).append(value)
    for app, rows in zip(args.apps, values):
        for key, numbers in rows.items():
            print(app, key, [round(n, 2) for n in numbers],
                  "median:", round(median(numbers), 2))


if __name__ == "__main__":
    main()

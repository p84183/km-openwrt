#!/usr/bin/env python3
"""Summarise the CSVs written by scripts/soak.sh.

    python3 scripts/soak-report.py ~/git/km-openwrt-soak/vm25          # every day in that folder
    python3 scripts/soak-report.py ~/git/km-openwrt-soak/vm25 --plot   # also one PNG per day (needs matplotlib)

Only the Python standard library is needed for the text summary.
"""
import argparse
import csv
import glob
import os
import statistics
import sys
from datetime import datetime

# A day "looks suspicious" when any of these is exceeded (within one kmvpn run).
RSS_SLOPE_KB_PER_H = 100  # resident memory keeps climbing...
RSS_GROWTH_KB = 500  # ...and the last hour is clearly above the first
GOROUTINE_GROWTH = 20  # goroutines left behind by reconnects
FD_GROWTH = 10  # sockets / files not closed


def num(v):
    try:
        return float(v)
    except (TypeError, ValueError):
        return None


def load(path):
    with open(path, newline="") as f:
        rows = list(csv.DictReader(f))
    for r in rows:
        r["t"] = datetime.fromisoformat(r["time"])
    return rows


def segments(rows):
    """Split samples into runs of one kmvpn process (a new pid = kmvpn restarted)."""
    segs, cur, pid = [], [], None
    for r in rows:
        if not r.get("pid"):
            continue
        if r["pid"] != pid and cur:
            segs.append(cur)
            cur = []
        pid = r["pid"]
        cur.append(r)
    if cur:
        segs.append(cur)
    return segs


def slope_per_hour(seg, key):
    pts = [((r["t"] - seg[0]["t"]).total_seconds() / 3600, num(r[key])) for r in seg]
    pts = [(x, y) for x, y in pts if y is not None]
    if len(pts) < 10 or pts[-1][0] - pts[0][0] < 1:
        return None
    mx = statistics.fmean(x for x, _ in pts)
    my = statistics.fmean(y for _, y in pts)
    sxx = sum((x - mx) ** 2 for x, _ in pts)
    return sum((x - mx) * (y - my) for x, y in pts) / sxx if sxx else None


def hour_median(seg, key, last=False):
    end = seg[-1]["t"] if last else seg[0]["t"]
    vals = [num(r[key]) for r in seg if abs((r["t"] - end).total_seconds()) <= 3600]
    vals = [v for v in vals if v is not None]
    return statistics.median(vals) if vals else None


def fmt(v, unit="", nd=0):
    return "-" if v is None else f"{v:,.{nd}f}{unit}"


def summarise_day(path):
    rows = load(path)
    day = os.path.basename(path)[:10]
    print(f"\n=== {day}  ({len(rows)} 筆) ===")
    if not rows:
        return
    span = (rows[-1]["t"] - rows[0]["t"]).total_seconds() / 3600
    down = sum(1 for r in rows if r["state"] == "unreachable")
    nopid = sum(1 for r in rows if r["state"] != "unreachable" and not r["pid"])
    segs = segments(rows)
    print(f"時間 {rows[0]['t']:%H:%M} – {rows[-1]['t']:%H:%M}（{span:.1f} 小時）"
          f"  連不到路由器 {down} 次  kmvpn 沒在跑 {nopid} 次  kmvpn 重新啟動 {max(len(segs) - 1, 0)} 次")
    if not segs:
        return
    reconnects = sum((num(s[-1]["reconnects"]) or 0) - (num(s[0]["reconnects"]) or 0) for s in segs)
    cpu = sum((num(s[-1]["cpu_sec"]) or 0) - (num(s[0]["cpu_sec"]) or 0) for s in segs)
    secs = sum((s[-1]["t"] - s[0]["t"]).total_seconds() for s in segs)
    print(f"重新連線 {reconnects:.0f} 次  CPU 平均 {fmt(100 * cpu / secs if secs else None, '%', 2)}")

    seg = max(segs, key=len)  # judge leaks on the longest uninterrupted run
    warn = []
    print(f"以最長一段連續執行（{(seg[-1]['t'] - seg[0]['t']).total_seconds() / 3600:.1f} 小時）判斷：")
    for key, name, unit in (("rss_kb", "記憶體 RSS", " KB"), ("heap_kb", "Go heap", " KB"),
                            ("goroutines", "goroutine", ""), ("fds", "開啟的檔案", ""),
                            ("mem_avail_kb", "路由器可用記憶體", " KB")):
        vals = [num(r[key]) for r in seg if num(r[key]) is not None]
        if not vals:
            continue
        first, last, sl = hour_median(seg, key), hour_median(seg, key, last=True), slope_per_hour(seg, key)
        print(f"  {name:<10} 第一小時 {fmt(first, unit)}  最後一小時 {fmt(last, unit)}"
              f"  最高 {fmt(max(vals), unit)}  每小時變化 {fmt(sl, unit, 1)}")
        if key == "rss_kb" and sl is not None and sl > RSS_SLOPE_KB_PER_H and last - first > RSS_GROWTH_KB:
            warn.append(f"記憶體每小時增加 {sl:.0f} KB（最後一小時比第一小時多 {last - first:,.0f} KB）")
        if key == "goroutines" and last - first > GOROUTINE_GROWTH:
            warn.append(f"goroutine 從 {first:.0f} 增加到 {last:.0f}")
        if key == "fds" and last - first > FD_GROWTH:
            warn.append(f"開啟的檔案從 {first:.0f} 增加到 {last:.0f}")

    ev_path = path[:-4] + "-events.csv"
    if os.path.exists(ev_path):
        with open(ev_path, newline="") as f:
            ev = list(csv.DictReader(f))
        ok = [num(e["recover_sec"]) for e in ev if e["result"] == "ok"]
        fail = [e for e in ev if e["result"].startswith("fail")]
        skip = [e for e in ev if e["result"].startswith("skipped")]
        line = f"斷線測試 {len(ev)} 次：恢復 {len(ok)}、失敗 {len(fail)}、略過 {len(skip)}"
        if ok:
            ok.sort()
            line += (f"；恢復時間 中位數 {statistics.median(ok):.0f} 秒、"
                     f"最慢 1 成 {ok[int(len(ok) * 0.9)]:.0f} 秒、最久 {ok[-1]:.0f} 秒")
        print(line)
        if fail:
            warn.append(f"{len(fail)} 次斷線後 5 分鐘內沒有恢復（時間：{', '.join(e['time'][11:16] for e in fail[:5])}）")
    print("結論：" + ("；".join(warn) + "。把這個資料夾的 CSV 傳給我看。" if warn else "沒有發現明顯異常。"))


def plot_day(path):
    try:
        import matplotlib
        matplotlib.use("Agg")
        import matplotlib.dates as mdates
        import matplotlib.pyplot as plt
    except ImportError:
        sys.exit("畫圖需要 matplotlib：python3 -m pip install --user matplotlib")
    rows = load(path)
    panels = [("rss_kb", "kmvpn 記憶體 RSS (KB)"), ("heap_kb", "Go heap (KB)"),
              ("goroutines", "goroutine 數"), ("fds", "開啟的檔案數")]
    plt.rcParams["font.sans-serif"] = ["PingFang TC", "Heiti TC", "Noto Sans CJK TC", "DejaVu Sans"]
    fig, axes = plt.subplots(len(panels), 1, figsize=(10, 9), sharex=True)
    events = []
    ev_path = path[:-4] + "-events.csv"
    if os.path.exists(ev_path):
        with open(ev_path, newline="") as f:
            events = [datetime.fromisoformat(e["time"]) for e in csv.DictReader(f)
                      if not e["result"].startswith("skipped")]
    for ax, (key, title) in zip(axes, panels):
        pts = [(r["t"], num(r[key])) for r in rows if num(r[key]) is not None]
        for t in events:
            ax.axvline(t, color="#d0d0d0", linewidth=0.6, zorder=0)
        if pts:
            ax.plot([p[0] for p in pts], [p[1] for p in pts], color="#2f6fdb", linewidth=2)
        ax.set_title(title, loc="left", fontsize=10, color="#333333")
        ax.grid(axis="y", color="#eeeeee")
        for s in ("top", "right"):
            ax.spines[s].set_visible(False)
        ax.tick_params(colors="#666666", labelsize=8)
    axes[-1].xaxis.set_major_formatter(mdates.DateFormatter("%H:%M"))
    fig.suptitle(f"{os.path.basename(path)[:10]}（灰線 = 故意斷線）", x=0.01, ha="left", fontsize=11)
    fig.tight_layout()
    out = path[:-4] + ".png"
    fig.savefig(out, dpi=110)
    plt.close(fig)
    print(f"圖：{out}")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("dir", help="例如 ~/git/km-openwrt-soak/vm25")
    ap.add_argument("--plot", action="store_true", help="每天各畫一張 PNG（需要 matplotlib）")
    a = ap.parse_args()
    days = sorted(p for p in glob.glob(os.path.join(os.path.expanduser(a.dir), "????-??-??.csv")))
    if not days:
        sys.exit(f"{a.dir} 裡沒有 CSV（先執行 scripts/soak.sh collect）")
    for p in days:
        summarise_day(p)
        if a.plot:
            plot_day(p)


if __name__ == "__main__":
    main()

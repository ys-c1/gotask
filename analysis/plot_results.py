#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""读取 retrysim 的 sweep/timeseries CSV，产出对照图表与汇总表。
配色取自 dataviz 技能已校验通过的分类调色板固定顺序。"""
import csv
import statistics
from pathlib import Path

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib import font_manager

ROOT = Path(__file__).resolve().parent.parent
SIM = ROOT / "artifacts" / "sim"
OUT = ROOT / "artifacts" / "figures"
OUT.mkdir(parents=True, exist_ok=True)

font_manager.fontManager.addfont(
    "/home/ys/.local/share/fonts/NotoSansCJKsc-Regular.ttf")
plt.rcParams["font.family"] = "Noto Sans CJK SC"
plt.rcParams["axes.unicode_minus"] = False
plt.rcParams["font.size"] = 11
plt.rcParams["axes.edgecolor"] = "#c3c2b7"
plt.rcParams["axes.labelcolor"] = "#52514e"
plt.rcParams["xtick.color"] = "#898781"
plt.rcParams["ytick.color"] = "#898781"
plt.rcParams["axes.grid"] = True
plt.rcParams["grid.color"] = "#e1e0d9"
plt.rcParams["grid.linewidth"] = 0.8
plt.rcParams["axes.axisbelow"] = True

# 已通过校验的分类槽位固定顺序（蓝/橙/青/黄/品红）
C = {
    "none":     "#2a78d6",
    "create":   "#eb6834",
    "enqueue":  "#1baf7a",
    "full":     "#eda100",
    "adaptive": "#e87ba4",
}
LABEL = {
    "none":     "无抖动",
    "create":   "创建时间抖动(反例)",
    "enqueue":  "入队抖动 equal α=1",
    "full":     "入队抖动 full α=1",
    "adaptive": "自适应抖动 0.25→1",
}
LS = {  # 次要编码：线型，避免只靠颜色
    "none": (0, (1, 1)),
    "create": (0, (5, 2)),
    "enqueue": "-",
    "full": (0, (3, 1, 1, 1)),
    "adaptive": (0, (8, 2)),
}


def read(name):
    with open(SIM / name, newline="") as fh:
        return list(csv.DictReader(fh))


sweep = read("sweep.csv")
ts = read("timeseries.csv")
ts_fine = read("timeseries_fine.csv")
fnum = lambda r, k: float(r[k])
inum = lambda r, k: int(r[k])


def mean(vals):
    return statistics.mean(vals)


def p95(vals):
    return statistics.quantiles(vals, n=20)[18]  # 95 分位


# ---------- 图1：五模式归一化重试峰值（三容量分组柱） ----------
modes = ["none", "create", "enqueue", "full", "adaptive"]
caps = [100, 200, 400]
fig, ax = plt.subplots(figsize=(10, 5.2), dpi=150)
import numpy as np
x = np.arange(len(caps))
w = 0.16
for i, m in enumerate(modes):
    vals = []
    for cap in caps:
        rs = [r for r in sweep if r["mode"] == m and inum(r, "capacity") == cap
              and r["name"].startswith(f"{m}-cap")]
        vals.append(mean([fnum(r, "peak_retry_norm") for r in rs]))
    bars = ax.bar(x + (i - 2) * w, vals, w, label=LABEL[m], color=C[m],
                  edgecolor="white", linewidth=1.2)
    for b, v in zip(bars, vals):
        ax.text(b.get_x() + b.get_width() / 2, v + 0.015, f"{v:.2f}",
                ha="center", va="bottom", fontsize=8.5, color="#52514e")
ax.set_xticks(x)
ax.set_xticklabels([f"容量 {c}" for c in caps])
ax.set_ylabel("单桶重试峰值 / 队列容量")
ax.set_title("归一化瞬时重试峰值占比（40 个随机种子均值，桶宽 20ms）", pad=12)
ax.legend(frameon=False, fontsize=9, ncol=2, loc="upper right")
ax.set_ylim(0, 1.6)
fig.tight_layout()
fig.savefig(OUT / "fig1_peak_by_mode.png", bbox_inches="tight")
plt.close(fig)

# ---------- 图2：时间序列重试请求（5ms 细桶，聚焦故障后第一轮退避） ----------
fig, (axA, axB) = plt.subplots(2, 1, figsize=(11, 8.2), dpi=150,
                               gridspec_kw={"height_ratios": [1.15, 1]})
for m in modes:
    rows = [r for r in ts_fine if r["mode"] == m and 1480 <= inum(r, "t_ms") <= 4200]
    tt = [inum(r, "t_ms") for r in rows]
    rr = [inum(r, "retries") for r in rows]
    axA.plot(tt, rr, color=C[m], linestyle=LS[m], linewidth=1.9, label=LABEL[m])
axA.axvspan(1500, 2300, color="#898781", alpha=0.15, zorder=0)
axA.text(1900, axA.get_ylim()[1] * 0.9, "下游故障窗口", ha="center",
         color="#52514e", fontsize=10)
axA.set_ylabel("每 5ms 桶内重试请求数")
axA.set_title("故障整批失败后的重试时间序列（容量 200，5ms 细桶）", pad=12)
axA.legend(frameon=False, fontsize=9, loc="upper right")
axA.set_xlim(1480, 4200)

# 局部放大：第一轮退避点（100ms 基数 → 1600ms 附近）
for m in modes:
    rows = [r for r in ts_fine if r["mode"] == m and 1580 <= inum(r, "t_ms") <= 1760]
    tt = [inum(r, "t_ms") for r in rows]
    rr = [inum(r, "retries") for r in rows]
    axB.plot(tt, rr, color=C[m], linestyle=LS[m], linewidth=2.1, marker="o",
             markersize=4, label=LABEL[m])
axB.axvline(1600, color="#898781", linestyle=":", linewidth=1.4)
axB.text(1602, axB.get_ylim()[1] * 0.9, "无抖动的确定性退避点 t=1600",
         color="#52514e", fontsize=9)
axB.set_xlabel("仿真时刻 (ms)")
axB.set_ylabel("每 5ms 桶内重试请求数")
axB.set_title("放大：第一轮退避窗口——无抖动整桶撞点，入队抖动自然散开", fontsize=11)
axB.legend(frameon=False, fontsize=9, loc="upper right")
fig.tight_layout()
fig.savefig(OUT / "fig2_retry_timeseries.png", bbox_inches="tight")
plt.close(fig)

# ---------- 图3：α 扫描 双指标（峰值占比 + 尾延），双图非双轴 ----------
alphas = [0.0, 0.1, 0.25, 0.5, 0.75, 1.0]
fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12, 4.8), dpi=150)
for mode, color, name in [("enqueue", C["enqueue"], "equal jitter"),
                          ("full", C["full"], "full jitter")]:
    pk, tl = [], []
    for a in alphas:
        rs = [r for r in sweep if r["mode"] == mode and inum(r, "capacity") == 200
              and abs(fnum(r, "alpha") - a) < 1e-9 and "alpha" in r["name"]]
        pk.append(mean([fnum(r, "peak_retry_norm") for r in rs]))
        tl.append(mean([inum(r, "tail_ms") for r in rs]))
    ax1.plot(alphas, pk, "-o", color=color, linewidth=2, markersize=7, label=name)
    ax2.plot(alphas, tl, "-o", color=color, linewidth=2, markersize=7, label=name)
# 推荐区间阴影
for ax in (ax1, ax2):
    ax.axvspan(0.25, 0.5, color="#1baf7a", alpha=0.12, zorder=0)
    ax.set_xlabel("抖动幅度 α（占退避基数 d 的比例）")
    ax.legend(frameon=False, fontsize=9)
ax1.set_ylabel("归一化重试峰值占比")
ax1.set_title("峰值随 α 下降（绿色带为推荐区间）", fontsize=11)
ax2.set_ylabel("故障批次尾延 (ms)")
ax2.set_title("尾延随 α 上升——抖动的代价", fontsize=11)
fig.tight_layout()
fig.savefig(OUT / "fig3_alpha_tradeoff.png", bbox_inches="tight")
plt.close(fig)

# ---------- 图4：自适应 vs 固定 α 的 峰值-尾延 定位 ----------
fig, ax = plt.subplots(figsize=(9.5, 5.6), dpi=150)
# equal jitter α 轨迹
tr_pk, tr_tl = [], []
for a in alphas:
    rs = [r for r in sweep if r["mode"] == "enqueue" and inum(r, "capacity") == 200
          and abs(fnum(r, "alpha") - a) < 1e-9 and "alpha" in r["name"]]
    tr_pk.append(mean([fnum(r, "peak_retry_norm") for r in rs]))
    tr_tl.append(mean([inum(r, "tail_ms") for r in rs]))
ax.plot(tr_pk, tr_tl, "-o", color=C["enqueue"], linewidth=2, markersize=6,
        label="固定 α（equal jitter 轨迹 α:0→1）")
for a, px, py in zip(alphas, tr_pk, tr_tl):
    yoff = 6 if a != 0.1 else -14
    ax.annotate(f"α={a:g}", (px, py), textcoords="offset points",
                xytext=(6, yoff), fontsize=8.5, color="#52514e")
# 三个锚点
def anchor(mode):
    rs = [r for r in sweep if r["mode"] == mode and inum(r, "capacity") == 200
          and r["name"].startswith(f"{mode}-cap")]
    return (mean([fnum(r, "peak_retry_norm") for r in rs]),
            mean([inum(r, "tail_ms") for r in rs]))
for m, off in [("none", (-8, -26)), ("create", (14, -22)), ("adaptive", (-16, 16))]:
    px, py = anchor(m)
    ax.scatter([px], [py], s=190, color=C[m], edgecolor="white", linewidth=1.5,
               zorder=5, label=LABEL[m])
    ax.annotate(LABEL[m], (px, py), textcoords="offset points",
                xytext=off, fontsize=9.5, color="#0b0b0b")
ax.set_xlabel("归一化重试峰值占比（越低越好）")
ax.set_ylabel("故障批次尾延 (ms)（越低越好）")
ax.set_title("峰值—尾延权衡定位：自适应方案占住左下角", pad=12)
ax.set_xlim(0.08, 0.78)
ax.set_ylim(700, 3400)
ax.legend(frameon=False, fontsize=9, loc="upper right")
fig.tight_layout()
fig.savefig(OUT / "fig4_adaptive_pareto.png", bbox_inches="tight")
plt.close(fig)

# ---------- 汇总表 CSV ----------
with open(OUT / "summary_table.csv", "w", newline="") as fh:
    w = csv.writer(fh)
    w.writerow(["容量", "模式", "归一化重试峰值(均值)", "峰值p95", "恢复时长ms(均值)",
                "尾延ms(均值)", "预算耗尽合计", "相对无抖动峰值倍数"])
    for cap in caps:
        base = None
        block = {}
        for m in modes:
            rs = [r for r in sweep if r["mode"] == m and inum(r, "capacity") == cap
                  and r["name"].startswith(f"{m}-cap")]
            pk = [fnum(r, "peak_retry_norm") for r in rs]
            block[m] = (mean(pk), p95(pk),
                        mean([inum(r, "recovery_ms") for r in rs]),
                        mean([inum(r, "tail_ms") for r in rs]),
                        sum(inum(r, "budget_out") for r in rs))
        base = block["none"][0]
        for m in modes:
            mu, q95, rec, tail, bo = block[m]
            w.writerow([cap, LABEL[m], f"{mu:.3f}", f"{q95:.3f}", f"{rec:.0f}",
                        f"{tail:.0f}", bo, f"{base/mu:.2f}x"])
print("图表与汇总已写入", OUT)
for p in sorted(OUT.iterdir()):
    print(" -", p.name)

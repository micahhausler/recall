#!/usr/bin/env python3
"""The learning-loop diagram in the recall README, in light and dark variants.

    python3 hack/diagrams.py                 # rewrites every diagram in docs/img/
    python3 hack/diagrams.py recall-loop     # just one
    python3 hack/diagrams.py --svg-dir /tmp  # also keep the intermediate SVGs

Each diagram is drawn as an SVG for GitHub's light theme, recolored for the
dark theme, then rendered with rsvg-convert (librsvg) to
docs/img/<name>@2x.png and docs/img/<name>-dark@2x.png. The README embeds the
PNGs at half their pixel width. The SVGs are an intermediate format and aren't
committed.

In a card's body, a line starting with § is set in the monospace font.

Edit a diagram's text and layout here and rerun this script; the hack
workflow compiles, lints, and renders it.
"""
import argparse
import math
import os
import re
import shutil
import subprocess
import sys
import tempfile

SANS = "Inter, -apple-system, 'Segoe UI', 'Helvetica Neue', Arial, sans-serif"
MONO = "'JetBrains Mono', SFMono-Regular, Menlo, Consolas, monospace"

# The light palette. Dark is derived from it by DARK, so every color used
# below must be a key there.
INK, MUTE, LABEL, ACC, BG = "#0f172a", "#64748b", "#475569", "#4f46e5", "#ffffff"
DARK = {
    "#0f172a": "#e2e8f0", "#ffffff": "#0b1120", "#fff": "#0b1120",
    "#cbd5e1": "#334155", "#475569": "#94a3b8", "#334155": "#cbd5e1", "#64748b": "#94a3b8",
    "#a5b4fc": "#4338ca", "#4f46e5": "#818cf8",
    "#eef2f7": "#1a2334", "#e2e8f0": "#172033", "#e0e7ff": "#1e1b4b",
    "#020617": "#000000",
    "#eef2ff": "#1a1840", "#c7d2fe": "#3730a3", "#3730a3": "#c7d2fe", "#94a3b8": "#475569",
}

R = 480      # radius the cards sit on, and the ring
CW = 256     # card width
M = 72       # canvas margin on the sides and bottom
TOP = 210    # top of the highest card
GATE = 285   # angle of the merge? diamond
RP = 268     # radius of the prior's inner track
RG = 340     # radius of the closed-review track
YR = 104     # radius of the You hub

# Angles run clockwise from 12 o'clock. kind: actor (runs) or data (at rest).
NODES = [
    {"id": "sess", "a": 0, "kind": "actor", "k": "01  each machine, all day", "t": ["agent sessions"],
     "b": ["Claude Code or Kiro CLI: every", "prompt, correction, edit and", "tool run lands on disk"]},
    {"id": "tx", "a": 42, "kind": "data", "k": "02  local disk", "t": ["transcripts"],
     "b": ["§~/.claude/projects", "§~/.kiro/sessions"]},
    {"id": "obs", "a": 78, "kind": "actor", "k": "03  sync, every machine", "t": ["recall archive", "recall observe"],
     "b": ["archives each finished week, and", "observes sessions quiet 6 h into",
          "pending/; also reads memory notes,", "opt-in PR review comments + CI"]},
    {"id": "store", "a": 108, "kind": "data", "k": "04  store: dir or S3", "t": ["archives/ + analysis/"],
     "b": ["session tarballs, observations", "§ledger/        the shared ledger", "§learn/proposer who proposes"]},
    {"id": "reduce", "a": 142, "kind": "actor", "k": "05  proposing machine", "t": ["propose"],
     "b": ["groups observations into counted", "candidates, proposes edits;",
          "opt-in replay tests each add;", "~90 d unused → propose retire"]},
    {"id": "prop", "a": 180, "kind": "data", "k": "06  local state", "t": ["proposals.md"],
     "b": ["§~/.local/state/recall/learn/<date>", "add · reword · retire · skill · graduate",
          "+ evidence.json per candidate"]},
    {"id": "apply", "a": 218, "kind": "actor", "k": "07  same propose run", "t": ["apply"],
     "b": ["headless claude or kiro-cli edits", "fresh worktrees, never live files;",
          "the binary makes settings edits"],
     "pill": "open review → pending: apply\nholds back duplicates"},
    {"id": "review", "a": 252, "kind": "data", "k": "08  review", "t": ["PR or local branch"],
     "b": ["one per repo, a commit per proposal;", "opened as you, or as a bot through",
          "review.credentials, then assigned"]},
    {"id": "live", "a": 318, "kind": "data", "k": "09  on every machine", "t": ["live context"],
     "b": ["CLAUDE.md, Kiro steering files", "skills · scripts · tools", "hooks · permission rules"]},
]
NUDGE = {"apply": -48, "reduce": 48, "review": -28, "store": 28}  # breathing room around 06 and the gate

# (from, to, label, dashed); dashed reads, solid writes. GATE is the merge? diamond.
EDGES = [
    ("sess", "tx", "writes", False),
    ("tx", "obs", "reads", True),
    ("obs", "store", "sync uploads", False),
    ("store", "reduce", "reads observations + ledger,\nwrites the ledger back", True),
    ("reduce", "prop", "writes", False),
    ("prop", "apply", "reads + writes", False),
    ("apply", "review", "opens one review per repo", False),
    ("review", "GATE", "", False),
    ("GATE", "live", "on merge, repos update\nvia a cron you set up", False),
    ("live", "sess", "read at session start", True),
]
BIDIR = {("store", "reduce")}
LABEL_DY = {"apply": 14}


def esc(s):
    return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def card_height(n):
    h = 22 + 16 + len(n["t"]) * 22 + 4 + len(n["b"]) * 16
    if n.get("pill"):
        h += 34 + 16 * n["pill"].count("\n")
    return h + 18


def recall_loop():
    """The light SVG of the learning loop."""
    cx = cy = 0.0

    def P(a, r):
        t = math.radians(a)
        return cx + r * math.sin(t), cy - r * math.cos(t)

    nodes = [dict(n, h=card_height(n)) for n in NODES]

    def place():
        for n in nodes:
            n["x"], n["y"] = P(n["a"], R)
            n["x"] += NUDGE.get(n["id"], 0)

    place()
    minx = min(n["x"] - CW / 2 for n in nodes)
    maxx = max(n["x"] + CW / 2 for n in nodes)
    miny = min(n["y"] - n["h"] / 2 for n in nodes)
    maxy = max(n["y"] + n["h"] / 2 for n in nodes)
    brk0 = maxy + 24
    maxy = brk0 + 48 + 17
    cx, cy = M - minx, TOP - miny
    W, H = int(round(maxx - minx + 2 * M)), int(round(cy + maxy + M))
    place()
    by = {n["id"]: n for n in nodes}

    out = []
    o = out.append

    def halo(x, y, s, size=13.5, color=INK, anchor="middle", weight=500, family=None):
        fam = f' font-family="{family}"' if family else ""
        o(f'<text x="{x:.1f}" y="{y:.1f}" text-anchor="{anchor}" font-size="{size}" font-weight="{weight}"{fam} '
          f'fill="{color}" stroke="{BG}" stroke-width="6" stroke-linejoin="round" paint-order="stroke">{esc(s)}</text>')

    def inside(px, py, n, pad=12):
        return abs(px - n["x"]) <= CW / 2 + pad and abs(py - n["y"]) <= n["h"] / 2 + pad

    def exit_angle(n, direction):
        a = n["a"]
        while inside(*P(a, R), n):
            a += 0.1 * direction
        return a

    def bound_r(n, a):
        r = R
        while inside(*P(a, r), n, pad=-6):
            r -= 1
        return r

    def inner_r(n):
        r = R
        while inside(*P(n["a"], r), n, pad=10):
            r -= 1
        return r

    def ccw_dir(a):
        t = math.radians(a)
        return -math.cos(t), -math.sin(t)

    def to_bottom_then_flat(head, rt, end, turn=28):
        # head ends on the track at radius rt; arc counterclockwise to 6 o'clock, run flat, then turn into end
        b = P(180, rt)
        ex, ey = end
        p = head + f" A{rt},{rt} 0 0 0 {b[0]:.1f},{b[1]:.1f}"
        if abs(ey - b[1]) < 2:
            return p + f" L{ex:.1f},{ey:.1f}"
        tr = min(turn, abs(ey - b[1]))
        sg = 1 if ey > b[1] else -1
        return p + f" L{ex - tr:.1f},{b[1]:.1f} Q{ex:.1f},{b[1]:.1f} {ex:.1f},{b[1] + sg * tr:.1f} L{ex:.1f},{ey:.1f}"

    head_d = 'viewBox="0 0 10 10" refX="8" refY="5" markerWidth="9" markerHeight="9" markerUnits="userSpaceOnUse"'
    arrow = 'd="M1,1 L9,5 L1,9 L3,5 z"'
    o(f'<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{H}" viewBox="0 0 {W} {H}" font-family="{SANS}">')
    o(f'<defs>'
      f'<marker id="ah" {head_d} orient="auto"><path {arrow} fill="{INK}"/></marker>'
      f'<marker id="ahA" {head_d} orient="auto"><path {arrow} fill="{ACC}"/></marker>'
      f'<marker id="ahS" {head_d} orient="auto-start-reverse"><path {arrow} fill="{INK}"/></marker>'
      f'<pattern id="dots" width="22" height="22" patternUnits="userSpaceOnUse"><circle cx="1" cy="1" r="1" fill="#e2e8f0"/></pattern>'
      f'</defs>')
    o(f'<rect width="{W}" height="{H}" fill="{BG}"/>')
    o(f'<rect width="{W}" height="{H}" fill="url(#dots)"/>')

    # title and legend
    o(f'<text x="{M}" y="94" font-size="34" font-weight="700" letter-spacing="-0.8" fill="{INK}">The '
      f'<tspan font-family="{MONO}" font-weight="700" letter-spacing="-1.2">recall</tspan> learning loop</text>')
    o(f'<text x="{M}" y="128" font-size="15" fill="{MUTE}">Sessions become observations, observations become proposed edits,</text>')
    o(f'<text x="{M}" y="150" font-size="15" fill="{MUTE}">and merged edits become the next session’s context.</text>')
    lx, ly = W - M - 330, 74

    def legend(x, y, s):
        o(f'<text x="{x:.1f}" y="{y + 4.5:.1f}" font-size="12.5" fill="{INK}">{s}</text>')

    o(f'<rect x="{lx}" y="{ly - 8}" width="30" height="16" rx="4" fill="{INK}"/>')
    legend(lx + 42, ly, "actor: something that runs")
    o(f'<rect x="{lx}" y="{ly + 20}" width="30" height="16" rx="4" fill="#fff" stroke="{INK}" stroke-width="1.5"/>')
    legend(lx + 42, ly + 28, "data at rest")
    c2 = lx + 232
    o(f'<line x1="{c2}" y1="{ly}" x2="{c2 + 30}" y2="{ly}" stroke="{INK}" stroke-width="2" marker-end="url(#ah)"/>')
    legend(c2 + 42, ly, "writes")
    o(f'<line x1="{c2}" y1="{ly + 28}" x2="{c2 + 30}" y2="{ly + 28}" stroke="{INK}" stroke-width="2" '
      f'stroke-dasharray="5 5" marker-end="url(#ah)"/>')
    legend(c2 + 42, ly + 28, "reads")

    # the ring and its edges
    o(f'<circle cx="{cx}" cy="{cy}" r="{R}" fill="none" stroke="#eef2f7" stroke-width="28"/>')
    off = 9
    for s, t, lab, dashed in EDGES:
        start = end = None
        if s == "GATE":
            a1 = GATE + 3.2
        elif inside(*P(by[s]["a"], R), by[s]):
            a1 = exit_angle(by[s], +1)
        else:
            a1 = by[s]["a"] + off
            start = P(a1, bound_r(by[s], a1))
        if t == "GATE":
            a2 = GATE - 3.2
        elif inside(*P(by[t]["a"], R), by[t]):
            a2 = exit_angle(by[t], -1) - 0.6
        else:
            a2 = by[t]["a"] - off
            end = P(a2, bound_r(by[t], a2))
        if a2 < a1 and a1 - a2 > 180:
            a2 += 360
        p1, p2 = P(a1, R), P(a2, R)
        d = f"M{start[0]:.1f},{start[1]:.1f} L{p1[0]:.1f},{p1[1]:.1f} " if start else f"M{p1[0]:.1f},{p1[1]:.1f} "
        d += f"A{R},{R} 0 {1 if (a2 - a1) % 360 > 180 else 0} 1 {p2[0]:.1f},{p2[1]:.1f}"
        if end:
            d += f" L{end[0]:.1f},{end[1]:.1f}"
        dash = ' stroke-dasharray="7 6"' if dashed else ""
        both = ' marker-start="url(#ahS)"' if (s, t) in BIDIR else ""
        o(f'<path d="{d}" fill="none" stroke="{INK}" stroke-width="2"{dash} stroke-linecap="round" '
          f'stroke-linejoin="round" marker-end="url(#ah)"{both}/>')
        if lab:
            m = a1 + (a2 - a1) * (0.3 if t == "sess" else 0.5)
            x, y = P(m, R + 20)
            sn, cs = math.sin(math.radians(m)), math.cos(math.radians(m))
            anchor = "start" if sn > 0.15 else ("end" if sn < -0.15 else "middle")
            dy = 4 if anchor != "middle" else (-2 if cs > 0 else 14)
            dy += LABEL_DY.get(t, 0)
            for i, ln in enumerate(lab.split("\n")):
                halo(x, y + dy + 17 * i, ln, color=LABEL, anchor=anchor)

    # merge? diamond
    gx, gy = P(GATE, R)
    o(f'<g transform="translate({gx:.1f},{gy:.1f}) rotate(45)"><rect x="-11" y="-11" width="22" height="22" rx="3" fill="{ACC}"/></g>')
    halo(gx - 24, gy + 5, "merge?", size=14, color=ACC, anchor="end", weight=700)

    # feedback: the prior (09 -> 05) and the closed-review verdict (merge? -> 05)
    live, red = by["live"], by["reduce"]
    sx = cx - RP
    d = to_bottom_then_flat(f"M{sx:.1f},{live['y'] + live['h'] / 2 + 6:.1f} L{sx:.1f},{cy:.1f}", RP,
                            (red["x"] - 80, red["y"] - red["h"] / 2 - 8))
    o(f'<path d="{d}" fill="none" stroke="{ACC}" stroke-width="2" stroke-dasharray="7 6" stroke-linejoin="round" '
      f'stroke-linecap="round" marker-end="url(#ahA)"/>')
    halo(cx + 70, cy + RP - 10, "the prior: rules from 09, ledger from 04", color=ACC, weight=600)
    st, e0 = (gx + 10, gy + 12), P(272, RG)
    k = math.dist(st, e0) * 0.5
    tg = ccw_dir(272)
    head = (f"M{st[0]:.1f},{st[1]:.1f} C{st[0] + 0.55 * k:.1f},{st[1] + 0.85 * k:.1f} "
            f"{e0[0] - tg[0] * k:.1f},{e0[1] - tg[1] * k:.1f} {e0[0]:.1f},{e0[1]:.1f}")
    d = to_bottom_then_flat(head, RG, (red["x"] - CW / 2 - 6, cy + RG))
    o(f'<path d="{d}" fill="none" stroke="{ACC}" stroke-width="2" stroke-dasharray="7 6" stroke-linejoin="round" '
      f'stroke-linecap="round" marker-end="url(#ahA)"/>')
    halo(cx + 70, cy + RG - 30, "closed or dropped → rejected: returns", color=ACC, weight=600)
    halo(cx + 70, cy + RG - 12, "only reworded, on newer evidence", color=ACC, weight=600)

    # review-state check: 08 -> 07
    rev, app = by["review"], by["apply"]
    kx = rev["x"] + CW / 2 - 24
    y1, y2 = rev["y"] + rev["h"] / 2 + 5, app["y"] - app["h"] / 2 - 5
    o(f'<path d="M{kx:.1f},{y1:.1f} L{kx:.1f},{y2:.1f}" fill="none" stroke="{INK}" stroke-width="2" '
      f'stroke-dasharray="7 6" stroke-linecap="round" marker-end="url(#ah)"/>')
    ty = (y1 + y2) / 2 - 18
    halo(kx + 12, ty, "checks review state", color=LABEL, anchor="start")
    halo(kx + 12, ty + 17, "gh pr view or git", size=12, color=LABEL, anchor="start", weight=400, family=MONO)
    halo(kx + 12, ty + 34, "before propose + apply", size=13, color=LABEL, anchor="start")
    halo(kx + 12, ty + 51, "(also: recall proposals)", size=12, color=MUTE, anchor="start", weight=400)

    # recall propose: a bracket under 05..07
    xa, xb = app["x"] - CW / 2 + 10, red["x"] + CW / 2 - 10
    tick = max(app["y"] + app["h"] / 2, red["y"] + red["h"] / 2) + 40
    brk_y, sag = cy + brk0, 58
    half = (xb - xa) / 2
    rb = (half ** 2 + sag ** 2) / (2 * sag)
    ye = brk_y - sag
    o(f'<path d="M{xa:.1f},{tick:.1f} L{xa:.1f},{ye:.1f} A{rb:.1f},{rb:.1f} 0 0 0 {xb:.1f},{ye:.1f} L{xb:.1f},{tick:.1f}" '
      f'fill="none" stroke="#94a3b8" stroke-width="2.5" stroke-linejoin="round" stroke-linecap="round"/>')
    o(f'<text x="{cx}" y="{brk_y + 26:.1f}" text-anchor="middle" font-size="14" font-weight="700" font-family="{MONO}" '
      f'fill="{INK}">recall propose</text>')
    for i, ln in enumerate(["on the proposing machine, the recall sync timer runs 05 → 06 → 07 once a week,",
                            "starting with a rules sync; every machine's sync runs 03"]):
        o(f'<text x="{cx}" y="{brk_y + 46 + 17 * i:.1f}" text-anchor="middle" font-size="13" fill="{MUTE}">{esc(ln)}</text>')

    # You
    sr = inner_r(by["sess"])
    for color, width, marker in ((BG, 8, ""), (INK, 2, ' marker-end="url(#ah)"')):
        o(f'<line x1="{cx}" y1="{cy - YR - 4}" x2="{cx}" y2="{cy - sr + 2}" stroke="{color}" stroke-width="{width}"{marker}/>')
    halo(cx + 12, (cy - YR + cy - sr) / 2 + 4, "prompts · corrects", color="#334155", anchor="start")
    s1, s2 = P(GATE, YR + 4), P(GATE, R - 20)
    for color, width, marker in ((BG, 8, ""), (ACC, 2, ' marker-end="url(#ahA)"')):
        o(f'<line x1="{s1[0]:.1f}" y1="{s1[1]:.1f}" x2="{s2[0]:.1f}" y2="{s2[1]:.1f}" stroke="{color}" stroke-width="{width}"{marker}/>')
    mx, my = P(GATE, (YR + RP) / 2 + 8)
    o(f'<text transform="translate({mx:.1f},{my:.1f}) rotate({GATE - 270})" text-anchor="middle" y="-8" font-size="13.5" '
      f'font-weight="600" fill="{ACC}" stroke="{BG}" stroke-width="6" paint-order="stroke">reviews each change</text>')
    o(f'<circle cx="{cx}" cy="{cy}" r="{YR + 14}" fill="none" stroke="#e0e7ff" stroke-width="1"/>')
    o(f'<circle cx="{cx}" cy="{cy}" r="{YR}" fill="{BG}" stroke="{ACC}" stroke-width="2"/>')
    o(f'<circle cx="{cx}" cy="{cy - 24}" r="11" fill="none" stroke="{ACC}" stroke-width="2.2"/>')
    o(f'<path d="M{cx - 18},{cy + 8} a18,15 0 0 1 36,0" fill="none" stroke="{ACC}" stroke-width="2.2" stroke-linecap="round"/>')
    o(f'<text x="{cx}" y="{cy + 40}" text-anchor="middle" font-size="22" font-weight="700" letter-spacing="-0.4" fill="{INK}">You</text>')

    # cards
    for n in nodes:
        x0, y0 = n["x"] - CW / 2, n["y"] - n["h"] / 2
        actor = n["kind"] == "actor"
        tcol, bcol, kcol = ("#ffffff", "#cbd5e1", "#a5b4fc") if actor else (INK, LABEL, ACC)
        o(f'<rect x="{x0:.1f}" y="{y0 + 4:.1f}" width="{CW}" height="{n["h"]}" rx="14" fill="#020617" opacity="0.06"/>')
        if actor:
            o(f'<rect x="{x0:.1f}" y="{y0:.1f}" width="{CW}" height="{n["h"]}" rx="14" fill="{INK}"/>')
        else:
            o(f'<rect x="{x0:.1f}" y="{y0:.1f}" width="{CW}" height="{n["h"]}" rx="14" fill="#ffffff" stroke="{INK}" stroke-width="1.5"/>')
        y, xl = y0 + 28, x0 + 20
        o(f'<text x="{xl:.1f}" y="{y:.1f}" font-size="11" font-weight="700" letter-spacing="0.9" fill="{kcol}">{esc(n["k"].upper())}</text>')
        gx_, gy_ = x0 + CW - 26, y0 + 23
        if actor:
            o(f'<path d="M{gx_ - 5:.1f},{gy_ - 6:.1f} L{gx_ + 6:.1f},{gy_:.1f} L{gx_ - 5:.1f},{gy_ + 6:.1f} z" fill="{kcol}"/>')
        else:
            o(f'<g fill="none" stroke="{ACC}" stroke-width="1.6"><ellipse cx="{gx_:.1f}" cy="{gy_ - 5:.1f}" rx="7" ry="2.6"/>'
              f'<path d="M{gx_ - 7:.1f},{gy_ - 5:.1f} v10 a7,2.6 0 0 0 14,0 v-10"/></g>')
        y += 12
        for line in n["t"]:
            y += 22
            o(f'<text x="{xl:.1f}" y="{y:.1f}" font-size="18" font-weight="700" letter-spacing="-0.3" fill="{tcol}">{esc(line)}</text>')
        y += 4
        for line in n["b"]:
            y += 16
            if line.startswith("§"):
                o(f'<text x="{xl:.1f}" y="{y:.1f}" font-size="10.5" font-family="{MONO}" fill="{bcol}">{esc(line[1:])}</text>')
            else:
                o(f'<text x="{xl:.1f}" y="{y:.1f}" font-size="12.5" fill="{bcol}">{esc(line)}</text>')
        if n.get("pill"):
            y += 12
            lines = n["pill"].split("\n")
            ph = 22 + 16 * (len(lines) - 1)
            pw = max(len(line) for line in lines) * 6.6 + 30
            o(f'<rect x="{xl:.1f}" y="{y:.1f}" width="{pw:.0f}" height="{ph}" rx="11" fill="#eef2ff" stroke="#c7d2fe"/>')
            o(f'<circle cx="{xl + 12:.1f}" cy="{y + 11:.1f}" r="3.5" fill="{ACC}"/>')
            for i, line in enumerate(lines):
                o(f'<text x="{xl + 22:.1f}" y="{y + 15 + 16 * i:.1f}" font-size="11.5" font-weight="600" fill="#3730a3">{esc(line)}</text>')
    o("</svg>")
    return "\n".join(out) + "\n"


def themed(svg, theme):
    if theme == "light":
        return svg
    return re.sub(r"#[0-9a-fA-F]{6}\b|#[0-9a-fA-F]{3}\b", lambda m: DARK.get(m.group(0).lower(), m.group(0)), svg)


DIAGRAMS = {"recall-loop": recall_loop}


def main():
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    ap = argparse.ArgumentParser(description="Draw the docs diagrams and render them to PNG.")
    ap.add_argument("names", nargs="*", metavar="NAME",
                    help=f"diagrams to draw (default: all of {', '.join(DIAGRAMS)})")
    ap.add_argument("--out-dir", default=os.path.join(root, "docs", "img"), help="where the PNGs go")
    ap.add_argument("--svg-dir", help="keep the intermediate SVGs here (default: a temporary directory)")
    ap.add_argument("--no-png", action="store_true", help="only draw the SVGs; needs --svg-dir")
    args = ap.parse_args()
    unknown = [n for n in args.names if n not in DIAGRAMS]
    if unknown:
        ap.error(f"unknown diagram {', '.join(unknown)}; choose from {', '.join(DIAGRAMS)}")
    if args.no_png and not args.svg_dir:
        ap.error("--no-png needs --svg-dir")
    rsvg = None if args.no_png else shutil.which("rsvg-convert")
    if not args.no_png and not rsvg:
        sys.exit("rsvg-convert not found; install librsvg (brew install librsvg, apt install librsvg2-bin)")

    with tempfile.TemporaryDirectory() as tmp:
        svg_dir = args.svg_dir or tmp
        os.makedirs(svg_dir, exist_ok=True)
        os.makedirs(args.out_dir, exist_ok=True)
        for name in args.names or DIAGRAMS:
            light = DIAGRAMS[name]()
            for theme in ("light", "dark"):
                suffix = "" if theme == "light" else "-dark"
                svg = os.path.join(svg_dir, f"{name}{suffix}.svg")
                with open(svg, "w", encoding="utf-8") as f:
                    f.write(themed(light, theme))
                if args.svg_dir:
                    print(svg)
                if rsvg:
                    png = os.path.join(args.out_dir, f"{name}{suffix}@2x.png")
                    subprocess.run([rsvg, "-z", "2", svg, "-o", png], check=True)
                    print(png)


if __name__ == "__main__":
    main()

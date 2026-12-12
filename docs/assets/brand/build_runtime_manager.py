#!/usr/bin/env python3
"""Build the runtime-manager logo masters: mark, small cut, reversed mark, wordmark, lockups.

The mark is an open ring with a dot in its gap: an addon on the ring of its
cluster, and the reconcile loop that keeps it there. Every shape is a line of
one weight with round ends. The script writes two versions of each file:
  *-stroke.svg   editable source (stroked lines and dots)
  *.svg          master (filled outlines, nonzero fill)

Usage: python3 build_runtime_manager.py [out-dir]
"""
import math
import os
import sys

OUT = sys.argv[1] if len(sys.argv) > 1 else "."
os.makedirs(OUT, exist_ok=True)
TITLE = "runtime-manager"


def f(v):
    return f"{round(v, 2):g}"


def outline(poly, r):
    """Filled outline of an open polyline with round caps and joins."""
    pts = [poly[0]]
    for p in poly[1:]:  # drop repeated and collinear points
        if p != pts[-1]:
            pts.append(p)
    clean = [pts[0]]
    for i in range(1, len(pts) - 1):
        a, b, c = clean[-1], pts[i], pts[i + 1]
        cr = (b[0] - a[0]) * (c[1] - b[1]) - (b[1] - a[1]) * (c[0] - b[0])
        if abs(cr) > 1e-9:
            clean.append(b)
    clean.append(pts[-1])
    pts = clean
    dirs, norms = [], []
    for a, b in zip(pts, pts[1:]):
        L = math.hypot(b[0] - a[0], b[1] - a[1])
        d = ((b[0] - a[0]) / L, (b[1] - a[1]) / L)
        dirs.append(d)
        norms.append((-d[1], d[0]))

    def side(sign, seq_pts, seq_dirs, seq_norms):
        """Offset one side; returns list of path commands after the first point."""
        cmds = []
        for k in range(1, len(seq_pts) - 1):
            P = seq_pts[k]
            n1 = (seq_norms[k - 1][0] * sign, seq_norms[k - 1][1] * sign)
            n2 = (seq_norms[k][0] * sign, seq_norms[k][1] * sign)
            d1, d2 = seq_dirs[k - 1], seq_dirs[k]
            turn = d1[0] * d2[1] - d1[1] * d2[0]
            # this side is convex when the path turns away from it
            nd = n1[0] * d2[0] + n1[1] * d2[1]
            if nd < 0:  # convex: round join
                a = (P[0] + r * n1[0], P[1] + r * n1[1])
                b = (P[0] + r * n2[0], P[1] + r * n2[1])
                cmds.append(f"L{f(a[0])} {f(a[1])}")
                sweep = 1 if (n1[0] * n2[1] - n1[1] * n2[0]) > 0 else 0
                cmds.append(f"A{f(r)} {f(r)} 0 0 {sweep} {f(b[0])} {f(b[1])}")
            else:  # concave: mitre point
                dot = n1[0] * n2[0] + n1[1] * n2[1]
                m = (P[0] + r * (n1[0] + n2[0]) / (1 + dot), P[1] + r * (n1[1] + n2[1]) / (1 + dot))
                cmds.append(f"L{f(m[0])} {f(m[1])}")
            _ = turn
        last = seq_pts[-1]
        nl = (seq_norms[-1][0] * sign, seq_norms[-1][1] * sign)
        e = (last[0] + r * nl[0], last[1] + r * nl[1])
        cmds.append(f"L{f(e[0])} {f(e[1])}")
        return cmds

    n0 = norms[0]
    start = (pts[0][0] + r * n0[0], pts[0][1] + r * n0[1])
    path = [f"M{f(start[0])} {f(start[1])}"]
    path += side(1, pts, dirs, norms)
    # end cap: from +n to -n around the forward direction
    last, nl, dl = pts[-1], norms[-1], dirs[-1]
    e2 = (last[0] - r * nl[0], last[1] - r * nl[1])
    sweep = 1 if (nl[0] * dl[1] - nl[1] * dl[0]) > 0 else 0
    path.append(f"A{f(r)} {f(r)} 0 0 {sweep} {f(e2[0])} {f(e2[1])}")
    # back along the other side
    rp = pts[::-1]
    rd = [(-d[0], -d[1]) for d in dirs[::-1]]
    rn = [(-d[1], d[0]) for d in rd]
    path += side(1, rp, rd, rn)
    # start cap
    n0b = rn[-1]
    d0b = rd[-1]
    sweep = 1 if (n0b[0] * d0b[1] - n0b[1] * d0b[0]) > 0 else 0
    path.append(f"A{f(r)} {f(r)} 0 0 {sweep} {f(start[0])} {f(start[1])}")
    path.append("Z")
    return "".join(path)


def bbox(polys, r):
    xs = [p[0] for pl in polys for p in pl]
    ys = [p[1] for pl in polys for p in pl]
    return min(xs) - r, min(ys) - r, max(xs) + r, max(ys) + r


def move(polys, dx, dy, s=1.0):
    return [[(x * s + dx, y * s + dy) for x, y in pl] for pl in polys]



def pt(cx, cy, r, deg):
    a = math.radians(deg)
    return cx + r * math.cos(a), cy + r * math.sin(a)


def arc_outline(cx, cy, r, a0, a1, w):
    """Filled outline of a stroked arc from a0 to a1 degrees (clockwise on screen), round ends."""
    large = 1 if (a1 - a0) > 180 else 0
    o0, o1 = pt(cx, cy, r + w, a0), pt(cx, cy, r + w, a1)
    i0, i1 = pt(cx, cy, r - w, a0), pt(cx, cy, r - w, a1)
    return (f"M{f(o0[0])} {f(o0[1])}A{f(r + w)} {f(r + w)} 0 {large} 1 {f(o1[0])} {f(o1[1])}"
            f"A{f(w)} {f(w)} 0 0 1 {f(i1[0])} {f(i1[1])}"
            f"A{f(r - w)} {f(r - w)} 0 {large} 0 {f(i0[0])} {f(i0[1])}"
            f"A{f(w)} {f(w)} 0 0 1 {f(o0[0])} {f(o0[1])}Z")


def disc(cx, cy, r):
    return (f"M{f(cx - r)} {f(cy)}A{f(r)} {f(r)} 0 1 0 {f(cx + r)} {f(cy)}"
            f"A{f(r)} {f(r)} 0 1 0 {f(cx - r)} {f(cy)}Z")


class Mark:
    """The orbit: a ring of radius r with a gap from a0 to a1 (degrees), a dot of radius d at angle dot."""

    def __init__(self, cx, cy, r, w, d, a0, a1, dot=-45):
        self.cx, self.cy, self.r, self.w, self.d, self.a0, self.a1, self.dot = cx, cy, r, w, d, a0, a1, dot

    def scaled(self, s, cx, cy):
        return Mark(cx, cy, self.r * s, self.w * s, self.d * s, self.a0, self.a1, self.dot)

    def bbox(self):
        e = self.r + self.w
        return self.cx - e, self.cy - e, self.cx + e, self.cy + e

    def stroke(self, color):
        s = pt(self.cx, self.cy, self.r, self.a0)
        e = pt(self.cx, self.cy, self.r, self.a1)
        large = 1 if (self.a1 - self.a0) > 180 else 0
        dx, dy = pt(self.cx, self.cy, self.r, self.dot)
        return (f'<path fill="none" stroke="{color}" stroke-width="{f(2 * self.w)}" stroke-linecap="round" '
                f'd="M{f(s[0])} {f(s[1])}A{f(self.r)} {f(self.r)} 0 {large} 1 {f(e[0])} {f(e[1])}"/>'
                f'<circle fill="{color}" cx="{f(dx)}" cy="{f(dy)}" r="{f(self.d)}"/>')

    def fill(self):
        dx, dy = pt(self.cx, self.cy, self.r, self.dot)
        return arc_outline(self.cx, self.cy, self.r, self.a0, self.a1, self.w) + disc(dx, dy, self.d)


def write(name, viewbox, polys=(), r=12, marks=(), color="#000"):
    vb = " ".join(f(v) for v in viewbox)
    head = (f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="{vb}" role="img" aria-label="{TITLE}">'
            f"<title>{TITLE}</title>")
    with open(os.path.join(OUT, f"{name}-stroke.svg"), "w") as fh:
        fh.write(head)
        if polys:
            d = " ".join("M" + " L".join(f"{f(x)} {f(y)}" for x, y in pl) for pl in polys)
            fh.write(f'<path fill="none" stroke="{color}" stroke-width="{f(2 * r)}" '
                     f'stroke-linecap="round" stroke-linejoin="round" d="{d}"/>')
        for m in marks:
            fh.write(m.stroke(color))
        fh.write("</svg>\n")
    d = "".join(outline(pl, r) for pl in polys) + "".join(m.fill() for m in marks)
    with open(os.path.join(OUT, f"{name}.svg"), "w") as fh:
        fh.write(head + f'<path fill="{color}" fill-rule="nonzero" d="{d}"/></svg>\n')


R = 12  # half line: the line is 24 units on a 256 canvas

# ---- mark: ring radius 80, gap of 60 degrees centred at the upper right, dot radius 14 in the gap ----
MARK = Mark(128, 128, 80, R, 14, -15, 285)
write("runtime-manager-mark", (0, 0, 256, 256), marks=[MARK])

# ---- small cut for 16-47 px: line 32 (2 px at 16 px), wider gap so it stays open ----
write("runtime-manager-mark-small", (0, 0, 256, 256), marks=[Mark(128, 128, 76, 16, 18, 0, 270)])

# ---- reversed (white on dark) is thinned 1 unit per side against irradiation ----
write("runtime-manager-mark-reversed", (0, 0, 256, 256), marks=[Mark(128, 128, 80, R - 1, 13, -15, 285)],
      color="#fff")

# ---- wordmark: square monoline lowercase, same line as the mark ----
YT, YB, YD, YA, YC = -116, -12, 44, -148, -64  # x-height, baseline, descender, ascender, e-bar
W = 64
GLYPHS = {
    "r": ([[(0, YB), (0, YT), (44, YT)]], 44),
    "u": ([[(0, YT), (0, YB), (W, YB), (W, YT)]], W),
    "n": ([[(0, YB), (0, YT), (W, YT), (W, YB)]], W),
    "t": ([[(16, YA), (16, YB), (56, YB)], [(0, YT), (52, YT)]], 56),
    "i": ([[(0, YT), (0, YB)], [(0, YA - 12), (0.01, YA - 12)]], 0),  # the dot is a round end
    "m": ([[(0, YB), (0, YT), (120, YT), (120, YB)], [(60, YT), (60, YB)]], 120),
    "e": ([[(0, YC), (W, YC), (W, YT), (0, YT)], [(0, YT), (0, YB), (W, YB)]], W),
    "a": ([[(0, YT), (W, YT), (W, YB)], [(W, YC), (0, YC), (0, YB), (W, YB)]], W),
    "g": ([[(W, YB), (0, YB), (0, YT), (W, YT)], [(W, YT), (W, YD), (0, YD)]], W),
    "-": ([[(0, YC), (20, YC)]], 20),
}
GAP = 30                # white space between letters, outer edge to outer edge
KERN = {"r": -10}       # the r's open lower right needs less space after it


def set_word(word):
    polys, x = [], 0
    for ch in word:
        gp, w = GLYPHS[ch]
        polys += move(gp, x, 0)
        x += w + 2 * R + GAP + KERN.get(ch, 0)
    return polys


WORD = set_word(TITLE)
bx0, by0, bx1, by1 = bbox(WORD, R)
PAD = 24
write("runtime-manager-wordmark", (0, 0, bx1 - bx0 + 2 * PAD, by1 - by0 + 2 * PAD),
      polys=move(WORD, PAD - bx0, PAD - by0))

# ---- horizontal lockup: mark at 1x (same line as the letters), centred on the x-height, 56 units before the "r" ----
SH = 1.0
xh_mid = (YT - R + YB + R) / 2
mx0, my0, mx1, my1 = MARK.bbox()
mw, mh = (mx1 - mx0) * SH, (my1 - my0) * SH
hy0, hy1 = min(by0, xh_mid - mh / 2), max(by1, xh_mid + mh / 2)
word_h = move(WORD, mw + 56 - bx0 + PAD, PAD - hy0)
mark_h = MARK.scaled(SH, PAD + mw / 2, PAD - hy0 + xh_mid)
write("runtime-manager-horizontal", (0, 0, mw + 56 + (bx1 - bx0) + 2 * PAD, hy1 - hy0 + 2 * PAD),
      polys=word_h, marks=[mark_h])

# ---- stacked lockup: mark at 1.6x, centred 48 units above the ascender ----
S = 1.6
ww = bx1 - bx0
ms = (mx1 - mx0) * S
top = by0 - 48 - ms
word_s = move(WORD, PAD - bx0, PAD - top)
mark_s = MARK.scaled(S, PAD + ww / 2, PAD + ms / 2)
write("runtime-manager-stacked", (0, 0, ww + 2 * PAD, by1 - top + 2 * PAD), polys=word_s, marks=[mark_s])

print("written to", OUT)

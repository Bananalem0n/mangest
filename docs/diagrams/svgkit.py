"""Self-checking dark SVG kit for swimlanes and block diagrams (use for >3 diagrams or any swimlane).

Copy next to the generator (e.g. docs/30-architecture/<topic>/svgkit.py) and import it from flows.py / blocks.py.
Boxes size themselves from their text, arrows are orthogonal polylines anchored to box edges, and
Canvas.svg() runs check(), which FAILS the build on: overlapping boxes, items outside the canvas, diagonal
arrow segments, arrows that cut through a box they don't connect, labels sitting on a box, labels overlapping
labels, and diamond text wider than the rhombus at that height.
What check() can NOT see: a label lying on ANOTHER arrow's line, and words wrapping awkwardly -> vision QA crops.

Usage:
    cv = Canvas(1900, 900, 'name')
    L = Lanes(cv, [(lane, sub, kind), ...], [(phase, sub), ...], col_w=250, lane_h=100)
    a = cv.box(L.x(0), L.y(0), 180, 'Title', ['line · line', 'line'], 'amber')
    g = cv.diamond(L.x(1), L.y(0), 90, 56, ['Approve?'], 'amber')
    cv.arrow([a.R(), g.L()], a, g, label='submit')          # pass frm/to so the cut-through check skips them
    cv.arrow(hv(g.T(), a.T(L.x(0, 40))), g, a, 'rose', 'no', lpos=(x, L.ytop(0) + 20))
    legend(cv, 20, L.bottom + 26); footer(cv, 20, L.bottom + 50, 'Invariant: ...')
    svg = cv.svg()
"""
import html
import textwrap

C = {  # kind: (fill, stroke). Give each actor organisation its own kind in swimlanes.
    'amber': ('rgba(120,53,15,0.35)', '#fbbf24'),
    'orange': ('rgba(124,45,18,0.40)', '#fb923c'),
    'lime': ('rgba(54,83,20,0.45)', '#a3e635'),
    'teal': ('rgba(19,78,74,0.45)', '#2dd4bf'),
    'cyan': ('rgba(8,51,68,0.50)', '#22d3ee'),
    'blue': ('rgba(30,58,138,0.45)', '#60a5fa'),
    'emerald': ('rgba(6,78,59,0.45)', '#34d399'),  # app / automation
    'sky': ('rgba(12,74,110,0.45)', '#38bdf8'),  # client device
    'violet': ('rgba(76,29,149,0.40)', '#a78bfa'),  # data
    'rose': ('rgba(136,19,55,0.40)', '#fb7185'),  # security / identity
    'slate': ('rgba(30,41,59,0.60)', '#94a3b8'),  # external
    'bus': ('rgba(251,146,60,0.22)', '#fdba74'),
}
TXT, DIM, LINE, BG = '#cbd5e1', '#64748b', '#1e293b', '#020617'
MAIN, FEED, ROSE = '#94a3b8', '#64748b', '#fb7185'
FS_T, FS_L, LH, CW = 10.5, 9, 11.5, 0.6  # title size, body size, body line height, char width / font size


def esc(s):
    return html.escape(s, quote=False)


def tw(s, fs):
    return len(s) * fs * CW


def wrap(para, maxc):
    """Wrap on ' · ' so no line starts with '·'; never break identifiers at hyphens."""
    lines, cur = [], ''
    for seg in para.split(' · ') if para else []:
        cand = f'{cur} · {seg}' if cur else seg
        if len(cand) + 2 <= maxc:
            cur = cand
            continue
        if cur:
            lines.append(cur + ' ·')
        parts = textwrap.wrap(seg, maxc, break_on_hyphens=False) or ['']
        lines += parts[:-1]
        cur = parts[-1]
    return lines + [cur] if cur else lines


class Box:
    def __init__(s, cx, cy, w, title, lines=(), kind='slate', h=None, dashed=False):
        s.cx, s.cy, s.w, s.kind, s.dashed = cx, cy, w, kind, dashed
        s.tlines = textwrap.wrap(title, int((w - 10) / (FS_T * CW)), break_on_hyphens=False)
        s.lines = []
        for para in ([lines] if isinstance(lines, str) else lines):
            s.lines += wrap(para, int((w - 12) / (FS_L * CW)))
        need = 17 + (len(s.tlines) - 1) * 13 + (12.5 + (len(s.lines) - 1) * LH if s.lines else 0) + 7
        s.h = h or need
        assert s.h >= need, f'{title!r}: needs h={need}, got {s.h}'
        s.x, s.y = cx - w / 2, cy - s.h / 2
        s.name = title

    def T(s, x=None): return (s.cx if x is None else x, s.y)
    def B(s, x=None): return (s.cx if x is None else x, s.y + s.h)
    def L(s, y=None): return (s.x, s.cy if y is None else y)
    def R(s, y=None): return (s.x + s.w, s.cy if y is None else y)

    def svg(s):
        fill, stroke = C[s.kind]
        dash = ' stroke-dasharray="5,3"' if s.dashed else ''
        o = [f'<rect x="{s.x:.1f}" y="{s.y:.1f}" width="{s.w}" height="{s.h:.1f}" rx="6" fill="#0f172a"/>',
             f'<rect x="{s.x:.1f}" y="{s.y:.1f}" width="{s.w}" height="{s.h:.1f}" rx="6" fill="{fill}" '
             f'stroke="{stroke}" stroke-width="1.5"{dash}/>']
        y = s.y + 17
        for ln in s.tlines:
            o.append(f'<text x="{s.cx}" y="{y:.1f}" text-anchor="middle" font-size="{FS_T}" font-weight="700" '
                     f'fill="{stroke}">{esc(ln)}</text>')
            y += 13
        y += -0.5
        for ln in s.lines:
            o.append(f'<text x="{s.cx}" y="{y:.1f}" text-anchor="middle" font-size="{FS_L}" fill="{TXT}">{esc(ln)}</text>')
            y += LH
        return '\n'.join(o)


class Diamond:
    def __init__(s, cx, cy, w, h, lines, kind='amber'):
        s.cx, s.cy, s.w, s.h, s.lines, s.kind = cx, cy, w, h, lines, kind
        s.x, s.y = cx - w / 2, cy - h / 2
        s.name = ' '.join(lines)
        for i, ln in enumerate(lines):  # text must fit the rhombus width at its own height
            dy = abs((i - (len(lines) - 1) / 2) * LH) + 5
            avail = w * (1 - 2 * dy / h) - 8
            assert tw(ln, FS_L) <= avail, f'diamond {s.name!r}: line {ln!r} too wide ({tw(ln, FS_L):.0f}>{avail:.0f})'

    def T(s, x=None): return (s.cx, s.y)
    def B(s, x=None): return (s.cx, s.y + s.h)
    def L(s, y=None): return (s.x, s.cy)
    def R(s, y=None): return (s.x + s.w, s.cy)

    def svg(s):
        fill, stroke = C[s.kind]
        pts = f'{s.cx},{s.y} {s.x + s.w},{s.cy} {s.cx},{s.y + s.h} {s.x},{s.cy}'
        o = [f'<polygon points="{pts}" fill="#0f172a"/>',
             f'<polygon points="{pts}" fill="{fill}" stroke="{stroke}" stroke-width="1.5"/>']
        for i, ln in enumerate(s.lines):
            y = s.cy + (i - (len(s.lines) - 1) / 2) * LH + 3
            o.append(f'<text x="{s.cx}" y="{y:.1f}" text-anchor="middle" font-size="{FS_L}" font-weight="700" '
                     f'fill="{stroke}">{esc(ln)}</text>')
        return '\n'.join(o)


# orthogonal route helpers: p, q are anchor points; mx / my is the x / y of the middle leg
def hv(p, q): return [p, (q[0], p[1]), q]
def vh(p, q): return [p, (p[0], q[1]), q]
def hvh(p, q, mx): return [p, (mx, p[1]), (mx, q[1]), q]
def vhv(p, q, my): return [p, (p[0], my), (q[0], my), q]


class Canvas:
    def __init__(s, W, H, name):
        s.W, s.H, s.name = W, H, name
        s.bg, s.items, s.arrows, s.notes, s.labels = [], [], [], [], []

    def box(s, *a, **k):
        b = Box(*a, **k)
        s.items.append(b)
        return b

    def diamond(s, *a, **k):
        d = Diamond(*a, **k)
        s.items.append(d)
        return d

    def arrow(s, pts, frm=None, to=None, style='main', label=None, lpos=None, anchor=None, both=False):
        """style: main (solid) | feed (grey dashed) | rose (reject/exception). An explicit lpos defaults to
        anchor='start' (label to the RIGHT of a vertical line, x = line + 6); centred labels read as struck through."""
        pts = [(float(x), float(y)) for x, y in pts]
        color = {'main': MAIN, 'feed': FEED, 'rose': ROSE}[style]
        s.arrows.append(dict(pts=pts, frm=frm, to=to, style=style, color=color, both=both))
        if label:
            if lpos is None:  # beside the longest segment, never on it
                segs = list(zip(pts, pts[1:]))
                (x1, y1), (x2, y2) = max(segs, key=lambda g: abs(g[0][0] - g[1][0]) + abs(g[0][1] - g[1][1]))
                if x1 == x2:
                    lpos, anchor = (x1 + 6, (y1 + y2) / 2 + 3), anchor or 'start'
                else:
                    lpos, anchor = ((x1 + x2) / 2, y1 - 5), anchor or 'middle'
            s.labels.append(dict(text=label, pos=lpos, anchor=anchor or 'start', color=color))

    def note(s, x, y, text, color=DIM, anchor='start', size=8.5, weight=400):
        s.notes.append(dict(x=x, y=y, text=text, color=color, anchor=anchor, size=size, weight=weight))

    @staticmethod
    def _rect(it, pad=0):
        return (it.x - pad, it.y - pad, it.x + it.w + pad, it.y + it.h + pad)

    @staticmethod
    def _hit(a, b):
        return a[0] < b[2] and b[0] < a[2] and a[1] < b[3] and b[1] < a[3]

    def _label_rect(s, lb):
        w, (x, y) = tw(lb['text'], 8), lb['pos']
        x0 = {'start': x, 'middle': x - w / 2, 'end': x - w}[lb['anchor']]
        return (x0, y - 8, x0 + w, y + 2)

    def check(s):
        errs = []
        for i, a in enumerate(s.items):
            r = s._rect(a)
            if r[0] < 0 or r[1] < 0 or r[2] > s.W or r[3] > s.H:
                errs.append(f'{a.name!r} outside canvas {r}')
            for b in s.items[i + 1:]:
                if s._hit(s._rect(a, 4), s._rect(b)):
                    errs.append(f'overlap: {a.name!r} / {b.name!r}')
        for ar in s.arrows:
            for (x1, y1), (x2, y2) in zip(ar['pts'], ar['pts'][1:]):
                if x1 != x2 and y1 != y2:
                    errs.append(f'diagonal segment in arrow {ar["pts"]}')
                seg = (min(x1, x2), min(y1, y2), max(x1, x2) + 0.01, max(y1, y2) + 0.01)
                for it in s.items:
                    if it is ar['frm'] or it is ar['to']:
                        continue
                    if s._hit(seg, s._rect(it, -1)):
                        errs.append(f'arrow {getattr(ar["frm"], "name", "?")!r}->{getattr(ar["to"], "name", "?")!r} '
                                    f'cuts through {it.name!r}')
        lrects = [(lb['text'], s._label_rect(lb)) for lb in s.labels]
        for i, (t, r) in enumerate(lrects):
            if r[0] < 0 or r[2] > s.W:
                errs.append(f'label {t!r} outside canvas')
            for it in s.items:
                if s._hit(r, s._rect(it, 1)):
                    errs.append(f'label {t!r} sits on {it.name!r}')
            for t2, r2 in lrects[i + 1:]:
                if s._hit(r, r2):
                    errs.append(f'label {t!r} overlaps label {t2!r}')
        if errs:
            raise SystemExit(f'[{s.name}] layout check failed:\n  ' + '\n  '.join(errs))

    def svg(s):
        s.check()
        o = [svg_open(s.W, s.H)] + s.bg
        for ar in s.arrows:  # arrows before boxes so boxes mask them
            p = ' '.join(f'{x:.1f},{y:.1f}' for x, y in ar['pts'])
            dash = '' if ar['style'] == 'main' else ' stroke-dasharray="5,4"'
            mk = {'main': 'm-main', 'feed': 'm-feed', 'rose': 'm-rose'}[ar['style']]
            start = f' marker-start="url(#{mk}-s)"' if ar['both'] else ''
            o.append(f'<polyline points="{p}" fill="none" stroke="{ar["color"]}" stroke-width="1.5"{dash} '
                     f'marker-end="url(#{mk})"{start}/>')
        o += [it.svg() for it in s.items]
        for lb in s.labels:
            x, y = lb['pos']
            o.append(f'<text x="{x:.1f}" y="{y:.1f}" text-anchor="{lb["anchor"]}" font-size="8" fill="{lb["color"]}" '
                     f'style="paint-order:stroke;stroke:{BG};stroke-width:3px">{esc(lb["text"])}</text>')
        for n in s.notes:
            o.append(f'<text x="{n["x"]}" y="{n["y"]}" text-anchor="{n["anchor"]}" font-size="{n["size"]}" '
                     f'font-weight="{n["weight"]}" fill="{n["color"]}">{esc(n["text"])}</text>')
        return '\n'.join(o + ['</svg>'])


def _marker(mid, color, start=False):
    path = 'M8,0 L0,4 L8,8 z' if start else 'M0,0 L8,4 L0,8 z'
    ref = 1 if start else 7
    return (f'<marker id="{mid}" markerWidth="8" markerHeight="8" refX="{ref}" refY="4" orient="auto" '
            f'markerUnits="userSpaceOnUse"><path d="{path}" fill="{color}"/></marker>')


DEFS = ('<defs><pattern id="grid" width="40" height="40" patternUnits="userSpaceOnUse"><path d="M 40 0 L 0 0 0 40" '
        'fill="none" stroke="#1e293b" stroke-width="0.5"/></pattern>'
        + ''.join(_marker(m, c) + _marker(m + '-s', c, True)
                  for m, c in (('m-main', MAIN), ('m-feed', FEED), ('m-rose', ROSE))) + '</defs>')


def svg_open(w, h):
    # ligatures off: JetBrains Mono draws `--`, `->` as single glyphs
    return (f'<svg viewBox="0 0 {w} {h}" width="100%" xmlns="http://www.w3.org/2000/svg" '
            f'font-family="\'JetBrains Mono\', ui-monospace, Menlo, monospace" style="font-variant-ligatures:none">{DEFS}'
            f'<rect width="{w}" height="{h}" fill="{BG}"/><rect width="{w}" height="{h}" fill="url(#grid)"/>')


def region(cv, x, y, w, h, label, color='#fbbf24', dash='8,4'):
    """Dashed group. Keep child box tops >= y + 26 so the title is not struck by them."""
    cv.bg.append(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="12" fill="none" stroke="{color}" '
                 f'stroke-width="1" stroke-dasharray="{dash}" opacity="0.85"/>'
                 f'<text x="{x + 12}" y="{y + 16}" font-size="10" font-weight="700" fill="{color}">{esc(label)}</text>')


class Lanes:
    """Swimlane frame: rows = actors, columns = phases. Cell coordinates via .x(col, dx), .y(lane, dy), .ytop(lane)."""

    def __init__(s, cv, lanes, cols, col_w, lane_h=104, label_w=200, hdr=54, top=0):
        s.cv, s.lanes, s.cols, s.col_w, s.lane_h, s.label_w, s.hdr, s.top = cv, lanes, cols, col_w, lane_h, label_w, hdr, top
        s.bottom = top + hdr + lane_h * len(lanes)
        W = cv.W
        for i, (name, sub, kind) in enumerate(lanes):
            y, stroke = top + hdr + i * lane_h, C[kind][1]
            cv.bg.append(f'<rect x="0" y="{y}" width="{W}" height="{lane_h}" '
                         f'fill="{"rgba(15,23,42,0.55)" if i % 2 else "none"}"/>')
            cv.bg.append(f'<rect x="0" y="{y}" width="{label_w}" height="{lane_h}" fill="rgba(15,23,42,0.92)"/>')
            cv.bg.append(f'<rect x="0" y="{y}" width="4" height="{lane_h}" fill="{stroke}"/>')
            cv.bg.append(f'<line x1="0" y1="{y}" x2="{W}" y2="{y}" stroke="{LINE}"/>')
            names = textwrap.wrap(name, int((label_w - 22) / (11 * CW)), break_on_hyphens=False)
            subs = textwrap.wrap(sub, int((label_w - 22) / (8.5 * CW)), break_on_hyphens=False)
            block = len(names) * 13 + len(subs) * 11
            yy = y + (lane_h - block) / 2 + 10
            for ln in names:
                cv.bg.append(f'<text x="14" y="{yy:.1f}" font-size="11" font-weight="700" fill="{stroke}">{esc(ln)}</text>')
                yy += 13
            for ln in subs:
                cv.bg.append(f'<text x="14" y="{yy + 1:.1f}" font-size="8.5" fill="{DIM}">{esc(ln)}</text>')
                yy += 11
        cv.bg.append(f'<line x1="0" y1="{s.bottom}" x2="{W}" y2="{s.bottom}" stroke="{LINE}"/>')
        for j, (title, sub) in enumerate(cols):
            x0 = label_w + j * col_w
            cv.bg.append(f'<line x1="{x0}" y1="{top + hdr}" x2="{x0}" y2="{s.bottom}" stroke="{LINE}" stroke-dasharray="3,4"/>')
            cv.bg.append(f'<text x="{x0 + col_w / 2}" y="{top + hdr - 22}" text-anchor="middle" font-size="12" '
                         f'font-weight="700" fill="#e2e8f0">{esc(title)}</text>')
            cv.bg.append(f'<text x="{x0 + col_w / 2}" y="{top + hdr - 8}" text-anchor="middle" font-size="8.5" '
                         f'fill="{DIM}">{esc(sub)}</text>')

    def x(s, col, dx=0):
        return s.label_w + col * s.col_w + s.col_w / 2 + dx

    def x0(s, col):
        return s.label_w + col * s.col_w

    def y(s, lane, dy=0):
        return s.top + s.hdr + lane * s.lane_h + s.lane_h / 2 + dy

    def ytop(s, lane):
        return s.top + s.hdr + lane * s.lane_h


def legend(cv, x, y, extra=()):
    items = [('main', 'main flow'), ('feed', 'data feed · optional path'), ('rose', 'reject · exception')] + list(extra)
    for style, text in items:
        color = {'main': MAIN, 'feed': FEED, 'rose': ROSE}[style]
        dash = '' if style == 'main' else ' stroke-dasharray="5,4"'
        mk = {'main': 'm-main', 'feed': 'm-feed', 'rose': 'm-rose'}[style]
        cv.bg.append(f'<line x1="{x}" y1="{y}" x2="{x + 34}" y2="{y}" stroke="{color}" stroke-width="1.5"{dash} '
                     f'marker-end="url(#{mk})"/><text x="{x + 42}" y="{y + 3}" font-size="9" fill="{TXT}">{esc(text)}</text>')
        x += 54 + tw(text, 9) + 24
    return x


def footer(cv, x, y, text):
    cv.bg.append(f'<text x="{x}" y="{y}" font-size="9" fill="{DIM}">{esc(text)}</text>')

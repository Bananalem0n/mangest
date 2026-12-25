"""Actor swimlane for mangest phase 1 (Ansible). Source of the boxes: docs/PRD.md.

Regenerate: python3 docs/diagrams/gen_actors.py
Writes phase1-actors.html and phase1-actors.png next to this file.
"""
import pathlib
import subprocess

from svgkit import C, DIM, FEED, MAIN, TXT, Canvas, Lanes, esc, hv, hvh, tw, vhv

HERE = pathlib.Path(__file__).resolve().parent
CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
NAME = 'phase1-actors'

LABEL_W, COL_W, LANE_H, TOP, SLOTS = 180, 176, 112, 56, 9
BW = 146
W = LABEL_W + SLOTS * COL_W + 40

LANES = [
    ('Admin', 'installs, connects, owns credentials', 'amber'),
    ('Author', 'the expert who prepares tasks', 'orange'),
    ('Operator', 'new joiner · field tech · developer', 'sky'),
    ('mangest', 'web UI + runner', 'emerald'),
    ('Git repository', 'source of truth', 'violet'),
    ('Servers', 'managed hosts', 'slate'),
    ('Later actors', 'suggested, not in the PRD yet', 'rose'),
]
PHASES = [  # title, sub, first slot, slot count
    ('1 · Set up', 'once, by the admin', 0, 2),
    ('2 · Prepare', 'once per task, by the author', 2, 2),
    ('3 · Run', 'every time, by the operator', 4, 4),
    ('4 · Result', 'every time', 8, 1),
]


def build():
    cv = Canvas(W, 10, NAME)
    L = Lanes(cv, LANES, [], col_w=COL_W, lane_h=LANE_H, label_w=LABEL_W, top=TOP)
    cv.H = L.bottom + 62

    cv.note(14, 24, 'mangest · phase 1 (Ansible) · who does what', '#e2e8f0', size=13, weight=700)
    cv.note(14, 41, 'Draft from docs/PRD.md. In version 1 one login may play Admin, Author and Operator '
                    '(open question 1).', DIM, size=9)
    for title, sub, start, n in PHASES:
        x0, mid = L.x0(start), L.x0(start) + n * COL_W / 2
        cv.bg.append(f'<line x1="{x0}" y1="{TOP + L.hdr}" x2="{x0}" y2="{L.bottom}" stroke="#334155" '
                     f'stroke-dasharray="3,4"/>')
        cv.bg.append(f'<text x="{mid}" y="{TOP + L.hdr - 22}" text-anchor="middle" font-size="12" font-weight="700" '
                     f'fill="#e2e8f0">{esc(title)}</text>')
        cv.bg.append(f'<text x="{mid}" y="{TOP + L.hdr - 8}" text-anchor="middle" font-size="8.5" '
                     f'fill="{DIM}">{esc(sub)}</text>')

    def box(slot, lane, title, lines=(), dashed=False):
        return cv.box(L.x(slot), L.y(lane), BW, title, list(lines), LANES[lane][2], dashed=dashed)

    # 1 · Set up
    a1 = box(0, 0, 'Connect git repo', ['repo URL + access key'])
    a2 = box(1, 0, 'Add servers', ['hosts · SSH credential'])
    m1 = box(0, 3, 'Clone and sync', ['reads playbooks + hosts'])
    g1 = box(0, 4, 'Playbook repo', ['playbooks · roles', 'inventory · group_vars'])
    # 2 · Prepare
    u1 = box(2, 1, 'Upload a playbook', ['or write it in the repo'])
    u2 = box(3, 1, 'Save a task', ['playbook + hosts', 'preset vars', 'argument form'])
    m3 = box(2, 3, 'Commit the upload', ['authored as the user'])
    # 3 · Run
    o1 = box(4, 2, 'Pick a task', ['from the list'])
    d = cv.diamond(L.x(5), L.y(2), 110, 56, ['Custom', 'args?'], 'sky')
    o2 = box(6, 2, 'Fill the form', ['arguments · tags', 'host limit'])
    o3 = box(7, 2, 'Click Run')
    m5 = box(7, 3, 'Run ansible-playbook', ['presets + arguments', 'pushed over SSH'])
    s1 = box(7, 5, 'Execute the tasks', ['return output + files'])
    # 4 · Result
    m6 = box(8, 3, 'Record the run', ['output + result file'])
    o4 = box(8, 2, 'See the result', ['live output', 'download the file'])
    a3 = box(8, 0, 'Review run history', ['who ran what, and when'])
    # Later actors
    box(5, 6, 'Approver', ['signs off risky runs'], dashed=True)
    box(7, 6, 'Scheduler / webhook', ['runs with no person'], dashed=True)
    box(8, 6, 'Auditor', ['read-only run history'], dashed=True)

    cv.arrow([a1.R(), a2.L()], a1, a2)
    cv.arrow([a1.B(), m1.T()], a1, m1)
    cv.arrow([m1.B(), g1.T()], m1, g1, 'feed', 'clone · pull', both=True)
    cv.arrow(hv(a2.R(), u1.T()), a2, u1)
    cv.arrow([u1.R(), u2.L()], u1, u2)
    cv.arrow([u1.B(), m3.T()], u1, m3, label='upload')
    cv.arrow([m3.B(), (L.x(2), L.y(4)), g1.R()], m3, g1, 'feed', 'push')
    cv.arrow(hv(u2.R(), o1.T()), u2, o1, label='published')
    cv.arrow([o1.R(), d.L()], o1, d)
    cv.arrow([d.R(), o2.L()], d, o2, label='yes')
    cv.arrow(vhv(d.T(), o3.T(), L.ytop(2) + 16), d, o3, 'feed', 'no: one click',
             lpos=(L.x(6), L.ytop(2) + 11), anchor='middle')
    cv.arrow([o2.R(), o3.L()], o2, o3)
    cv.arrow([o3.B(), m5.T()], o3, m5, label='run')
    cv.arrow([m5.B(), s1.T()], m5, s1, label='SSH', both=True)
    cv.arrow([m5.R(), m6.L()], m5, m6)
    cv.arrow([m6.T(), o4.B()], m6, o4)
    mx = m6.R()[0] + 22
    cv.arrow(hvh(m6.R(), a3.R(), mx), m6, a3, 'feed', 'history', lpos=(mx - 6, L.y(1) + 3), anchor='end')

    x, y = 20, L.bottom + 26
    for style, text in (('main', 'main flow'), ('feed', 'data feed · optional path')):
        color = {'main': MAIN, 'feed': FEED}[style]
        dash = '' if style == 'main' else ' stroke-dasharray="5,4"'
        cv.bg.append(f'<line x1="{x}" y1="{y}" x2="{x + 34}" y2="{y}" stroke="{color}" stroke-width="1.5"{dash} '
                     f'marker-end="url(#m-{style})"/><text x="{x + 42}" y="{y + 3}" font-size="9" '
                     f'fill="{TXT}">{esc(text)}</text>')
        x += 54 + tw(text, 9) + 24
    cv.bg.append(f'<rect x="{x}" y="{y - 7}" width="34" height="14" rx="4" fill="none" stroke="{C["rose"][1]}" '
                 f'stroke-width="1.5" stroke-dasharray="5,3"/><text x="{x + 42}" y="{y + 3}" font-size="9" '
                 f'fill="{TXT}">suggested actor, not in the PRD yet</text>')
    cv.bg.append(f'<text x="20" y="{L.bottom + 48}" font-size="9" fill="{DIM}">'
                 f'{esc("Rule: every change to playbooks goes through git; every run is recorded with who started it.")}'
                 f'</text>')
    return cv


def main():
    cv = build()
    svg = cv.svg()
    page = ('<!doctype html><html><head><meta charset="utf-8"><title>mangest phase 1 actors</title>'
            '<style>html,body{margin:0;background:#020617;font-variant-ligatures:none}'
            f'svg{{display:block;width:{cv.W}px;height:{cv.H}px}}</style></head><body>{svg}</body></html>')
    out = HERE / f'{NAME}.html'
    out.write_text(page)
    png = HERE / f'{NAME}.png'
    subprocess.run([CHROME, '--headless=new', '--hide-scrollbars', '--force-device-scale-factor=1.5',
                    f'--window-size={cv.W},{cv.H}', '--virtual-time-budget=4000', f'--screenshot={png}',
                    f'file://{out}'], check=True, capture_output=True)
    print(f'{out}\n{png}\n{cv.W}x{cv.H}, {len(cv.items)} boxes, {len(cv.arrows)} arrows')


if __name__ == '__main__':
    main()

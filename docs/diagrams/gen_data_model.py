"""Draws the slice-2 data model from the schema itself, so the picture cannot drift from the SQL.

It builds two throwaway SQLite databases (slice 1 as built; slice 1 plus the proposal), reads the tables,
columns and foreign keys back out, and writes data-model.html beside this file.

The picture is a snapshot of slice 2. The script records how it was drawn: it does not run on the
current schema, which has more tables and repeats every migration in data-model.sql.
"""
import html, pathlib, sqlite3, tempfile

ROOT = pathlib.Path(__file__).resolve().parents[2]
MIGRATIONS = sorted((ROOT / "internal/store/migrations").glob("*.sql"))
PROPOSAL = ROOT / "docs/data-model/data-model.sql"
OUT = pathlib.Path(__file__).with_name("data-model.html")

def schema(with_proposal):
    with tempfile.TemporaryDirectory() as d:
        db = sqlite3.connect(pathlib.Path(d) / "m.db", isolation_level=None)
        db.execute("PRAGMA foreign_keys = ON")
        for f in MIGRATIONS: db.executescript(f.read_text())
        if with_proposal: db.executescript(PROPOSAL.read_text())
        out = {}
        for (t,) in db.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'"):
            cols = [(r[1], r[2], bool(r[5])) for r in db.execute(f"PRAGMA table_info({t})")]
            fks = {}
            for r in db.execute(f"PRAGMA foreign_key_list({t})"): fks.setdefault(r[3], set()).add(r[2])
            out[t] = (cols, fks)
        db.close()
        return out

OLD, NEW = schema(False), schema(True)

# Where each table sits: (column, row). Tables that only make sense together sit side by side.
PLACE = {"sessions": (0, 0), "users": (1, 0), "user_group_members": (2, 0), "user_groups": (3, 0), "audit_events": (4, 0),
         "project_members": (0, 1), "projects": (1, 1), "project_groups": (2, 1), "task_groups": (3, 1), "environments": (4, 1),
         "inventory_sources": (0, 2), "repositories": (1, 2), "tasks": (2, 2), "task_fields": (3, 2),
         "server_groups": (0, 3), "servers": (1, 3), "run_servers": (2, 3), "runs": (3, 3)}
assert set(PLACE) == set(NEW), set(PLACE) ^ set(NEW)
# Links kept by name only, on purpose: history outlives what it describes. Drawn dashed.
SOFT = [("runs", "tasks"), ("run_servers", "servers")]
# Lines to these three would cross everything; the last line of the box says the same.
TAGGED = {"projects": "projects", "users": "users", "environments": "environments"}
DIRECT = {("project_members", "projects"), ("project_members", "users"), ("sessions", "users"), ("user_group_members", "users"), ("project_groups", "projects")}
def tags_of(t):
    tags = [w for p, w in TAGGED.items() if t != p and any(p in ps for ps in NEW[t][1].values()) and (t, p) not in DIRECT]
    if t in ("runs", "audit_events") and "projects" not in tags: tags.insert(0, "projects")
    return tags

W, LH, HEAD, GAPX, GAPY, X0, Y0 = 232, 17, 30, 56, 54, 24, 76
esc = html.escape
boxes, row_h = {}, {}
for t, (c, r) in PLACE.items():
    cols, fks = NEW[t]
    old = {c0[0] for c0 in OLD.get(t, ([], {}))[0]}
    shown, folded = [], 0
    for name, typ, pk in cols:
        if pk or name in fks or name not in old or t not in OLD: shown.append((name, typ, pk, name in fks, t in OLD and name not in old))
        else: folded += 1
    if t not in OLD: shown = [(n, ty, pk, fk, False) for n, ty, pk, fk, _ in shown]
    h = HEAD + LH * (len(shown) + (1 if folded else 0) + (1 if tags_of(t) else 0)) + 10
    boxes[t] = dict(c=c, r=r, shown=shown, folded=folded, h=h, new=t not in OLD)
    row_h[r] = max(row_h.get(r, 0), h)
row_y = {}; y = Y0
for r in sorted(row_h): row_y[r] = y; y += row_h[r] + GAPY
for b in boxes.values(): b["x"] = X0 + b["c"] * (W + GAPX); b["y"] = row_y[b["r"]]
H_ER = y - GAPY + 20; W_ER = X0 * 2 + 5 * W + 4 * GAPX

def anchor(a, b):
    """Points on the facing edges of box a (child) and box b (parent)."""
    A, B = boxes[a], boxes[b]
    if A["r"] == B["r"]:
        ya = A["y"] + 16
        return (A["x"] if B["x"] < A["x"] else A["x"] + W, ya), (B["x"] + W if B["x"] < A["x"] else B["x"], ya)
    up = B["y"] < A["y"]
    ax = A["x"] + W / 2 + (B["c"] - A["c"]) * 22; bx = B["x"] + W / 2 + (A["c"] - B["c"]) * 22
    return (ax, A["y"] if up else A["y"] + A["h"]), (bx, B["y"] + B["h"] if up else B["y"])

svg = []
edges = set()
for t, (cols, fks) in NEW.items():
    for col, parents in fks.items():
        for p in parents:
            if p in TAGGED and (t, p) not in DIRECT: continue
            edges.add((t, p, False))
for a, b in SOFT: edges.add((a, b, True))
for a, b, soft in sorted(edges):
    (x1, y1), (x2, y2) = anchor(a, b)
    svg.append(f'<line x1="{x1:.0f}" y1="{y1:.0f}" x2="{x2:.0f}" y2="{y2:.0f}" class="edge{" soft" if soft else ""}" marker-end="url(#arr{"s" if soft else ""})"/><circle cx="{x1:.0f}" cy="{y1:.0f}" r="3" class="dotend{" soft" if soft else ""}"/>')
for t, b in boxes.items():
    x, y0 = b["x"], b["y"]
    tags = tags_of(t)
    svg.append(f'<rect x="{x}" y="{y0}" width="{W}" height="{b["h"]}" rx="8" class="box"/><rect x="{x}" y="{y0}" width="{W}" height="{HEAD}" rx="8" class="head{" newt" if b["new"] else ""}"/><rect x="{x}" y="{y0 + HEAD - 8}" width="{W}" height="8" class="head{" newt" if b["new"] else ""}"/>')
    svg.append(f'<text x="{x + 12}" y="{y0 + 20}" class="tname">{esc(t)}</text>')
    ly = y0 + HEAD + 14
    for name, typ, pk, fk, added in b["shown"]:
        mark = "PK" if pk and not fk else "PK FK" if pk else "FK" if fk else ""
        svg.append(f'<text x="{x + 12}" y="{ly}" class="col{" add" if added else ""}">{esc(name)}</text><text x="{x + W - 10}" y="{ly}" class="mark" text-anchor="end">{mark}</text>')
        ly += LH
    if b["folded"]: svg.append(f'<text x="{x + 12}" y="{ly}" class="fold">+ {b["folded"]} columns kept from slice 1</text>'); ly += LH
    if tags: svg.append(f'<text x="{x + 12}" y="{ly}" class="tag">{esc("→ " + ", ".join(tags))}</text>')

# The second picture: how a followed inventory file keeps the server list in step.
ACT = ["Project admin", "mangest", "Copy of the\nrepository", "Ansible\n(on this machine)", "Database"]
STEPS = [
    (0, 1, "Follow inventories/prod.ini as Production"),
    (1, 2, "git fetch, then move to the newest commit"),
    (1, 3, "ansible-inventory --list on that file (static files only)"),
    (3, 1, "hosts, groups, address, port, login user"),
    (1, 4, "one transaction: add new servers, update changed ones, mark missing ones as left the file"),
    (1, 3, "connection test for each new or changed server"),
    (3, 1, "login, Python, sudo: passed or failed, per server"),
    (1, 4, "status per server, one audit event for the read"),
    (1, 0, "“2 added, 1 address changed, 1 no longer in the file”"),
]
SX, SW, SY0, SSTEP = 110, 262, 96, 40
H_SEQ = SY0 + SSTEP * (len(STEPS) + 2) + 30; W_SEQ = SX * 2 + SW * (len(ACT) - 1)
seq = []
for i, a in enumerate(ACT):
    x = SX + i * SW
    seq.append(f'<rect x="{x - 76}" y="24" width="152" height="46" rx="8" class="box"/>')
    parts = a.split("\n"); top = 52 if len(parts) == 1 else 43
    for j, part in enumerate(parts): seq.append(f'<text x="{x}" y="{top + j * 16}" class="actor" text-anchor="middle">{esc(part)}</text>')
    seq.append(f'<line x1="{x}" y1="70" x2="{x}" y2="{H_SEQ - 46}" class="life"/>')
for n, (a, b, label) in enumerate(STEPS):
    yy = SY0 + SSTEP * (n + 1); x1, x2 = SX + a * SW, SX + b * SW
    seq.append(f'<line x1="{x1}" y1="{yy}" x2="{x2 + (8 if x2 < x1 else -8)}" y2="{yy}" class="msg{" back" if b < a else ""}" marker-end="url(#arr)"/>')
    seq.append(f'<text x="{min(x1, x2) + 12}" y="{yy - 8}" class="mlabel"><tspan class="n">{n + 1}</tspan>  {esc(label)}</text>')
yy = SY0 + SSTEP * (len(STEPS) + 1)
seq.append(f'<rect x="{SX + SW - 8}" y="{yy - 16}" width="{SW * 3 + 16}" height="30" rx="6" class="loop"/><text x="{SX + SW + 8}" y="{yy + 4}" class="mlabel">After every later sync of the repository, steps 3 to 8 run again without anyone asking.</text>')

DEFS = '<defs><marker id="arr" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto"><path d="M0 0L10 5L0 10z" fill="#8f96a0"/></marker><marker id="arrs" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto"><path d="M0 0L10 5L0 10z" fill="#5d636c"/></marker></defs>'
OUT.write_text(f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>mangest: data model for slice 2</title>
<style>
  body {{ margin: 0; background: #0c0d0f; color: #e8eaed; font: 14px/1.5 -apple-system, "Segoe UI", Inter, sans-serif; }}
  main {{ padding: 28px 32px 48px; width: max-content; }}
  h1 {{ font-size: 20px; margin: 0 0 4px; }} h2 {{ font-size: 16px; margin: 40px 0 4px; }} p {{ margin: 0 0 14px; color: #a2a8b1; max-width: 100ch; }}
  .legend {{ display: flex; gap: 6px 22px; max-width: 1380px; flex-wrap: wrap; color: #a2a8b1; font-size: 13px; margin-bottom: 4px; }} .legend b {{ color: #e8eaed; font-weight: 500; }}
  .sw {{ display: inline-block; width: 12px; height: 12px; border-radius: 3px; vertical-align: -1px; margin-right: 6px; }}
  svg {{ display: block; }} svg text {{ font-family: ui-monospace, "SF Mono", Menlo, monospace; font-size: 12px; fill: #c9cdd3; }}
  .box {{ fill: #15171a; stroke: #2f333a; }} .head {{ fill: #23262b; }} .head.newt {{ fill: #1d3a30; }}
  svg text.tname {{ font-weight: 600; fill: #f2f3f5; font-size: 13px; }} svg text.tag {{ fill: #8f96a0; font-size: 11.5px; font-family: -apple-system, sans-serif; }}
  svg text.add {{ fill: #5fd0a3; }} svg text.mark {{ fill: #8f96a0; font-size: 10.5px; }} svg text.fold {{ fill: #6f757e; font-family: -apple-system, sans-serif; }}
  .edge {{ stroke: #8f96a0; stroke-width: 1.3; }} .edge.soft {{ stroke: #5d636c; stroke-dasharray: 5 4; }} .dotend {{ fill: #8f96a0; }} .dotend.soft {{ fill: #5d636c; }}
  svg text.actor {{ font-family: -apple-system, sans-serif; font-size: 13px; fill: #f2f3f5; font-weight: 500; }}
  .life {{ stroke: #2f333a; stroke-dasharray: 4 5; }} .msg {{ stroke: #8f96a0; stroke-width: 1.3; }} .msg.back {{ stroke-dasharray: 6 4; }}
  svg text.mlabel {{ font-family: -apple-system, sans-serif; font-size: 12.5px; fill: #c9cdd3; }} svg tspan.n {{ fill: #5fd0a3; font-weight: 600; }}
  .loop {{ fill: #15171a; stroke: #2f333a; }}
</style></head><body><main>
<h1>mangest: data model for slice 2</h1>
<p>Drawn from <code>docs/data-model/data-model.sql</code> applied on top of the four slice-1 migrations.</p>
<div class="legend"><span><i class="sw" style="background:#1d3a30"></i><b>New table</b></span><span><i class="sw" style="background:#23262b"></i><b>Slice-1 table</b>, with new columns in <span style="color:#5fd0a3">green</span></span>
<span><b>Arrow</b>: each row of the dotted end points at one row of the arrow end, and the database enforces it</span><span><b>Dashed</b>: kept by id and name only, so history survives a deletion</span>
<span><b>→ projects, users, environments</b> as a box's last line: the table also points at those; the lines are left out to keep the picture readable</span></div>
<svg width="{W_ER}" height="{H_ER}" viewBox="0 0 {W_ER} {H_ER}" role="img" aria-label="Tables and how they point at each other">{DEFS}{"".join(svg)}</svg>
<h2>Following an inventory file</h2>
<p>What happens when a project admin tells mangest to follow a hosts file, and after every later sync. Solid arrows are requests, dashed arrows are answers.</p>
<svg width="{W_SEQ}" height="{H_SEQ}" viewBox="0 0 {W_SEQ} {H_SEQ}" role="img" aria-label="Sequence: following an inventory file">{DEFS}{"".join(seq)}</svg>
</main></body></html>
""")
print(f"{OUT.relative_to(ROOT)}: {len(NEW)} tables, {len(edges)} links drawn, {W_ER}x{H_ER} and {W_SEQ}x{H_SEQ}")

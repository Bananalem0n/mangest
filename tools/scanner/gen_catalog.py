"""Generate a mangest evidence YAML block from an XCCDF content file or data stream."""
import argparse
import json
import sys

from scap_common import (
    Refusal,
    control_id,
    is_valid_id,
    local_name,
    safe_events,
    write_atomic,
)

DEFAULT_MAX_BYTES = 67108864
DEFAULT_MAX_DEPTH = 64
MAX_CONTROLS = 5000
MAX_TITLE_BYTES = 120


def truncate_utf8_bytes(text, max_bytes):
    encoded = text.encode('utf-8')
    if len(encoded) <= max_bytes:
        return text
    cut = encoded[:max_bytes]
    while True:
        try:
            return cut.decode('utf-8')
        except UnicodeDecodeError:
            cut = cut[:-1]


def validate_args(args):
    if not is_valid_id(args.check):
        raise Refusal('The check identifier is not valid.')
    if args.revision < 1:
        raise Refusal('The check revision must be at least 1.')
    if not args.profile:
        raise Refusal('The profile identifier is required.')


def parse_content(path, target_profile, max_bytes, max_depth):
    depth = 0
    found_profile = False
    in_target_profile = False
    profile_depth = 0

    in_rule = False
    rule_depth = 0
    current_rule_id = None
    current_title = ''
    current_refs = []

    selected = {}
    rules = {}

    for event, elem in safe_events(path, max_bytes, max_depth, label='content file'):
        name = local_name(elem.tag)
        if event == 'start':
            depth += 1
            if name == 'Profile' and not in_target_profile:
                if elem.attrib.get('id') == target_profile:
                    if found_profile:
                        raise Refusal('The content file defines the target profile more than once.')
                    found_profile = True
                    in_target_profile = True
                    profile_depth = depth
            elif in_target_profile and depth == profile_depth + 1 and name == 'select':
                idref = elem.attrib.get('idref', '')
                sel = elem.attrib.get('selected', '')
                if not idref or sel not in ('true', 'false'):
                    raise Refusal('The profile contains an invalid select entry.')
                selected[idref] = (sel == 'true')
            elif name == 'Rule' and not in_rule:
                in_rule = True
                rule_depth = depth
                current_rule_id = elem.attrib.get('id', '')
                current_title = ''
                current_refs = []
        else:
            if in_rule and depth == rule_depth + 1:
                if name == 'title':
                    current_title = ' '.join(''.join(elem.itertext()).split())
                elif name == 'reference':
                    href = elem.attrib.get('href', '').strip()
                    ref_text = ' '.join(''.join(elem.itertext()).split())
                    current_refs.append((href, ref_text))
            elif in_rule and depth == rule_depth and name == 'Rule':
                if current_rule_id:
                    rules[current_rule_id] = (current_title, current_refs)
                in_rule = False
                current_rule_id = None
            elif in_target_profile and depth == profile_depth and name == 'Profile':
                in_target_profile = False
            depth -= 1

    if not found_profile:
        raise Refusal('The requested profile was not found in the content file.')

    active_ids = [rid for rid, is_selected in selected.items() if is_selected]
    if not active_ids:
        raise Refusal('The profile selects no rules.')
    if len(active_ids) > MAX_CONTROLS:
        raise Refusal('The profile selects more than 5,000 controls.')

    catalog = []
    seen_cids = set()
    for rid in active_ids:
        if rid not in rules:
            raise Refusal(f'A selected rule has no Rule definition. ({rid})')
        cid = control_id(rid)
        if cid in seen_cids:
            raise Refusal(f'A scanner rule identifier could not be mapped safely. ({rid})')
        seen_cids.add(cid)
        raw_title, refs = rules[rid]
        title = truncate_utf8_bytes(raw_title, MAX_TITLE_BYTES)
        if not title:
            raise Refusal(f'A selected rule has an empty title. ({rid})')
        catalog.append((cid, title, refs))

    catalog.sort(key=lambda item: item[0])
    return catalog


def format_yaml(check, revision, catalog):
    lines = [
        'evidence:',
        '  format: mangest.control-evidence/1',
        f'  check: {check}',
        f'  revision: {revision}',
        '  controls:',
    ]
    for cid, title, _refs in catalog:
        lines.append(f'    - {{id: {cid}, title: {json.dumps(title, ensure_ascii=False)}}}')
    return '\n'.join(lines) + '\n'


def run(args):
    validate_args(args)
    catalog = parse_content(args.content, args.profile, args.max_bytes, args.max_depth)
    yaml_text = format_yaml(args.check, args.revision, catalog)
    if args.references_out:
        refs_out = []
        for cid, _title, refs in catalog:
            for href, ref_text in refs:
                refs_out.append({
                    'control_id': cid,
                    'href': href,
                    'reference': ref_text,
                    'status': 'unverified',
                })
        write_atomic(args.references_out, json.dumps(refs_out, ensure_ascii=False, indent=2) + '\n')
    sys.stdout.write(yaml_text)
    return 0


def build_parser():
    parser = argparse.ArgumentParser(description='Generate a mangest evidence YAML block from SCAP content.')
    parser.add_argument('--content', required=True)
    parser.add_argument('--profile', required=True)
    parser.add_argument('--check', required=True)
    parser.add_argument('--revision', required=True, type=int)
    parser.add_argument('--references-out')
    parser.add_argument('--max-bytes', type=int, default=DEFAULT_MAX_BYTES)
    parser.add_argument('--max-depth', type=int, default=DEFAULT_MAX_DEPTH)
    return parser


def main(argv=None):
    parser = build_parser()
    try:
        args = parser.parse_args(argv)
    except SystemExit as exc:
        return exc.code if isinstance(exc.code, int) else 2
    try:
        return run(args)
    except Refusal as exc:
        print(str(exc), file=sys.stderr)
        return 2
    except Exception:
        print('The catalog generator failed unexpectedly.', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())

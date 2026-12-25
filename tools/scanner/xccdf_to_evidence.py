"""Convert one plain OpenSCAP XCCDF results XML file into mangest findings JSON."""
import argparse
import json
from pathlib import Path
import sys

from scap_common import (
    Refusal,
    control_id,
    is_valid_id,
    local_name,
    safe_events,
    write_atomic,
)

DEFAULT_MAX_BYTES = 33554432
DEFAULT_MAX_DEPTH = 64
MAX_CONTROLS = 5000

OUTCOME_MAP = {
    'pass': ('met', 'Scanner reported pass.'),
    'fail': ('not_met', 'Scanner reported fail.'),
    'notapplicable': ('not_applicable', 'Scanner reported not applicable.'),
    'notchecked': ('unknown', 'Scanner reported not judged.'),
    'unknown': ('unknown', 'Scanner reported not judged.'),
    'informational': ('unknown', 'Scanner reported not judged.'),
    'error': ('check_failed', 'Scanner could not run this check.'),
    'fixed': ('check_failed', 'Scanner unexpectedly tried to fix this setting.'),
}


def validate_args(args):
    if not is_valid_id(args.check):
        raise Refusal('The check identifier is not valid.')
    if args.revision < 1:
        raise Refusal('The check revision must be at least 1.')
    host = args.host
    if not host or host in ('.', '..'):
        raise Refusal('The host name is not valid.')
    if '/' in host or '\\' in host or '\x00' in host:
        raise Refusal('The host name is not valid.')
    if any(ord(ch) < 32 or ord(ch) == 127 for ch in host):
        raise Refusal('The host name is not valid.')
    if Path(args.out).name != f'{host}.json':
        raise Refusal('The output path must end with the host name and .json.')
    if not args.distribution or not args.version:
        raise Refusal('The platform distribution and version are required.')
    if len(json.dumps({'distribution': args.distribution, 'version': args.version}, separators=(',', ':')).encode('utf-8')) > 300:
        raise Refusal('The platform information exceeds the allowed size.')
    if not args.profile:
        raise Refusal('The expected profile identifier is required.')


def parse_results(path, expected_profile, max_bytes, max_depth):
    test_result_count = 0
    in_test_result = False
    test_result_depth = 0
    depth = 0

    profile_matched = False
    profile_seen = False

    in_rule_result = False
    rule_result_depth = 0
    current_rule_id = None
    rule_results_count = 0

    controls = {}
    seen_rules = set()

    for event, elem in safe_events(path, max_bytes, max_depth, label='scanner results file'):
        name = local_name(elem.tag)
        if event == 'start':
            depth += 1
            if name == 'TestResult' and not in_test_result:
                test_result_count += 1
                if test_result_count > 1:
                    raise Refusal('The scanner results file contains more than one TestResult.')
                in_test_result = True
                test_result_depth = depth
            elif in_test_result and depth == test_result_depth + 1:
                if name == 'profile':
                    profile_seen = True
                    if elem.attrib.get('idref') == expected_profile:
                        profile_matched = True
                elif name == 'rule-result':
                    in_rule_result = True
                    rule_result_depth = depth
                    current_rule_id = elem.attrib.get('idref', '')
                    rule_results_count = 0
                    # A rule listed twice is refused even when one entry
                    # is notselected: which one counts would be a guess.
                    if current_rule_id in seen_rules:
                        raise Refusal(f'A scanner rule appears more than once. ({current_rule_id})')
                    seen_rules.add(current_rule_id)
        else:
            if in_rule_result and depth == rule_result_depth + 1 and name == 'result':
                rule_results_count += 1
                if rule_results_count > 1:
                    raise Refusal(f'A rule-result has more than one result element. ({current_rule_id})')
                raw_outcome = (elem.text or '').strip()
                if raw_outcome != 'notselected':
                    if raw_outcome not in OUTCOME_MAP:
                        raise Refusal('The scanner reported an unrecognized outcome.')
                    cid = control_id(current_rule_id)
                    if cid in controls:
                        raise Refusal(f'A scanner rule identifier could not be mapped safely. ({current_rule_id})')
                    outcome, observed = OUTCOME_MAP[raw_outcome]
                    controls[cid] = {
                        'id': cid,
                        'outcome': outcome,
                        'observed': observed,
                        'expected': '',
                    }
            elif in_rule_result and depth == rule_result_depth and name == 'rule-result':
                if rule_results_count != 1:
                    raise Refusal(f'A rule-result does not have a single result element. ({current_rule_id})')
                in_rule_result = False
                current_rule_id = None
            elif in_test_result and depth == test_result_depth and name == 'TestResult':
                in_test_result = False
            depth -= 1

    if test_result_count != 1 or not profile_seen or not profile_matched:
        raise Refusal('The scanner results do not match the expected profile.')
    if not controls:
        raise Refusal('The scanner results contain no mapped controls.')
    if len(controls) > MAX_CONTROLS:
        raise Refusal('The scanner results exceed the 5,000 control limit.')

    return [controls[cid] for cid in sorted(controls)]


def convert(args):
    validate_args(args)
    controls = parse_results(args.results, args.profile, args.max_bytes, args.max_depth)
    payload = {
        'format': 'mangest.control-evidence/1',
        'check': args.check,
        'revision': args.revision,
        'host': args.host,
        'platform': {
            'distribution': args.distribution,
            'version': args.version,
        },
        'controls': controls,
    }
    encoded = json.dumps(payload, ensure_ascii=False, indent=2) + '\n'
    write_atomic(args.out, encoded)
    return len(controls)


def build_parser():
    parser = argparse.ArgumentParser(description='Convert plain XCCDF results XML to mangest findings JSON.')
    parser.add_argument('--results', required=True)
    parser.add_argument('--profile', required=True)
    parser.add_argument('--check', required=True)
    parser.add_argument('--revision', required=True, type=int)
    parser.add_argument('--host', required=True)
    parser.add_argument('--distribution', required=True)
    parser.add_argument('--version', required=True)
    parser.add_argument('--out', required=True)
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
        count = convert(args)
    except Refusal as exc:
        print(str(exc), file=sys.stderr)
        return 2
    except Exception:
        print('The converter failed unexpectedly.', file=sys.stderr)
        return 1
    print(f'Wrote {count} controls for {args.host}.')
    return 0


if __name__ == '__main__':
    sys.exit(main())

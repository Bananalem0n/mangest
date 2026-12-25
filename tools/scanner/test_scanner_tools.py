"""Unit tests for the scanner converter and catalog generator."""
import contextlib
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import unittest

SCANNER_DIR = Path(__file__).resolve().parent
if str(SCANNER_DIR) not in sys.path:
    sys.path.insert(0, str(SCANNER_DIR))

import gen_catalog
import xccdf_to_evidence

TESTDATA = SCANNER_DIR / 'testdata'
PROFILE = 'xccdf_org.ssgproject.content_profile_cis_level1_server'
RULE_PREFIX = 'xccdf_org.ssgproject.content_rule_'
STD2_ID_RE = re.compile(r'^[a-z0-9][a-z0-9-]{0,62}\Z')
STD2_OUTCOMES = {'met', 'not_met', 'not_applicable', 'unknown', 'check_failed'}


def run_cli(fn, argv):
    out_buf = io.StringIO()
    err_buf = io.StringIO()
    with contextlib.redirect_stdout(out_buf), contextlib.redirect_stderr(err_buf):
        rc = fn(argv)
    return rc, out_buf.getvalue(), err_buf.getvalue()


class ConverterTests(unittest.TestCase):
    def _base_args(self, results_path, out_path, **overrides):
        opts = {
            'results': str(results_path),
            'profile': PROFILE,
            'check': 'cis-ubuntu-2404',
            'revision': '1',
            'host': 'web-01',
            'distribution': 'Ubuntu',
            'version': '24.04',
            'out': str(out_path),
        }
        opts.update(overrides)
        argv = []
        for k, v in opts.items():
            argv.extend([f'--{k}', str(v)])
        return argv

    def _assert_std2_valid(self, data):
        self.assertEqual(
            set(data.keys()),
            {'format', 'check', 'revision', 'host', 'platform', 'controls'},
        )
        self.assertEqual(data['format'], 'mangest.control-evidence/1')
        self.assertEqual(set(data['platform'].keys()), {'distribution', 'version'})
        self.assertLessEqual(len(data['controls']), 5000)
        for ctrl in data['controls']:
            self.assertEqual(set(ctrl.keys()), {'id', 'outcome', 'observed', 'expected'})
            self.assertRegex(ctrl['id'], STD2_ID_RE)
            self.assertIn(ctrl['outcome'], STD2_OUTCOMES)
            self.assertLessEqual(len(ctrl['observed'].encode('utf-8')), 300)
            self.assertLessEqual(len(ctrl['expected'].encode('utf-8')), 200)

    def test_all_outcomes_and_std2_contract(self):
        with tempfile.TemporaryDirectory() as tmp:
            out_path = Path(tmp) / 'web-01.json'
            rc, out, err = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_all.xml', out_path),
            )
            self.assertEqual(rc, 0, err)
            self.assertEqual(out.strip(), 'Wrote 8 controls for web-01.')
            self.assertEqual(err, '')
            data = json.loads(out_path.read_text(encoding='utf-8'))
            self._assert_std2_valid(data)
            by_id = {c['id']: c for c in data['controls']}
            self.assertNotIn('nsel-rule', by_id)
            self.assertEqual(by_id['pass-rule']['outcome'], 'met')
            self.assertEqual(by_id['fail-rule']['outcome'], 'not_met')
            self.assertEqual(by_id['na-rule']['outcome'], 'not_applicable')
            self.assertEqual(by_id['nc-rule']['outcome'], 'unknown')
            self.assertEqual(by_id['unk-rule']['outcome'], 'unknown')
            self.assertEqual(by_id['info-rule']['outcome'], 'unknown')
            self.assertEqual(by_id['err-rule']['outcome'], 'check_failed')
            self.assertEqual(by_id['fix-rule']['outcome'], 'check_failed')
            self.assertEqual(
                [c['id'] for c in data['controls']],
                sorted(c['id'] for c in data['controls']),
            )

    def test_byte_for_byte_stable(self):
        with tempfile.TemporaryDirectory() as tmp:
            out1 = Path(tmp) / 'a' / 'web-01.json'
            out2 = Path(tmp) / 'b' / 'web-01.json'
            out1.parent.mkdir()
            out2.parent.mkdir()
            rc1, _, _ = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_all.xml', out1),
            )
            rc2, _, _ = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_all.xml', out2),
            )
            self.assertEqual(rc1, 0)
            self.assertEqual(rc2, 0)
            self.assertEqual(out1.read_bytes(), out2.read_bytes())

    def test_testresult_root_shape(self):
        with tempfile.TemporaryDirectory() as tmp:
            out_path = Path(tmp) / 'web-01.json'
            rc, _, err = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_root_testresult.xml', out_path),
            )
            self.assertEqual(rc, 0, err)
            data = json.loads(out_path.read_text(encoding='utf-8'))
            self._assert_std2_valid(data)
            self.assertEqual([c['id'] for c in data['controls']], ['sshd-disable-root-login'])

    def test_testdata_refusals_leave_no_output(self):
        cases = [
            ('results_doctype.xml', 'not valid'),
            ('results_entity.xml', 'not valid'),
            ('results_deep.xml', 'not valid'),
            ('results_wrong_profile.xml', 'expected profile'),
            ('results_bad_prefix.xml', 'could not be mapped safely'),
            ('results_long_id.xml', 'could not be mapped safely'),
            ('results_collision.xml', 'could not be mapped safely'),
        ]
        for filename, snippet in cases:
            with self.subTest(filename=filename), tempfile.TemporaryDirectory() as tmp:
                out_path = Path(tmp) / 'web-01.json'
                rc, out, err = run_cli(
                    xccdf_to_evidence.main,
                    self._base_args(TESTDATA / filename, out_path),
                )
                self.assertEqual(rc, 2)
                self.assertEqual(out, '')
                self.assertIn(snippet, err)
                self.assertFalse(out_path.exists())

    def test_size_cap_and_symlinks(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = Path(tmp)
            out_path = tmp_dir / 'web-01.json'
            rc, _, err = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_all.xml', out_path, **{'max-bytes': '200'}),
            )
            self.assertEqual(rc, 2)
            self.assertIn('larger than', err)
            self.assertFalse(out_path.exists())

            link_in = tmp_dir / 'link.xml'
            os.symlink(TESTDATA / 'results_all.xml', link_in)
            rc, _, err = run_cli(xccdf_to_evidence.main, self._base_args(link_in, out_path))
            self.assertEqual(rc, 2)
            self.assertIn('could not be opened', err)
            self.assertFalse(out_path.exists())

            real_target = tmp_dir / 'real.json'
            real_target.write_text('keep', encoding='utf-8')
            link_out = tmp_dir / 'web-01.json'
            os.symlink(real_target, link_out)
            rc, _, err = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_root_testresult.xml', link_out),
            )
            self.assertEqual(rc, 2)
            self.assertIn('symlink', err)
            self.assertEqual(real_target.read_text(encoding='utf-8'), 'keep')

    def test_generated_edge_refusals(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = Path(tmp)
            out_path = tmp_dir / 'web-01.json'

            bad_outcome = tmp_dir / 'bad_outcome.xml'
            bad_outcome.write_text(
                '<?xml version="1.0"?>'
                '<TestResult xmlns="http://checklists.nist.gov/xccdf/1.2">'
                f'<profile idref="{PROFILE}"/>'
                f'<rule-result idref="{RULE_PREFIX}r1"><result>bogus</result></rule-result>'
                '</TestResult>',
                encoding='utf-8',
            )
            rc, _, err = run_cli(xccdf_to_evidence.main, self._base_args(bad_outcome, out_path))
            self.assertEqual(rc, 2)
            self.assertIn('unrecognized outcome', err)
            self.assertFalse(out_path.exists())

            twice = tmp_dir / 'twice.xml'
            twice.write_text(
                '<?xml version="1.0"?>'
                '<TestResult xmlns="http://checklists.nist.gov/xccdf/1.2">'
                f'<profile idref="{PROFILE}"/>'
                f'<rule-result idref="{RULE_PREFIX}r1"><result>notselected</result></rule-result>'
                f'<rule-result idref="{RULE_PREFIX}r1"><result>pass</result></rule-result>'
                '</TestResult>',
                encoding='utf-8',
            )
            rc, _, err = run_cli(xccdf_to_evidence.main, self._base_args(twice, out_path))
            self.assertEqual(rc, 2)
            self.assertIn('more than once', err)
            self.assertFalse(out_path.exists())

            too_many = tmp_dir / 'too_many.xml'
            rules = ''.join(
                f'<rule-result idref="{RULE_PREFIX}r{i}"><result>pass</result></rule-result>'
                for i in range(5001)
            )
            too_many.write_text(
                '<?xml version="1.0"?>'
                '<TestResult xmlns="http://checklists.nist.gov/xccdf/1.2">'
                f'<profile idref="{PROFILE}"/>{rules}</TestResult>',
                encoding='utf-8',
            )
            rc, _, err = run_cli(xccdf_to_evidence.main, self._base_args(too_many, out_path))
            self.assertEqual(rc, 2)
            self.assertIn('5,000', err)
            self.assertFalse(out_path.exists())

            rc, _, _ = run_cli(
                xccdf_to_evidence.main,
                self._base_args(TESTDATA / 'results_root_testresult.xml', tmp_dir / 'other.json'),
            )
            self.assertEqual(rc, 2)


class CatalogGeneratorTests(unittest.TestCase):
    def test_benchmark_and_datastream_and_references(self):
        with tempfile.TemporaryDirectory() as tmp:
            refs_path = Path(tmp) / 'refs.json'
            rc1, out1, err1 = run_cli(
                gen_catalog.main,
                [
                    '--content', str(TESTDATA / 'content_benchmark.xml'),
                    '--profile', PROFILE,
                    '--check', 'cis-ubuntu-2404',
                    '--revision', '1',
                    '--references-out', str(refs_path),
                ],
            )
            self.assertEqual(rc1, 0, err1)
            self.assertIn('check: cis-ubuntu-2404', out1)
            self.assertNotIn('removed-by-profile', out1)
            self.assertNotIn('unlisted-rule', out1)
            self.assertIn('title: "Disable SSH Root Login"', out1)

            refs = json.loads(refs_path.read_text(encoding='utf-8'))
            self.assertEqual(len(refs), 3)
            for ref in refs:
                self.assertEqual(ref['status'], 'unverified')
                self.assertEqual(set(ref.keys()), {'control_id', 'href', 'reference', 'status'})

            rc2, out2, err2 = run_cli(
                gen_catalog.main,
                [
                    '--content', str(TESTDATA / 'content_datastream.xml'),
                    '--profile', PROFILE,
                    '--check', 'cis-ubuntu-2404',
                    '--revision', '1',
                ],
            )
            self.assertEqual(rc2, 0, err2)
            self.assertEqual(out1, out2)

    def test_catalog_ids_match_converter_ids(self):
        rc, yaml_out, err = run_cli(
            gen_catalog.main,
            [
                '--content', str(TESTDATA / 'content_benchmark.xml'),
                '--profile', PROFILE,
                '--check', 'cis-ubuntu-2404',
                '--revision', '1',
            ],
        )
        self.assertEqual(rc, 0, err)
        catalog_ids = re.findall(r'- \{id: ([a-z0-9-]+),', yaml_out)
        self.assertEqual(len(catalog_ids), 5)

        with tempfile.TemporaryDirectory() as tmp:
            results_xml = Path(tmp) / 'results.xml'
            out_json = Path(tmp) / 'web-01.json'
            rule_results = ''.join(
                f'<rule-result idref="{RULE_PREFIX}{cid.replace("-", "_")}"><result>pass</result></rule-result>'
                for cid in catalog_ids
            )
            results_xml.write_text(
                '<?xml version="1.0"?>'
                '<TestResult xmlns="http://checklists.nist.gov/xccdf/1.2">'
                f'<profile idref="{PROFILE}"/>{rule_results}</TestResult>',
                encoding='utf-8',
            )
            rc2, _, err2 = run_cli(
                xccdf_to_evidence.main,
                [
                    '--results', str(results_xml),
                    '--profile', PROFILE,
                    '--check', 'cis-ubuntu-2404',
                    '--revision', '1',
                    '--host', 'web-01',
                    '--distribution', 'Ubuntu',
                    '--version', '24.04',
                    '--out', str(out_json),
                ],
            )
            self.assertEqual(rc2, 0, err2)
            emitted_ids = [c['id'] for c in json.loads(out_json.read_text(encoding='utf-8'))['controls']]
            self.assertEqual(sorted(catalog_ids), emitted_ids)

    def test_title_utf8_truncation_and_refusals(self):
        long_title = 'A' * 119 + '\u00e9' * 5
        truncated = gen_catalog.truncate_utf8_bytes(long_title, 120)
        self.assertEqual(len(truncated.encode('utf-8')), 119)

        with tempfile.TemporaryDirectory() as tmp:
            tmp_dir = Path(tmp)
            rc, _, err = run_cli(
                gen_catalog.main,
                [
                    '--content', str(TESTDATA / 'content_benchmark.xml'),
                    '--profile', 'missing_profile',
                    '--check', 'cis-ubuntu-2404',
                    '--revision', '1',
                ],
            )
            self.assertEqual(rc, 2)
            self.assertIn('not found', err)

            missing_rule = tmp_dir / 'missing_rule.xml'
            missing_rule.write_text(
                '<?xml version="1.0"?>'
                '<Benchmark xmlns="http://checklists.nist.gov/xccdf/1.2">'
                f'<Profile id="{PROFILE}">'
                f'<select idref="{RULE_PREFIX}no_such_rule" selected="true"/>'
                '</Profile></Benchmark>',
                encoding='utf-8',
            )
            rc, _, err = run_cli(
                gen_catalog.main,
                [
                    '--content', str(missing_rule),
                    '--profile', PROFILE,
                    '--check', 'cis-ubuntu-2404',
                    '--revision', '1',
                ],
            )
            self.assertEqual(rc, 2)
            self.assertIn('no Rule definition', err)


if __name__ == '__main__':
    unittest.main()

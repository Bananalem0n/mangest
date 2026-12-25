import subprocess
import sys
import unittest
from pathlib import Path

from source_sizes import limit, warning


class SourceSizes(unittest.TestCase):
    def test_review_thresholds(self):
        for name, threshold in [
            ('internal/tasks/edit.go', 500), ('cmd/main.go', 500),
            ('web/src/app/Page.tsx', 400), ('web/src/api/types.ts', 400),
            ('web/src/app/useData.ts', 250), ('web/src/app/useData.tsx', 250),
            ('web/src/app/user.ts', 400), ('internal/tasks/edit_test.go', 800),
            ('web/src/app/useData.test.ts', 800), ('web/src/app/Page.test.tsx', 800),
        ]:
            with self.subTest(name=name):
                path = Path(name)
                self.assertEqual(limit(path), threshold)
                self.assertIsNone(warning(path, threshold))
                self.assertIn(name, warning(path, threshold + 1))

    def test_changed_files_mode(self):
        subprocess.run([sys.executable, '-B', 'scripts/source_sizes.py', '--base', 'HEAD'],
                       check=True, stdout=subprocess.PIPE)

    def test_not_source(self):
        for name in ('main.css', 'migration.sql', 'build.js'):
            self.assertIsNone(limit(Path(name)))


if __name__ == '__main__':
    unittest.main()

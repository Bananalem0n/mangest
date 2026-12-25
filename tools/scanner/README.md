# Scanner tools (experimental)

Nothing in mangest calls these yet.

## Tools

`xccdf_to_evidence.py` converts one plain OpenSCAP XCCDF results XML file
into a `mangest.control-evidence/1` JSON findings file:

    python3 tools/scanner/xccdf_to_evidence.py \
      --results R.xml --profile PROFILE_ID \
      --check CHECK --revision N --host NAME \
      --distribution Ubuntu --version 24.04 --out NAME.json \
      [--max-bytes 33554432] [--max-depth 64]

`gen_catalog.py` converts one profile of an XCCDF content file or SCAP data
stream into the `evidence` YAML block for a task file, and optionally writes
unverified framework references to JSON:

    python3 tools/scanner/gen_catalog.py \
      --content C.xml --profile PROFILE_ID \
      --check CHECK --revision N [--references-out REFS.json]

## Refusals

Both tools exit with code 2, print a plain message to stderr, and write no
output file on:

- missing, unreadable, directory, or symlinked input or output paths
- XML with `DOCTYPE`, entity declarations, or nesting deeper than the limit
- input larger than `--max-bytes`
- missing or mismatched profile, missing `<TestResult>`, or multiple results
- rule ids without `xccdf_org.ssgproject.content_rule_`, invalid characters,
  length over 63 bytes, or collisions after `_` to `-` mapping
- unrecognized XCCDF outcomes, duplicate rules, 0 controls, or > 5,000 controls

## Tests

    python3 -B tools/scanner/test_scanner_tools.py

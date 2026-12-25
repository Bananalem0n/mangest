"""Shared XML safety, id mapping, and atomic file helpers for scanner tools."""
import os
from pathlib import Path
import re
import stat
import xml.etree.ElementTree as ET
import xml.parsers.expat as expat

RULE_PREFIX = 'xccdf_org.ssgproject.content_rule_'
XCCDF_NS = 'http://checklists.nist.gov/xccdf/1.2'
DATASTREAM_NS = 'http://scap.nist.gov/schema/scap/source/1.2'
ID_RE = re.compile(r'^[a-z0-9][a-z0-9-]{0,62}\Z')
CHUNK_SIZE = 65536


class Refusal(Exception):
    """Plain-language refusal for invalid inputs or safety limit violations."""


def is_valid_id(value):
    return bool(ID_RE.fullmatch(value))


def control_id(rule_id):
    if not rule_id.startswith(RULE_PREFIX):
        raise Refusal(f'A scanner rule identifier could not be mapped safely. ({rule_id})')
    mapped = rule_id[len(RULE_PREFIX):].replace('_', '-')
    if not ID_RE.fullmatch(mapped):
        raise Refusal(f'A scanner rule identifier could not be mapped safely. ({rule_id})')
    return mapped


def local_name(tag, expected_ns=XCCDF_NS):
    prefix = '{' + expected_ns + '}'
    if tag.startswith(prefix):
        return tag[len(prefix):]
    return None


def _open_regular_nofollow(path, label):
    try:
        lst = os.lstat(path)
    except OSError as exc:
        raise Refusal(f'The {label} could not be opened.') from exc
    if stat.S_ISLNK(lst.st_mode) or not stat.S_ISREG(lst.st_mode):
        raise Refusal(f'The {label} could not be opened.')

    flags = os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0)
    fd = None
    try:
        fd = os.open(path, flags)
        fst = os.fstat(fd)
        if not stat.S_ISREG(fst.st_mode) or fst.st_dev != lst.st_dev or fst.st_ino != lst.st_ino:
            raise Refusal(f'The {label} could not be opened.')
        fh = os.fdopen(fd, 'rb')
        fd = None
        return fh
    except Refusal:
        if fd is not None:
            os.close(fd)
        raise
    except OSError as exc:
        if fd is not None:
            os.close(fd)
        raise Refusal(f'The {label} could not be opened.') from exc


def safe_events(path, max_bytes, max_depth, label='scanner results file'):
    """Stream (event, element) from XML after expat safety checks per 64 KiB chunk."""
    if max_bytes < 1 or max_depth < 1:
        raise Refusal(f'The {label} is not valid or exceeded safety limits.')

    depth = 0
    checker = expat.ParserCreate()
    checker.SetParamEntityParsing(expat.XML_PARAM_ENTITY_PARSING_NEVER)

    def forbid(*_args):
        raise Refusal(f'The {label} is not valid or exceeded safety limits.')

    def on_start(_name, _attrs):
        nonlocal depth
        depth += 1
        if depth > max_depth:
            raise Refusal(f'The {label} is not valid or exceeded safety limits.')

    def on_end(_name):
        nonlocal depth
        depth -= 1

    checker.StartDoctypeDeclHandler = forbid
    checker.EntityDeclHandler = forbid
    checker.UnparsedEntityDeclHandler = forbid
    checker.NotationDeclHandler = forbid
    checker.ExternalEntityRefHandler = forbid
    checker.StartElementHandler = on_start
    checker.EndElementHandler = on_end

    pull = ET.XMLPullParser(['start', 'end'])
    stack = []
    total_read = 0

    def drain():
        for event, elem in pull.read_events():
            if not isinstance(elem, ET.Element):
                continue
            if event == 'start':
                stack.append(elem)
                yield event, elem
            else:
                yield event, elem
                if stack:
                    stack.pop()
                elem.clear()
                if stack:
                    try:
                        stack[-1].remove(elem)
                    except ValueError:
                        pass

    with _open_regular_nofollow(path, label) as fh:
        try:
            while True:
                chunk = fh.read(CHUNK_SIZE)
                if not chunk:
                    break
                total_read += len(chunk)
                if total_read > max_bytes:
                    raise Refusal(f'The {label} is larger than the converter allows.')
                checker.Parse(chunk, False)
                pull.feed(chunk)
                yield from drain()
            checker.Parse(b'', True)
            pull.close()
            yield from drain()
        except (expat.ExpatError, ET.ParseError) as exc:
            raise Refusal(f'The {label} is not valid or exceeded safety limits.') from exc


def write_atomic(path, text):
    target = Path(path)
    try:
        st = os.lstat(target)
        if stat.S_ISLNK(st.st_mode):
            raise Refusal('The output path is a symlink and will not be overwritten.')
        if stat.S_ISDIR(st.st_mode):
            raise Refusal('The output path is a directory.')
    except FileNotFoundError:
        pass
    except Refusal:
        raise
    except OSError as exc:
        raise Refusal('The output path could not be checked.') from exc

    parent = target.parent if str(target.parent) else Path('.')
    tmp_path = None
    try:
        fd = os.open(
            str(parent / f'.tmp-{os.getpid()}-{target.name}'),
            os.O_WRONLY | os.O_CREAT | os.O_EXCL,
            0o600,
        )
        tmp_path = str(parent / f'.tmp-{os.getpid()}-{target.name}')
        with os.fdopen(fd, 'w', encoding='utf-8') as fh:
            fh.write(text)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp_path, 0o600)
        os.replace(tmp_path, str(target))
        tmp_path = None
    except OSError as exc:
        raise Refusal('The output file could not be written.') from exc
    finally:
        if tmp_path is not None:
            try:
                os.unlink(tmp_path)
            except OSError:
                pass

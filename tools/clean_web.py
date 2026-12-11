# Copyright (C) 2026 Plypad LLC
# SPDX-License-Identifier: AGPL-3.0-only
# Powered by Plypad (plypad.com). Additional terms under AGPL section 7: see NOTICE.

"""Strip HTML, CSS and JavaScript comments from the page before it is embedded.

    python clean_web.py <in.html> <out.html>

Only comments are removed; nothing is renamed or reformatted. Running it twice gives the same result.
"""
import re
import sys

# after these, a "/" starts a regular expression rather than a division
_REGEX_AFTER_CHARS = set('(,=:[!&|?{};+-*%<>~^')
_REGEX_AFTER_WORDS = {'return', 'typeof', 'case', 'in', 'of', 'do', 'else', 'void', 'delete', 'throw', 'new', 'await', 'yield'}


def strip_js(src: str) -> str:
    out = []
    i, n = 0, len(src)

    def last_significant() -> str:
        for chunk in reversed(out):
            s = chunk.rstrip()
            if s:
                return s
        return ''

    def regex_allowed() -> bool:
        s = last_significant()
        if not s:
            return True
        if s[-1] in _REGEX_AFTER_CHARS:
            return True
        m = re.search(r'[A-Za-z_$][\w$]*$', s)
        return bool(m and m.group(0) in _REGEX_AFTER_WORDS)

    def read_string(q: str, start: int) -> int:
        j = start + 1
        while j < n:
            c = src[j]
            if c == '\\':
                j += 2
                continue
            if c == q or c == '\n':
                return j + 1
            j += 1
        return n

    def read_template(start: int) -> int:
        out.append('`')
        j = start + 1
        seg = j
        while j < n:
            c = src[j]
            if c == '\\':
                j += 2
                continue
            if c == '`':
                out.append(src[seg:j + 1])
                return j + 1
            if c == '$' and j + 1 < n and src[j + 1] == '{':
                out.append(src[seg:j + 2])
                j = walk(j + 2, True)
                out.append('}')
                seg = j
                continue
            j += 1
        out.append(src[seg:])
        return n

    def walk(start: int, until_brace: bool) -> int:
        j = start
        depth = 0
        seg = j

        def flush(upto: int) -> None:
            if upto > seg:
                out.append(src[seg:upto])

        while j < n:
            c = src[j]
            nxt = src[j + 1] if j + 1 < n else ''
            if c == '/' and nxt == '/':                       # line comment
                flush(j)
                while j < n and src[j] != '\n':
                    j += 1
                seg = j
                continue
            if c == '/' and nxt == '*':                       # block comment
                flush(j)
                end = src.find('*/', j + 2)
                j = n if end < 0 else end + 2
                seg = j
                continue
            if c in '"\'':
                j = read_string(c, j)
                continue
            if c == '`':
                flush(j)
                j = read_template(j)
                seg = j
                continue
            if c == '/':
                flush(j)
                seg = j
                if regex_allowed():                           # regular expression literal
                    k = j + 1
                    in_class = False
                    while k < n:
                        d = src[k]
                        if d == '\\':
                            k += 2
                            continue
                        if d == '\n':
                            break
                        if d == '[':
                            in_class = True
                        elif d == ']':
                            in_class = False
                        elif d == '/' and not in_class:
                            k += 1
                            break
                        k += 1
                    while k < n and src[k].isalpha():
                        k += 1
                    j = k
                    continue
                j += 1
                continue
            if until_brace:
                if c == '{':
                    depth += 1
                elif c == '}':
                    if depth == 0:
                        flush(j)
                        return j + 1
                    depth -= 1
            j += 1
        flush(n)
        return n

    walk(0, False)
    return ''.join(out)


def strip_css(src: str) -> str:
    return re.sub(r'/\*.*?\*/', '', src, flags=re.S)


def tidy(text: str) -> str:
    """Drops the lines a removed comment left empty, and trailing spaces."""
    lines = [ln.rstrip() for ln in text.split('\n')]
    out, blank = [], 0
    for ln in lines:
        if ln == '':
            blank += 1
            if blank > 1:
                continue
        else:
            blank = 0
        out.append(ln)
    return '\n'.join(out)


def clean_html(src: str) -> str:
    parts = re.split(r'(<script\b[^>]*>.*?</script>|<style\b[^>]*>.*?</style>)', src, flags=re.S | re.I)
    out = []
    for part in parts:
        m = re.match(r'(<script\b[^>]*>)(.*?)(</script>)$', part, flags=re.S | re.I)
        if m:
            out.append(m.group(1) + (strip_js(m.group(2)) if 'src=' not in m.group(1).lower() else m.group(2)) + m.group(3))
            continue
        m = re.match(r'(<style\b[^>]*>)(.*?)(</style>)$', part, flags=re.S | re.I)
        if m:
            out.append(m.group(1) + strip_css(m.group(2)) + m.group(3))
            continue
        out.append(re.sub(r'<!--.*?-->', '', part, flags=re.S))
    return tidy(''.join(out))


if __name__ == '__main__':
    src_path, dst_path = sys.argv[1], sys.argv[2]
    with open(src_path, encoding='utf-8') as f:
        cleaned = clean_html(f.read())
    with open(dst_path, 'w', encoding='utf-8', newline='\n') as f:
        f.write(cleaned)
    print(f'cleaned: {dst_path} ({len(cleaned.encode("utf-8")):,} bytes)')

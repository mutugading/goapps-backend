#!/usr/bin/env python3
# [T084b] Cek keseimbangan kurung di skrip SQL (fake_sqlplus tidak mem-parse SQL). Mengabaikan komentar '--' dan '/* */',
# literal '..' (dengan '' di dalamnya) dan q'X..X' (X = ~ ! # | atau pasangan [ { < ( ). Saldo per pernyataan tidak dicek,
# hanya per berkas + tidak pernah negatif. Exit 1 bila ada berkas tak seimbang.
import sys

PAIRS = {'[': ']', '{': '}', '<': '>', '(': ')'}


def balance(text):
    depth, i, n, line = 0, 0, len(text), 1
    while i < n:
        c = text[i]
        if c == '\n':
            line += 1
        if text.startswith('--', i):
            j = text.find('\n', i)
            i = n if j < 0 else j
            continue
        if text.startswith('/*', i):
            j = text.find('*/', i + 2)
            line += text.count('\n', i, j)
            i = n if j < 0 else j + 2
            continue
        if c in 'qQ' and text[i + 1:i + 2] == "'" and (i == 0 or not (text[i - 1].isalnum() or text[i - 1] == '_')):
            close = PAIRS.get(text[i + 2], text[i + 2]) + "'"
            j = text.find(close, i + 3)
            if j < 0:
                return 'q-literal tidak ditutup di baris %d' % line
            line += text.count('\n', i, j)
            i = j + 2
            continue
        if c == "'":
            j = i + 1
            while True:
                j = text.find("'", j)
                if j < 0:
                    return 'literal tidak ditutup di baris %d' % line
                if text[j + 1:j + 2] == "'":
                    j += 2
                    continue
                break
            line += text.count('\n', i, j)
            i = j + 1
            continue
        if c == '(':
            depth += 1
        elif c == ')':
            depth -= 1
            if depth < 0:
                return 'kurung tutup berlebih di baris %d' % line
        i += 1
    return None if depth == 0 else 'saldo kurung %+d di akhir berkas' % depth


bad = 0
for path in sys.argv[1:]:
    with open(path, encoding='utf-8') as f:
        err = balance(f.read())
    if err:
        print('%s: %s' % (path, err))
        bad = 1
sys.exit(bad)

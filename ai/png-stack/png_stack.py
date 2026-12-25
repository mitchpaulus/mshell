#!/usr/bin/env python3
"""Stack two PNGs vertically, standard library only: png_stack.py top.png bottom.png out.png

The reference the mshell script is measured against.
Pixels are never decoded: the filtered scanlines of the bottom image are
appended to those of the top image, and only the first row of the bottom
image is rewritten, because its filter assumed a row of zeros above it.
"""
import struct, sys, zlib

SIG = b'\x89PNG\r\n\x1a\n'
CHANNELS = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}

def read(path):
    d = open(path, 'rb').read()
    assert d[:8] == SIG, f'{path}: not a PNG'
    pos, chunks = 8, {}
    while pos < len(d):
        n, typ = struct.unpack('>I4s', d[pos:pos + 8])
        chunks[typ] = chunks.get(typ, b'') + d[pos + 8:pos + 8 + n]
        pos += 12 + n
    return chunks

def chunk(typ, body):
    return struct.pack('>I', len(body)) + typ + body + struct.pack('>I', zlib.crc32(typ + body))

top, bot = read(sys.argv[1]), read(sys.argv[2])
w, h1, fmt = struct.unpack('>II5s', top[b'IHDR'])
w2, h2, fmt2 = struct.unpack('>II5s', bot[b'IHDR'])
same = [(w, fmt, top.get(b'PLTE'), top.get(b'tRNS')), (w2, fmt2, bot.get(b'PLTE'), bot.get(b'tRNS'))]
assert same[0] == same[1], 'images differ in width, pixel format or palette'
assert fmt[4] == 0, 'interlaced PNGs are not supported'

a, b = zlib.decompress(top[b'IDAT']), zlib.decompress(bot[b'IDAT'])
bits = CHANNELS[fmt[1]] * fmt[0]          # bits per pixel
bpp, stride = max(1, bits // 8), 1 + (w * bits + 7) // 8
row = bytearray(b[1:stride])
if b[0] == 3:                             # Average over a zero row: undo it
    for i in range(bpp, len(row)):
        row[i] = (row[i] + row[i - bpp] // 2) & 255
first = bytes([[0, 1, 0, 0, 1][b[0]]]) + row   # Up -> None, Paeth -> Sub

out = SIG + chunk(b'IHDR', struct.pack('>II5s', w, h1 + h2, fmt))
for typ in (b'PLTE', b'tRNS'):
    if typ in top:
        out += chunk(typ, top[typ])
out += chunk(b'IDAT', zlib.compress(a + first + b[stride:])) + chunk(b'IEND', b'')
open(sys.argv[3], 'wb').write(out)

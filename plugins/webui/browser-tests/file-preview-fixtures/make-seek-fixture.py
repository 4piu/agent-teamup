#!/usr/bin/env python3
"""Pad an interleaved fast-start MP4 between chunks, then gzip the result."""
import gzip
import struct
import sys
from pathlib import Path


def boxes(data, start, end):
    while start < end:
        size, kind = struct.unpack_from(">I4s", data, start)
        if size < 8 or start + size > end:
            raise ValueError(f"Invalid MP4 box {kind!r} at {start}")
        yield start, size, kind
        start += size


def chunk_entries(data, start, end):
    for offset, size, kind in boxes(data, start, end):
        if kind in (b"moov", b"trak", b"mdia", b"minf", b"stbl"):
            yield from chunk_entries(data, offset + 8, offset + size)
        elif kind == b"stco":
            count = struct.unpack_from(">I", data, offset + 12)[0]
            yield from range(offset + 16, offset + 16 + 4 * count, 4)


original, output = map(Path, sys.argv[1:])
data = bytearray(original.read_bytes())
mdat, media_size, _ = next(box for box in boxes(data, 0, len(data)) if box[2] == b"mdat")
entries = [(position, struct.unpack_from(">I", data, position)[0])
           for position in chunk_entries(data, 0, len(data))]
assert entries and all(position < mdat and mdat < offset < mdat + media_size for position, offset in entries)
# Create an unreferenced gap before the later chunks. The compact test video
# still decodes normally but the seek cannot use bytes acquired during startup.
boundary = min(offset for _, offset in entries if offset >= mdat + media_size // 4)
padding = 8 * 1024 * 1024
for position, offset in entries:
    if offset >= boundary:
        struct.pack_into(">I", data, position, offset + padding)
struct.pack_into(">I", data, mdat, media_size + padding)
data[boundary:boundary] = bytes(padding)
output.write_bytes(gzip.compress(data, mtime=0))

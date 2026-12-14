import {expect, it, vi} from "vitest";
import {previewByteLimit, readTextPreview} from "./file-preview-text";
import {highlightFile} from "./file-highlight";

function fileStream(...chunks: Uint8Array[]) {
  const cancel = vi.fn();
  const stream = new ReadableStream<Uint8Array>({pull(controller) {
    const next = chunks.shift();
    if (next) controller.enqueue(next);
    else controller.close();
  }, cancel}, {highWaterMark: 0});
  return {stream, cancel};
}

it("keeps exactly the first MiB, dropping a cut UTF-8 character and cancelling the read", async () => {
  const first = new Uint8Array(previewByteLimit - 1).fill(65);
  const {stream, cancel} = fileStream(first, new Uint8Array([0xe2, 0x82, 0xac, 0x41]));
  const result = await readTextPreview(stream, previewByteLimit + 3);
  expect(result).toEqual({text: "A".repeat(previewByteLimit - 1), byteLength: previewByteLimit, truncated: true});
  expect(cancel).toHaveBeenCalledOnce();
});

it("replaces malformed UTF-8 at the real end and preserves whitespace", async () => {
  const {stream} = fileStream(new Uint8Array([0x20, 0x0a, 0xc2, 0xa0, 0xe2]));
  expect(await readTextPreview(stream, 5)).toEqual({text: " \n\u00a0\ufffd", byteLength: 5, truncated: false});
});

it("checks for NUL only within the first eight KiB across chunks", async () => {
  const prefix = new Uint8Array(8191).fill(65);
  const {stream, cancel} = fileStream(prefix, new Uint8Array([0x00, 0x41]));
  expect(await readTextPreview(stream, 8193)).toEqual({notText: true});
  expect(cancel).toHaveBeenCalledOnce();
  const outside = fileStream(prefix, new Uint8Array([0x41, 0x00]));
  expect(await readTextPreview(outside.stream, 8193)).toEqual({text: "A".repeat(8192) + "\0", byteLength: 8193, truncated: false});
});

it("cancels a pending draft stream when its viewer closes", async () => {
  const cancel = vi.fn();
  const stream = new ReadableStream<Uint8Array>({cancel});
  const abort = new AbortController();
  const pending = readTextPreview(stream, 12, abort.signal);
  abort.abort();
  await pending;
  expect(cancel).toHaveBeenCalledOnce();
  expect(stream.locked).toBe(false);
});

it("highlights source and escapes text that looks like HTML", () => {
  const result = highlightFile('package main\nvar s = "<img src=x>"', "go");
  expect(result).toContain('class="hljs-keyword">package');
  expect(result).toContain("&lt;img src=x&gt;");
  expect(result).not.toContain("<img");
});

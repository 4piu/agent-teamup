export const previewByteLimit = 1024 * 1024;
export const highlightByteLimit = 256 * 1024;
const textProbeSize = 8 * 1024;

export type TextPreview = {text: string; byteLength: number; truncated: boolean} | {notText: true};

export async function readTextPreview(stream: ReadableStream<Uint8Array>, size: number, signal?: AbortSignal): Promise<TextPreview> {
  const reader = stream.getReader();
  const cancel = () => { void reader.cancel().catch(() => undefined); };
  signal?.addEventListener("abort", cancel, {once: true});
  const decoder = new TextDecoder("utf-8", {ignoreBOM: true});
  const parts: string[] = [];
  let byteLength = 0;
  let ended = false;
  try {
    signal?.throwIfAborted();
    while (byteLength < previewByteLimit) {
      const {value, done} = await reader.read();
      if (done) { ended = true; break; }
      const chunk = value.subarray(0, previewByteLimit - byteLength);
      if (byteLength < textProbeSize && chunk.subarray(0, textProbeSize - byteLength).includes(0)) {
        return {notText: true};
      }
      parts.push(decoder.decode(chunk, {stream: true}));
      byteLength += chunk.byteLength;
    }
    const truncated = size > byteLength && byteLength === previewByteLimit;
    if (!truncated) parts.push(decoder.decode());
    return {text: parts.join(""), byteLength, truncated};
  } finally {
    signal?.removeEventListener("abort", cancel);
    if (!ended) cancel();
    reader.releaseLock();
  }
}

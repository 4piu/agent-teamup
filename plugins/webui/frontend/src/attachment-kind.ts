type AttachmentName = {media_type: string; file_name: string};
export type AttachmentKind = "image" | "pdf" | "markdown" | "audio" | "video" | "text" | "download";
export type PreviewKind = Exclude<AttachmentKind, "image" | "pdf" | "download">;

const languages: Record<string, string> = {
  go: "go", ts: "typescript", tsx: "typescript", mts: "typescript", cts: "typescript",
  js: "javascript", jsx: "javascript", mjs: "javascript", cjs: "javascript",
  py: "python", rb: "ruby", rs: "rust", java: "java", kt: "kotlin", swift: "swift",
  c: "c", h: "c", cc: "cpp", cpp: "cpp", hpp: "cpp", cs: "csharp", php: "php",
  sh: "bash", bash: "bash", zsh: "bash", ps1: "powershell", sql: "sql",
  json: "json", jsonl: "json", ndjson: "json", yaml: "yaml", yml: "yaml",
  toml: "ini", ini: "ini", cfg: "ini", conf: "ini", xml: "xml", css: "css", scss: "scss",
  diff: "diff", patch: "diff", md: "markdown", markdown: "markdown", lua: "lua", r: "r",
};

export function attachmentLanguage(name: string): string | undefined {
  const lower = name.toLowerCase();
  if (lower === "dockerfile" || lower === "makefile") return lower;
  const extension = /\.([^.]+)$/.exec(lower)?.[1];
  return extension && Object.hasOwn(languages, extension) ? languages[extension] : undefined;
}

const kinds: ReadonlyArray<[AttachmentKind, readonly string[], RegExp?]> = [
  ["download", ["text/html", "application/xhtml+xml", "image/svg+xml"], /\.(html?|xhtml|svg)$/i],
  ["image", ["image/png", "image/jpeg", "image/gif", "image/webp"]],
  ["text", ["text/plain"], /\.(txt|log)$/i],
  ["pdf", ["application/pdf"], /\.pdf$/i],
  ["markdown", ["text/markdown", "text/x-markdown"], /\.(md|markdown)$/i],
  ["audio", ["audio/mpeg", "audio/mp4", "audio/x-m4a", "audio/aac", "audio/wav", "audio/x-wav", "audio/ogg", "audio/webm", "audio/flac"],
    /\.(mp3|m4a|aac|wav|ogg|oga|opus|flac)$/i],
  ["video", ["video/mp4", "video/webm", "video/quicktime", "video/ogg"], /\.(mp4|m4v|webm|mov|ogv)$/i],
  ["text", ["application/json", "application/x-ndjson", "application/yaml", "application/x-yaml", "application/toml",
    "application/xml", "application/javascript", "application/typescript", "application/x-sh", "application/sql"],
    /\.(csv|tsv|env)$/i],
];

export function attachmentKind({media_type, file_name}: AttachmentName): AttachmentKind {
  const media = media_type.split(";", 1)[0].trim().toLowerCase();
  for (const [kind, types, ending] of kinds) {
    if (types.includes(media) || ending?.test(file_name)) return kind;
  }
  return media.startsWith("text/") || attachmentLanguage(file_name) ? "text" : "download";
}

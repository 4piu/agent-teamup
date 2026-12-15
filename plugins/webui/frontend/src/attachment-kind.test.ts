import {expect, it} from "vitest";
import {attachmentKind, attachmentLanguage} from "./attachment-kind";

it.each([
  ["IMAGE/PNG; v=1", "photo.pdf", "image"],
  ["image/png", "drawing.SVG", "download"],
  ["text/plain", "index.HTML", "download"],
  ["application/xhtml+xml", "main.go", "download"],
  ["application/pdf", "report.md", "pdf"],
  ["text/plain", "report.pdf", "text"],
  ["application/pdf", "report.txt", "text"],
  ["application/octet-stream", "report.PDF", "pdf"],
  ["text/markdown", "note.txt", "text"],
  ["text/markdown", "note.ts", "markdown"],
  ["text/plain", "note.md", "text"],
  ["application/octet-stream", "note.markdown", "markdown"],
  ["audio/webm", "recording.webm", "audio"],
  ["application/octet-stream", "recording.OPUS", "audio"],
  ["video/quicktime", "recording", "video"],
  ["application/octet-stream", "recording.webm", "video"],
  ["application/x-ndjson; charset=utf-8", "records", "text"],
  ["text/x-custom", "records", "text"],
  ["application/octet-stream", "Dockerfile", "text"],
  ["application/octet-stream", ".env", "text"],
  ["application/octet-stream", "photo.jpeg", "download"],
  ["application/octet-stream", "other.zip", "download"],
] as const)("classifies %s / %s as %s", (media_type, file_name, kind) => {
  expect(attachmentKind({media_type, file_name})).toBe(kind);
});

it.each([
  ["go", "go"], ["ts tsx mts cts", "typescript"], ["js jsx mjs cjs", "javascript"], ["py", "python"],
  ["rb", "ruby"], ["rs", "rust"], ["java", "java"], ["kt", "kotlin"], ["swift", "swift"],
  ["c h", "c"], ["cc cpp hpp", "cpp"], ["cs", "csharp"], ["php", "php"], ["sh bash zsh", "bash"],
  ["ps1", "powershell"], ["sql", "sql"], ["json jsonl ndjson", "json"], ["yaml yml", "yaml"],
  ["toml ini cfg conf", "ini"], ["xml", "xml"], ["css", "css"], ["scss", "scss"], ["diff patch", "diff"],
  ["md markdown", "markdown"], ["lua", "lua"], ["r", "r"],
])("uses %s for the prescribed language", (extensions, language) => {
  for (const extension of extensions.split(" ")) {
    const name = "file." + extension.toUpperCase();
    expect(attachmentLanguage(name)).toBe(language);
    expect(attachmentKind({file_name: name, media_type: "application/octet-stream"})).toBe(language === "markdown" ? "markdown" : "text");
  }
});

it("recognizes exact build-file names and leaves other text plain", () => {
  expect(attachmentLanguage("DOCKERFILE")).toBe("dockerfile");
  expect(attachmentLanguage("Makefile")).toBe("makefile");
  expect(attachmentLanguage("custom.Makefile")).toBeUndefined();
  expect(attachmentLanguage("note.log")).toBeUndefined();
});

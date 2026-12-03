export const batchMessageIDs = (url: URL) =>
  url.pathname.endsWith("/api/v1/messages:batch-get")
    ? (url.searchParams.get("message_ids") ?? "").split(",").filter(Boolean)
    : [];

export const batchReadsMessage = (url: URL, id: string) => batchMessageIDs(url).includes(id);

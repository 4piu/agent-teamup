import {memo} from "react";
import {useMarkdownCopy} from "./markdown-copy";

/**
 * The rendered markdown, isolated so a fold or focus change never rewrites the
 * HTML: rewriting it would replace the nodes and drop focus from a link in it.
 */
export const RenderedHTML = memo(function RenderedHTML({html}: {html: string}) {
  const copyCode = useMarkdownCopy(html, "message.codeCopied", "message.codeCopyFailed");
  return <div className="markdown-body" onClick={copyCode} dangerouslySetInnerHTML={{__html: html}} />;
});

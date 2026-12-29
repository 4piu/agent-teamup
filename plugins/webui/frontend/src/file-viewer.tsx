import {useEffect, useMemo, useRef, useState, type RefObject} from "react";
import {attachmentLanguage, type PreviewKind} from "./attachment-kind";
import {attachmentBytes} from "./bytes";
import {useCopyFailureTooltip, useCopyFeedback} from "./copy-feedback";
import {highlightFile} from "./file-highlight";
import {highlightByteLimit, previewByteLimit, readTextPreview, type TextPreview} from "./file-preview-text";
import {IconButton} from "./icons";
import {i18n, useT} from "./i18n";
import {renderMarkdown} from "./markdown";
import {useClosing} from "./presence";
import {RenderedHTML} from "./rendered-markdown";
import {Button} from "./ui";
import {FileDownload, ViewerFrame} from "./viewer-frame";

type Status = "viewer.loading" | "viewer.unavailable" | "viewer.notText" | "viewer.cantPlay";
type Preview = {status: Status} | ({status: "ready"} & Extract<TextPreview, {text: string}>);

export function FileViewer({name, kind, url, size, file, close, returnTo}: {
  name: string; kind: PreviewKind; url: string; size: number; file?: File;
  close: () => void; returnTo?: RefObject<HTMLElement | null>;
}) {
  const t = useT();
  const closing = useClosing();
  const markdown = kind === "markdown";
  const textFile = markdown || kind === "text";
  const [source, setSource] = useState(false);
  const formatted = markdown && !source;
  const [preview, setPreview] = useState<Preview>();
  const [mediaError, setMediaError] = useState<Status>();
  const [highlighted, setHighlighted] = useState<{__html: string}>();
  const {outcome, copy} = useCopyFeedback(closing || url);
  const copied = outcome === "copied";
  const copyStatus = outcome ? t(copied ? "viewer.copied" : "message.codeCopyFailed") : "";
  const copyButton = useCopyFailureTooltip(outcome === "failed" ? copyStatus : "");
  const mediaProbe = useRef<AbortController>(undefined);
  const language = markdown ? "markdown" : attachmentLanguage(name);

  useEffect(() => {
    if (!textFile || closing) return;
    const abort = new AbortController();
    const loadingTimer = setTimeout(() => setPreview(current => current ?? {status: "viewer.loading"}), 300);
    async function read() {
      try {
        const response = file ? undefined : await fetch(url, {signal: abort.signal});
        if (response && !response.ok) {
          void response.body?.cancel().catch(() => undefined);
          throw new Error("Attachment read failed");
        }
        const stream = file ? file.stream() : response?.body;
        if (!stream) throw new Error("Missing attachment body");
        const result = await readTextPreview(stream, size, abort.signal);
        if (abort.signal.aborted) return;
        setPreview("notText" in result ? {status: "viewer.notText"} : {status: "ready", ...result});
      } catch {
        if (!abort.signal.aborted) setPreview({status: "viewer.unavailable"});
      } finally {
        clearTimeout(loadingTimer);
      }
    }
    void read();
    return () => { clearTimeout(loadingTimer); abort.abort(); };
  }, [closing, file, size, textFile, url]);

  const shown = preview?.status === "ready" ? preview : undefined;
  useEffect(() => {
    if (!shown || !language || shown.byteLength > highlightByteLimit || formatted || closing) return;
    const timer = setTimeout(() => setHighlighted({__html: highlightFile(shown.text, language)}), 0);
    return () => clearTimeout(timer);
  }, [closing, formatted, language, shown]);

  const markup = useMemo(() => formatted && shown ? renderMarkdown(shown.text) : undefined, [formatted, shown, i18n.language]);
  useEffect(() => () => mediaProbe.current?.abort(), [closing]);
  function mediaFailed(event: React.SyntheticEvent<HTMLMediaElement>) {
    if (closing || mediaProbe.current || mediaError) return;
    if (file) {
      setMediaError("viewer.cantPlay");
      return;
    }
    if (event.currentTarget.error?.code === 2) {
      setMediaError("viewer.unavailable");
      return;
    }
    // Native media errors can report the same code for corrupt bytes and a missing file.
    const abort = new AbortController();
    mediaProbe.current = abort;
    void fetch(url, {signal: abort.signal}).then(response => {
      void response.body?.cancel().catch(() => undefined);
      if (!abort.signal.aborted) setMediaError(response.ok ? "viewer.cantPlay" : "viewer.unavailable");
    }, () => {
      if (!abort.signal.aborted) setMediaError("viewer.unavailable");
    });
  }

  const status = textFile ? preview?.status === "ready" ? undefined : preview?.status : mediaError;
  const panel = textFile || status !== undefined;
  return <ViewerFrame name={name} kind="file" close={close} returnTo={returnTo} toolbar={<>
    {markdown && <div className="file-viewer-switch" role="group" aria-label={t("viewer.markdownView")}>
      <Button variant="outline" aria-pressed={!source} onClick={() => setSource(false)}>{t("viewer.formatted")}</Button>
      <Button variant="outline" aria-pressed={source} onClick={() => setSource(true)}>{t("viewer.source")}</Button>
    </div>}
    {textFile && <IconButton buttonRef={copyButton} icon={copied ? "check" : "copy"} label={t("viewer.copy")} tooltip={copied ? copyStatus : undefined}
      disabled={!shown} onClick={() => { if (shown) copy(shown.text); }}/>}
    <FileDownload name={name} url={url}/>
    <IconButton icon="close" label={t("viewer.close")} data-autofocus onClick={close}/>
    {textFile && <span className="visually-hidden" role="status">{copyStatus}</span>}
  </>}>
    <div className="file-viewer-backdrop" aria-hidden="true" onClick={close}/>
    <div className="file-viewer-body" data-media={!panel || undefined}>
      {panel ? <div className="file-viewer-panel" data-formatted={formatted || undefined}>
        {status !== undefined && <div className="file-viewer-state">
          <span role={status === "viewer.loading" ? "status" : "alert"}>{t(status)}</span>
          <FileDownload name={name} url={url} labelled/>
        </div>}
        {shown && <div className={formatted ? "file-viewer-scroll markdown" : "file-viewer-scroll"} tabIndex={0} role="group" aria-label={name}>
          {formatted && markup !== undefined ? <RenderedHTML html={markup}/>
            : <pre dir="ltr">{highlighted === undefined ? <code>{shown.text}</code> : <code dangerouslySetInnerHTML={highlighted}/>}</pre>}
        </div>}
        {shown?.truncated && <p className="file-viewer-note">{t("viewer.truncated", {shown: attachmentBytes(previewByteLimit), size: attachmentBytes(size)})}</p>}
      </div> : !closing && (kind === "audio"
        ? <div className="file-viewer-audio"><bdi dir="auto">{name}</bdi><audio aria-label={name} src={url} controls preload="metadata" onError={mediaFailed}/></div>
        : <video className="file-viewer-video" aria-label={name} src={url} controls playsInline preload="metadata" onError={mediaFailed}/>)}
    </div>
  </ViewerFrame>;
}

import {useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent} from "react";
import {composerKeyText, useComposerKeyboard} from "./composer-keys";
import {useCopyFailureTooltip, useCopyFeedback} from "./copy-feedback";
import {failureShown} from "./failure";
import {useT} from "./i18n";
import {Icon} from "./icons";
import {sendKeyAction, useSendKey} from "./preferences";
import {newRequestKey} from "./request-key";
import type {RoomController} from "./state";
import {localAnswer, TransportResponseLostError} from "./transport";
import type {Member, WorkerAppCommand, WorkerConversationSend} from "./types";
import {Button, IconButton, Textarea} from "./ui";
import {adapterName} from "./worker-ui";
import {say, type Text} from "./words";

type CommandList = {state: "loading" | "failed"} | {state: "ready"; items: WorkerAppCommand[]};
type Submission = {text: string; key: string};
type Result = {kind: "reply"; text: string} | {kind: "refused"; text: Text} | {kind: "uncertain"; request: Submission};

const slashPrefix = /^\/([^\s]*)$/u;

export function WorkerConversationInput({member, controller, enabled, onSent}: {
  member: Member;
  controller: RoomController;
  enabled: boolean;
  onSent: (outcome: WorkerConversationSend["outcome"]) => void;
}) {
  const t = useT();
  const {choice} = useSendKey();
  const {apple, touchOnly} = useComposerKeyboard();
  const [narrow, setNarrow] = useState(() => window.matchMedia?.("(max-width: 640px)").matches ?? false);
  useEffect(() => {
    const query = window.matchMedia?.("(max-width: 640px)");
    if (!query) return;
    const update = () => setNarrow(query.matches);
    update();
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  const keys = composerKeyText(choice, apple, touchOnly);
  const hint = !narrow && keys.hint;
  const id = useId();
  const box = useRef<HTMLTextAreaElement>(null);
  const [draft, setDraft] = useState("");
  const [open, setOpen] = useState(false);
  const [commands, setCommands] = useState<CommandList>();
  const loading = useRef<AbortController | undefined>(undefined);
  const [active, setActive] = useState(0);
  const [sending, setSending] = useState(false);
  const inFlight = useRef(false);
  const restoreFocus = useRef(false);
  const [result, setResult] = useState<Result>();

  useEffect(() => () => loading.current?.abort(), []);
  useLayoutEffect(() => {
    if (!sending && enabled && restoreFocus.current) {
      if (document.activeElement === document.body) box.current?.focus({preventScroll: true});
      restoreFocus.current = false;
    }
  }, [sending, enabled]);

  const prefix = slashPrefix.exec(draft)?.[1];
  const uncertain = result?.kind === "uncertain";
  const showSuggestions = enabled && !sending && !uncertain && open && prefix !== undefined && commands !== undefined;
  const matches = showSuggestions && commands?.state === "ready"
    ? commands.items.filter(command => command.name.toLowerCase().startsWith(prefix.toLowerCase()))
    : [];
  const selected = matches[active];
  const optionID = (index: number) => `${id}-command-${index}`;
  useEffect(() => {
    if (selected) document.getElementById(optionID(active))?.scrollIntoView?.({block: "nearest"});
  }, [selected, active, id]);

  const change = (value: string) => {
    setDraft(value);
    setActive(0);
    if (!slashPrefix.test(value)) {
      setOpen(false);
      return;
    }
    setOpen(true);
    if (loading.current || commands?.state === "ready" || commands?.state === "failed" && value !== "/") return;
    const request = new AbortController();
    loading.current = request;
    setCommands({state: "loading"});
    void controller.workerAppCommands(member.id, request.signal).then(
      items => {if (!request.signal.aborted) setCommands({state: "ready", items});},
      () => {if (!request.signal.aborted) setCommands({state: "failed"});},
    ).finally(() => {if (loading.current === request) loading.current = undefined;});
  };

  const choose = (command: WorkerAppCommand) => {
    setDraft(`/${command.name} `);
    setOpen(false);
    box.current?.focus({preventScroll: true});
  };

  const submit = async (request: Submission) => {
    if (!enabled || inFlight.current) return;
    inFlight.current = true;
    restoreFocus.current = Boolean(box.current?.closest("form")?.contains(document.activeElement));
    setSending(true);
    setOpen(false);
    setResult(undefined);
    try {
      const answer = await controller.sendWorkerConversation(member.id, request.text, request.key);
      setDraft("");
      onSent(answer.outcome);
      if (answer.outcome === "done" && answer.reply !== null) setResult({kind: "reply", text: answer.reply});
    } catch (error) {
      const answer = localAnswer(error);
      const body = answer?.document as {error?: {message?: string}} | undefined;
      if (answer?.status === 504 || !answer && error instanceof TransportResponseLostError) {
        setResult({kind: "uncertain", request});
      } else setResult({kind: "refused", text: body?.error?.message || failureShown(error)});
    } finally {
      inFlight.current = false;
      setSending(false);
    }
  };
  const canSend = enabled && !sending && draft !== "" && !uncertain;
  const send = () => {
    if (canSend) void submit({text: draft, key: newRequestKey()});
  };

  const keyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (showSuggestions && event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      setOpen(false);
    } else if (selected && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
      event.preventDefault();
      setActive((active + (event.key === "ArrowDown" ? 1 : matches.length - 1)) % matches.length);
    } else if (selected && (event.key === "Tab" || event.key === "Enter") && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey) {
      event.preventDefault();
      choose(selected);
    } else if (sendKeyAction(event, choice) === "send") {
      event.preventDefault();
      send();
    }
  };

  const dismiss = () => {
    setResult(undefined);
    if (enabled) box.current?.focus({preventScroll: true});
  };
  return <form className="worker-input" onSubmit={event => {event.preventDefault(); send();}}>
    {result?.kind === "reply" && <ReplyStrip text={result.text} dismiss={dismiss}/>}
    {result && result.kind !== "reply" && <div className="worker-input-refusal">
      <p role="alert" dir="auto">{result.kind === "uncertain" ? t("conversation.sendUnconfirmed") : say(result.text)}</p>
      {result.kind === "uncertain" && <Button variant="outline" size="sm" disabled={!enabled} onClick={() => void submit(result.request)}>{t("app.retry")}</Button>}
      <IconButton compact icon="close" label={t("channel.dismiss")} variant="ghost" onClick={dismiss}/>
    </div>}
    <div className="worker-input-box" data-disabled={!enabled || sending || undefined}>
      <div className="worker-input-editor">
        <span aria-hidden="true">{draft}</span>
        <Textarea ref={box} rows={1} dir="auto" aria-label={t("conversation.messageTo", {name: member.display_name})}
          placeholder={t("conversation.messagePlaceholder")} aria-describedby={hint ? `${id}-hint` : undefined}
          aria-haspopup={showSuggestions ? "listbox" : undefined} aria-autocomplete={showSuggestions ? "list" : undefined}
          aria-controls={showSuggestions ? `${id}-commands` : undefined} aria-activedescendant={selected ? optionID(active) : undefined}
          disabled={!enabled || sending} readOnly={uncertain} value={draft} onChange={event => change(event.target.value)}
          onBlur={() => setOpen(false)} onKeyDown={keyDown}/>
      </div>
      <Button type="submit" size="sm" disabled={!canSend} data-tooltip={keys.tooltip}>
        <Icon name="send"/>{t(sending ? "conversation.sending" : "conversation.send")}
      </Button>
    </div>
    {showSuggestions && <ul className="worker-input-commands" id={`${id}-commands`} role="listbox" aria-label={t("conversation.commands")}
      data-described={matches.some(command => command.description) || undefined}>
      {matches.map((command, index) => <li key={command.name} id={optionID(index)} role="option" aria-selected={index === active}
        onPointerDown={event => event.preventDefault()} onPointerMove={event => {if (event.pointerType === "mouse") setActive(index);}}
        onClick={() => choose(command)}>
        <div className="worker-input-command-name"><bdi dir="ltr">/{command.name}</bdi>
          {command.hint && <span dir="auto"> {command.hint}</span>}
          {command.turn === true && <span> {t("conversation.commandUsesTurn")}</span>}
        </div>
        {command.description && <span className="worker-input-command-description" dir="auto">{command.description}</span>}
      </li>)}
      {!matches.length && <li className="worker-input-command-note" role="option" aria-disabled="true" aria-selected="false">
        {commands?.state === "loading" ? t("conversation.loading") : commands?.state === "failed" ? t("conversation.commandsFailed") :
          t("conversation.commandsEmpty", {app: adapterName(member.worker?.adapter ?? "")})}
      </li>}
    </ul>}
    {hint && <p className="worker-input-hint" id={`${id}-hint`}>{hint}</p>}
  </form>;
}

function ReplyStrip({text, dismiss}: {text: string; dismiss: () => void}) {
  const t = useT();
  const {outcome, copy} = useCopyFeedback(text);
  const copied = outcome === "copied";
  const status = outcome ? t(copied ? "conversation.copied" : "conversation.copyFailed") : "";
  const button = useCopyFailureTooltip(outcome === "failed" ? status : "");
  const label = t("conversation.copyReply");
  return <div className="worker-input-reply">
    <pre tabIndex={0} dir="auto" role="status">{text}</pre>
    <IconButton ref={button} compact variant="ghost" icon={copied ? "check" : "copy"} label={label}
      data-tooltip={copied ? status : label} data-copy-feedback={outcome ? "" : undefined} onClick={() => copy(text)}/>
    <IconButton compact variant="ghost" icon="close" label={t("channel.dismiss")} onClick={dismiss}/>
    <span className="visually-hidden" role="status">{status}</span>
  </div>;
}

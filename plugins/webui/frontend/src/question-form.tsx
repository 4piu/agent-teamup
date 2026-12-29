import {useOpenFailure} from "./open-failure";
import {useT} from "./i18n";
import {useEffect, useId, useLayoutEffect, useReducer, useRef, useState, type TextareaHTMLAttributes} from "react";
import {Icon, IconButton} from "./icons";
import {answerOf, answerPayload, choose, classifyQuestionFailure, cleanupClosed, clearSelection, firstMissing, isBlank, questionCount, retryPending,
  setText, submitAnswers, type AnswersPayload, type QuestionActions, type QuestionCloseAction, type QuestionDraft, type QuestionStore, type SubmitOutcome} from "./question-batch";
import type {Message, QuestionAnswer, QuestionBatch, QuestionBatchResult} from "./types";
import {Badge, Button, Dialog, Input, Textarea} from "./ui";
import {Presence} from "./presence";
import {say, words, type Text} from "./words";

/** What the form needs from the room controller. */
export interface QuestionController extends QuestionActions {
  dismissQuestionBatch(messageID: string, key: string): Promise<QuestionBatchResult>;
  withdrawQuestionBatch(messageID: string, key: string): Promise<QuestionBatchResult>;
}

export interface QuestionFormProps {
  /** The source message with the current copy of its batch. */
  message: Message;
  viewerID: string;
  /** Submit is refused in an archived channel; Withdraw is not. */
  channelArchived: boolean;
  names: (memberID: string) => string;
  controller: QuestionController;
  store: QuestionStore;
  /** Inline on the message, or the Questions detail. */
  variant: "inline" | "detail";
  openMessage: (messageID: string, channelID: string) => unknown;
  onDismissed?: () => void;
  /** Called once a submit has been accepted; an uncertain outcome is not an answer. */
  onAnswered?: () => void;
}

type Notice = {tone: "error" | "warning"; text: Text};

/** Re-renders when the store changes (another view of the same draft). */
function useStore(store: QuestionStore): void {
  const [, bump] = useReducer((count: number) => count + 1, 0);
  useEffect(() => store.subscribe(bump), [store]);
}

const stateLabel = (t: (key: string) => string, batch: QuestionBatch) => batch.state === "open" ? t("question.stateWaiting") : batch.state === "withdrawn" ? t("question.stateWithdrawn") : batch.state === "answered" ? t("question.stateAnswered") : t("question.stateDismissed");

/**
 * One batch of questions, inline on its message or in the Questions detail,
 * over one shared draft. The answerer of an open batch
 * gets the form; everyone else, and every closed batch, reads it. Nothing
 * submits except an explicit Submit; a lost response is retried only as
 * itself.
 */
export function QuestionForm({message, viewerID, channelArchived, names, controller, store, variant, openMessage, onDismissed, onAnswered}: QuestionFormProps) {
  const t = useT();
  const [replyGone, setReplyGone] = useState(false);
  const replyOpen = useOpenFailure(`${message.id}:${message.question_batch?.reply_message_id ?? ""}`);
  useStore(store);
  const formID = useId();
  const [expanded, setExpanded] = useState(false);
  const [sending, setSending] = useState(false);
  const busy = useRef(false);
  const [notice, setNotice] = useState<Notice>();
  const [confirmClose, setConfirmClose] = useState<QuestionCloseAction>();
  const [closing, setClosing] = useState(false);
  const batch = message.question_batch;
  const answerer = batch?.answerer_member_id === viewerID;
  // A terminal copy ends drafts and pending actions for this batch.
  useEffect(() => { cleanupClosed(store, message.id, batch); }, [store, message.id, batch?.state, batch?.sequence]);
  if (!batch) return null;

  const open = batch.state === "open";
  const asker = message.sender_member_id === viewerID;
  const answering = answerer && open;
  const pending = answering ? store.pending(message.id) : [];
  const draft = store.draft(message.id);
  const keepsAfterReload = store.persistent;
  const withdrawKey = asker && open ? store.pendingClose(message.id, "withdraw")?.key : undefined;
  const dismissKey = answering ? store.pendingClose(message.id, "dismiss")?.key : undefined;

  const report = (outcome: SubmitOutcome | undefined) => {
    if (!outcome || outcome.kind === "answered" || outcome.kind === "uncertain") { setNotice(undefined); if (outcome?.kind === "answered") onAnswered?.(); return; }
    if (outcome.kind === "refused") setNotice({tone: "error", text: outcome.message});
    else if (outcome.kind === "gone") setNotice({tone: "error", text: words("question.deletedWithChannel")});
    else setNotice({tone: "warning", text: words(outcome.state === "dismissed" ? "question.notSavedDismissed" : outcome.state === "withdrawn" ? "question.notSavedWithdrawn" : "question.notSavedAnswered")});
  };
  const run = async (send: () => Promise<SubmitOutcome | undefined>) => {
    if (busy.current) return;
    busy.current = true; setSending(true); setNotice(undefined);
    try { report(await send()); } finally { busy.current = false; setSending(false); }
  };
  const submit = () => {
    if (store.pendingClose(message.id, "dismiss")) return;
    const missing = firstMissing(batch, draft);
    if (missing !== undefined) {
      setNotice({tone: "error", text: words("question.needsAnswer", {number: missing + 1})});
      document.getElementById(`${formID}-q${missing}`)?.focus();
      return;
    }
    void run(() => submitAnswers(store, controller, message.id, answerPayload(batch, draft)));
  };
  const closeBatch = async (action: QuestionCloseAction) => {
    if (busy.current || (action === "dismiss" && store.pending(message.id).length > 0)) return;
    busy.current = true; setClosing(true); setNotice(undefined);
    const key = (store.pendingClose(message.id, action) ?? store.addPendingClose(message.id, action)).key;
    try {
      const result = action === "dismiss" ? await controller.dismissQuestionBatch(message.id, key) : await controller.withdrawQuestionBatch(message.id, key);
      if (action === "dismiss") store.clear(message.id);
      else store.clearClose(message.id, action);
      controller.recordQuestionResult(message.id, result);
      if (action === "dismiss") onDismissed?.();
    } catch (error) {
      const failure = classifyQuestionFailure(error);
      if (failure.kind === "uncertain") return;
      store.clearClose(message.id, action);
      if (failure.kind === "closed" || failure.kind === "gone") void controller.refreshQuestionMessage(message.id).catch(() => undefined);
      if (failure.kind === "refused") setNotice({tone: "error", text: failure.message});
      else if (failure.kind === "gone") setNotice({tone: "error", text: words("question.deletedWithChannel")});
      else setNotice({tone: "warning", text: words(failure.state === "dismissed" ? "question.alreadyDismissed"
        : failure.state === "withdrawn" ? "question.alreadyWithdrawn" : "question.alreadyAnswered")});
    } finally { busy.current = false; setClosing(false); }
  };
  const update = (next: QuestionDraft) => store.setDraft(message.id, next);

  const summary = t("question.summary", {questions: questionCount(batch.questions.length), who: answerer ? t("question.you") : names(batch.answerer_member_id)});
  const outcome = batch.state === "answered" ? <p className="question-outcome">
      {t("question.answeredBy", {who: batch.closed_by_member_id === viewerID ? t("question.you") : names(batch.closed_by_member_id ?? batch.answerer_member_id)})}
      {batch.reply_status === "sent" && batch.reply_message_id &&
        (replyGone ? <span className="question-open-failure" role="alert">{t("question.messageGone")}</span>
          : <Button variant="link" type="button" className="question-link" onClick={() => replyOpen.run(async () => { if (await openMessage(batch.reply_message_id!, message.channel_id) === false) setReplyGone(true); })}>{t("question.openReply")}</Button>)}
      {replyOpen.failed && <span className="question-open-failure">{replyOpen.retry}</span>}</p>
    : batch.state === "withdrawn" ? <p className="question-outcome">{t("question.withdrawnBy", {who: batch.closed_by_member_id === viewerID ? t("question.you") : names(batch.closed_by_member_id ?? message.sender_member_id)})}</p>
    : batch.state === "dismissed" ? <p className="question-outcome">{t("question.dismissedBy", {who: batch.closed_by_member_id === viewerID ? t("question.you") : names(batch.closed_by_member_id ?? batch.answerer_member_id)})}</p>
    : !answerer ? <p className="question-outcome">{t("question.waitingFor", {who: names(batch.answerer_member_id)})}</p> : undefined;
  const noticeLine = notice && <p className={`question-notice ${notice.tone === "error" ? "result-failure" : "result-unknown"}`} role="alert">
    <span>{say(notice.text)}</span><IconButton icon="close" label={t("question.dismiss")} onClick={() => setNotice(undefined)} /></p>;
  const retryClose = (action: QuestionCloseAction, status: string, retry: string) => <div className="question-actions">
    <span className="result-unknown" role="status">{status}</span>
    <Button variant="outline" size="sm" type="button" disabled={closing} onClick={() => void closeBatch(action)}>{retry}</Button>
  </div>;
  const withdrawControls = asker && open && !dismissKey && (withdrawKey
    ? retryClose("withdraw", closing ? t("question.withdrawing") : t("question.withdrawUnknown"), t("question.retryWithdraw"))
    : <div className="question-actions"><Button variant="destructive" type="button" disabled={closing}
      onClick={() => setConfirmClose("withdraw")}>{t("question.withdrawQuestions")}</Button></div>);
  const confirm = <Presence>{confirmClose && <Dialog open actions="footer"
    title={confirmClose === "dismiss" ? t("question.dismissTitle") : t("question.withdrawTitle")}
    confirmLabel={confirmClose === "dismiss" ? t("question.dismiss") : t("question.withdraw")} onClose={() => setConfirmClose(undefined)}
    onConfirm={() => { setConfirmClose(undefined); void closeBatch(confirmClose); }}>
      <p>{confirmClose === "dismiss" ? t("question.dismissBody", {asker: names(message.sender_member_id)}) : t("question.withdrawBody")}</p>
    </Dialog>}</Presence>;

  // Compact for everyone but the answerer of an open batch, inline.
  if (variant === "inline" && !answering) {
    const bodyID = `${formID}-body`;
    return <section className="question-card" data-compact="true" aria-label={t("question.for", {who: names(batch.answerer_member_id)})}>
      <Button variant="ghost" type="button" className="question-summary hover:bg-(--row-hover) aria-expanded:bg-(--row-hover)" aria-expanded={expanded} aria-controls={bodyID} onClick={() => setExpanded(!expanded)}>
        <span>{summary}</span><Badge className="question-state" data-state={batch.state}>{stateLabel(t, batch)}</Badge><span className="question-summary-chevron" aria-hidden="true"><Icon name={expanded ? "caret-down" : "chevronRight"} /></span></Button>
      <div id={bodyID} hidden={!expanded}>
        <ReadOnlyQuestions batch={batch} answers={batch.answers} />
        {outcome}{withdrawControls}{open && noticeLine}
      </div>
      {!open && noticeLine}
      {confirm}
    </section>;
  }

  const frozen = pending[0];
  return <section className="question-card" aria-label={answerer ? t("question.forYou") : t("question.for", {who: names(batch.answerer_member_id)})}>
    <p className="question-heading"><span>{summary}</span><Badge className="question-state" data-state={batch.state}>{stateLabel(t, batch)}</Badge></p>
    {!answering ? <><ReadOnlyQuestions batch={batch} answers={batch.answers} />{outcome}{withdrawControls}</>
      : frozen ? <>
        {/* Frozen: the oldest submission's answers, in the order Retry exact follows. */}
        <ReadOnlyQuestions batch={batch} answers={frozen.payload.answers} />
        <p className="question-pending result-unknown" role="status">
          {sending ? t("question.submitting") : pending.length === 1 ? t("question.submissionUnknown") : t("question.submissionsUnknown", {count: pending.length})}
          {!keepsAfterReload && ` ${t("question.keepsItNote")}`}</p>
        <div className="question-actions"><Button variant="default" type="button" className="primary" disabled={sending}
          onClick={() => void run(() => retryPending(store, controller, message.id))}>{t("question.retrySubmission")}</Button></div>
        {withdrawControls}
      </>
      : dismissKey ? <>
        <ReadOnlyQuestions batch={batch} answers={null} />
        {retryClose("dismiss", closing ? t("question.dismissing") : t("question.dismissUnknown"), t("question.retryDismiss"))}
      </> : <AnswerForm formID={formID} batch={batch} draft={draft} update={update} />}
    {answering && !frozen && !dismissKey && <>
      {!keepsAfterReload && Object.keys(draft).length > 0 && <p className="question-storage field-note">{t("question.keepsAnswersNote")}</p>}
      <div className="question-actions">
        <span className="disabled-reason" title={channelArchived ? t("question.channelArchived") : undefined}>
          <Button variant="default" type="button" className="primary" disabled={sending || closing || channelArchived} onClick={submit}>{t("question.submit")}</Button></span>
        <Button variant="outline" type="button" disabled={sending || closing} onClick={() => setConfirmClose("dismiss")}>{t("question.dismissQuestions")}</Button>
      </div>
      {withdrawControls}
    </>}
    {noticeLine}
    {confirm}
  </section>;
}

/** The answer controls. Enter never submits: there is no submit button, and text areas take new lines. */
function AnswerForm({formID, batch, draft, update}: {formID: string; batch: QuestionBatch; draft: QuestionDraft; update: (draft: QuestionDraft) => void}) {
  const t = useT();
  return <form className="question-form" onSubmit={(event) => event.preventDefault()}>
    {batch.questions.map((question, index) => {
      const answer = answerOf(draft, question.id);
      const first = `${formID}-q${index}`;
      return <fieldset key={question.id} className="question">
        <legend><span className="question-number">{index + 1}.</span> <span className="question-prompt" dir="auto">{question.prompt}</span></legend>
        {question.choices.map((choice, choiceIndex) => <label key={choice.id} className="question-choice ui-choice">
          <Input className="ui-choice-mark" type={question.multi_select ? "checkbox" : "radio"} name={`${formID}-q${index}-choice`} id={choiceIndex === 0 ? first : undefined}
            checked={answer.choice_ids.includes(choice.id)} onChange={(event) => update(choose(draft, question, choice.id, event.target.checked))} />
          <span className="question-label" dir="auto">{choice.label}</span>
          {choice.recommended && <Badge className="question-recommended" tone="accent">{t("question.recommended")}</Badge>}
        </label>)}
        {!question.multi_select && answer.choice_ids.length > 0 &&
          <Button variant="outline" size="sm" type="button" className="question-clear" onClick={() => update(clearSelection(draft, question))}>{t("question.clearSelection")}</Button>}
        <GrowingTextarea className="ui-input ui-textarea question-text" id={question.choices.length === 0 ? first : undefined} rows={2} value={answer.text}
          aria-label={question.choices.length === 0 ? t("question.answerTo", {number: index + 1}) : t("question.ownAnswerTo", {number: index + 1})}
          placeholder={question.choices.length === 0 ? t("question.answer") : t("question.ownAnswer")} onChange={(event) => update(setText(draft, question, event.target.value))} />
      </fieldset>;
    })}
  </form>;
}

/** Lines the own-answer box starts at, and the most it grows to before it scrolls. */
export const answerBoxLines = {min: 2, max: 12};

/**
 * A text box that is two lines tall when short, grows with its text line by line up to twelve lines, then scrolls inside. It shrinks
 * when text is removed, never below two lines. The width is the form's; only the height is set here.
 */
export function GrowingTextarea(props: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  const ref = useRef<HTMLTextAreaElement>(null);
  const fit = () => {
    const box = ref.current;
    if (!box) return;
    const style = getComputedStyle(box);
    const line = Number.parseFloat(style.lineHeight) || (Number.parseFloat(style.fontSize) || 14) * 1.45;
    const frame = (Number.parseFloat(style.paddingTop) || 0) + (Number.parseFloat(style.paddingBottom) || 0);
    const edge = style.boxSizing === "border-box" ? (Number.parseFloat(style.borderTopWidth) || 0) + (Number.parseFloat(style.borderBottomWidth) || 0) : 0;
    const pad = style.boxSizing === "border-box" ? frame + edge : 0;
    const least = line * answerBoxLines.min + pad, most = line * answerBoxLines.max + pad;
    const top = box.scrollTop;
    box.style.height = "auto";
    const wanted = box.scrollHeight + (style.boxSizing === "border-box" ? edge : -frame);
    const height = Math.min(Math.max(wanted, least), most);
    box.style.height = `${height}px`;
    box.style.overflowY = wanted > most + 0.5 ? "auto" : "hidden";
    // Measuring reset the scroll position: put it back, and when the caret is at the end show the last line with its padding.
    box.scrollTop = top;
    if (wanted > most + 0.5 && document.activeElement === box && box.selectionStart === box.value.length) box.scrollTop = box.scrollHeight;
  };
  useLayoutEffect(fit, [props.value]);
  // A change of width rewraps the text, so the lines are counted again.
  useEffect(() => {
    const box = ref.current;
    if (!box || typeof ResizeObserver === "undefined") return;
    let width = box.getBoundingClientRect().width;
    const observer = new ResizeObserver(() => { const next = box.getBoundingClientRect().width; if (next !== width) { width = next; fit(); } });
    observer.observe(box);
    return () => observer.disconnect();
  }, []);
  return <Textarea {...props} ref={ref} rows={answerBoxLines.min} />;
}

/** The questions with given answers (submitted, or a frozen submission), read-only. */
export function ReadOnlyQuestions({batch, answers}: {batch: Pick<QuestionBatch, "questions">; answers: QuestionAnswer[] | null}) {
  const t = useT();
  return <ol className="question-list">
    {batch.questions.map((question) => {
      const answer = answers?.find((item) => item.question_id === question.id);
      return <li key={question.id}>
        <p className="question-prompt" dir="auto">{question.prompt}</p>
        {question.choices.length > 0 && <ul className="question-choices">
          {question.choices.map((choice) => {
            const chosen = answer?.choice_ids.includes(choice.id) ?? false;
            return <li key={choice.id} data-chosen={chosen}>
              <span className="question-mark" aria-hidden="true">{chosen && <Icon name="check" />}</span>
              <span className="question-label" dir="auto">{choice.label}</span>
              {choice.recommended && <Badge className="question-recommended" tone="accent">{t("question.recommended")}</Badge>}
              {chosen && <span className="visually-hidden">{t("question.chosen")}</span>}
            </li>;
          })}
        </ul>}
        {answer && !isBlank(answer.text) && <p className="question-answer-text" dir="auto"><span className="visually-hidden" dir="ltr">{t("question.answerLabel")}</span>{answer.text}</p>}
      </li>;
    })}
  </ol>;
}

export type {AnswersPayload};

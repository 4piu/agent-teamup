import {useOpenFailure} from "./open-failure";
import {useEffect, useId, useReducer, useRef, useState} from "react";
import {Icon, IconButton} from "./icons";
import {answerOf, answerPayload, choose, classifyQuestionFailure, cleanupClosed, clearSelection, firstMissing, isBlank, questionCount, retryPending,
  setText, submitAnswers, type AnswersPayload, type QuestionActions, type QuestionDraft, type QuestionStore, type SubmitOutcome} from "./question-batch";
import type {Message, QuestionAnswer, QuestionBatch, QuestionBatchResult} from "./types";
import {Badge, Button, Dialog, Input, Textarea} from "./ui";
import {Presence} from "./presence";

/** What the form needs from the room controller. */
export interface QuestionController extends QuestionActions {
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
}

type Notice = {tone: "error" | "warning"; text: string};

/** Re-renders when the store changes (another view of the same draft). */
function useStore(store: QuestionStore): void {
  const [, bump] = useReducer((count: number) => count + 1, 0);
  useEffect(() => store.subscribe(bump), [store]);
}

const stateLabel = (batch: QuestionBatch) => batch.state === "open" ? "waiting" : batch.state;

/**
 * One batch of questions, inline on its message or in the Questions detail,
 * over one shared draft (contract D2/E4). The answerer of an open batch
 * gets the form; everyone else, and every closed batch, reads it. Nothing
 * submits except an explicit Submit; a lost response is retried only as
 * itself.
 */
export function QuestionForm({message, viewerID, channelArchived, names, controller, store, variant, openMessage}: QuestionFormProps) {
  const [replyGone, setReplyGone] = useState(false);
  const replyOpen = useOpenFailure(`${message.id}:${message.question_batch?.reply_message_id ?? ""}`);
  useStore(store);
  const formID = useId();
  const [expanded, setExpanded] = useState(false);
  const [sending, setSending] = useState(false);
  const busy = useRef(false);
  const [notice, setNotice] = useState<Notice>();
  const [confirmWithdraw, setConfirmWithdraw] = useState(false);
  const [withdrawing, setWithdrawing] = useState(false);
  const batch = message.question_batch;
  const answerer = batch?.answerer_member_id === viewerID;
  // Terminal cleanup: a closed or answered batch takes its draft, records and
  // any uncertain Withdraw with it, whoever is looking.
  useEffect(() => { cleanupClosed(store, message.id, batch); }, [store, message.id, batch?.state, batch?.sequence]);
  if (!batch) return null;

  const open = batch.state === "open";
  const asker = message.sender_member_id === viewerID;
  const answering = answerer && open;
  const pending = answering ? store.pending(message.id) : [];
  const draft = store.draft(message.id);
  const keepsAfterReload = store.persistent;
  // An uncertain Withdraw survives a reload: only its exact retry is offered.
  const withdrawKey = asker && open ? store.pendingWithdraw(message.id)?.key : undefined;

  const report = (outcome: SubmitOutcome | undefined) => {
    if (!outcome || outcome.kind === "answered" || outcome.kind === "uncertain") { setNotice(undefined); return; }
    if (outcome.kind === "refused") setNotice({tone: "error", text: outcome.message});
    else if (outcome.kind === "gone") setNotice({tone: "error", text: "These questions were deleted with their channel."});
    else setNotice({tone: "warning", text: `Your answers were not saved: these questions were already ${outcome.state === "withdrawn" ? "withdrawn" : "answered"}.`});
  };
  const run = async (send: () => Promise<SubmitOutcome | undefined>) => {
    if (busy.current) return;
    busy.current = true; setSending(true); setNotice(undefined);
    try { report(await send()); } finally { busy.current = false; setSending(false); }
  };
  const submit = () => {
    const missing = firstMissing(batch, draft);
    if (missing !== undefined) {
      setNotice({tone: "error", text: `Question ${missing + 1} needs an answer.`});
      document.getElementById(`${formID}-q${missing}`)?.focus();
      return;
    }
    void run(() => submitAnswers(store, controller, message.id, answerPayload(batch, draft)));
  };
  const withdraw = async (key: string) => {
    setWithdrawing(true); setNotice(undefined);
    try {
      const result = await controller.withdrawQuestionBatch(message.id, key);
      store.clearWithdraw(message.id);
      controller.recordQuestionResult(message.id, result);
    } catch (error) {
      const failure = classifyQuestionFailure(error);
      // Only a lost response keeps the key; every definite outcome ends it.
      if (failure.kind !== "uncertain") store.clearWithdraw(message.id);
      if (failure.kind === "closed" || failure.kind === "gone") void controller.refreshQuestionMessage(message.id).catch(() => undefined);
      setNotice(failure.kind === "uncertain" ? undefined : failure.kind === "refused" ? {tone: "error", text: failure.message}
        : failure.kind === "gone" ? {tone: "error", text: "These questions were deleted with their channel."}
        : {tone: "warning", text: `These questions were already ${failure.state === "withdrawn" ? "withdrawn" : "answered"}.`});
    } finally { setWithdrawing(false); }
  };
  const update = (next: QuestionDraft) => store.setDraft(message.id, next);

  const summary = `${questionCount(batch.questions.length)} for ${answerer ? "you" : names(batch.answerer_member_id)}`;
  const outcome = batch.state === "answered" ? <p className="question-outcome">
      {`Answered by ${batch.closed_by_member_id === viewerID ? "you" : names(batch.closed_by_member_id ?? batch.answerer_member_id)}.`}
      {batch.reply_status === "sent" && batch.reply_message_id &&
        (replyGone ? <span className="question-open-failure" role="alert">This message isn't available.</span>
          : <Button variant="link" type="button" className="question-link" onClick={() => replyOpen.run(async () => { if (await openMessage(batch.reply_message_id!, message.channel_id) === false) setReplyGone(true); })}>Open the reply</Button>)}
      {replyOpen.failed && <span className="question-open-failure">{replyOpen.retry}</span>}</p>
    : batch.state === "withdrawn" ? <p className="question-outcome">Withdrawn by {batch.closed_by_member_id === viewerID ? "you" : names(batch.closed_by_member_id ?? message.sender_member_id)}.</p>
    : !answerer ? <p className="question-outcome">Waiting for {names(batch.answerer_member_id)}.</p> : undefined;
  const noticeLine = notice && <p className={`question-notice ${notice.tone === "error" ? "result-failure" : "result-unknown"}`} role="alert">
    <span>{notice.text}</span><IconButton icon="close" label="Dismiss" onClick={() => setNotice(undefined)} /></p>;
  const withdrawControls = asker && open && <div className="question-actions">
    {withdrawKey ? <>
      <span className="result-unknown" role="status">{withdrawing ? "Withdrawing…" : "Withdraw outcome unknown."}</span>
      <Button variant="outline" size="sm" type="button" disabled={withdrawing} onClick={() => void withdraw(withdrawKey)}>Retry withdraw</Button></>
      : <Button variant="destructive" type="button" disabled={withdrawing} onClick={() => setConfirmWithdraw(true)}>Withdraw questions</Button>}
  </div>;
  const confirm = <Presence>{confirmWithdraw && <Dialog open actions="footer" title="Withdraw these questions?" confirmLabel="Withdraw" onClose={() => setConfirmWithdraw(false)}
    onConfirm={() => { setConfirmWithdraw(false); void withdraw(store.addPendingWithdraw(message.id).key); }}><p>The answerer can no longer answer them.</p></Dialog>}</Presence>;

  // Compact for everyone but the answerer of an open batch, inline (E4).
  if (variant === "inline" && !answering) {
    const bodyID = `${formID}-body`;
    return <section className="question-card" data-compact="true" aria-label={`Questions for ${names(batch.answerer_member_id)}`}>
      <Button variant="ghost" type="button" className="question-summary" aria-expanded={expanded} aria-controls={bodyID} onClick={() => setExpanded(!expanded)}>
        <span>{summary}</span><Badge className="question-state" data-state={batch.state}>{stateLabel(batch)}</Badge><span className="question-summary-chevron" aria-hidden="true"><Icon name={expanded ? "caret-down" : "chevronRight"} /></span></Button>
      <div id={bodyID} hidden={!expanded}>
        <ReadOnlyQuestions batch={batch} answers={batch.answers} />
        {outcome}{withdrawControls}{noticeLine}
      </div>
      {confirm}
    </section>;
  }

  const frozen = pending[0];
  return <section className="question-card" aria-label={answerer ? "Questions for you" : `Questions for ${names(batch.answerer_member_id)}`}>
    <p className="question-heading"><span>{summary}</span><Badge className="question-state" data-state={batch.state}>{stateLabel(batch)}</Badge></p>
    {!answering ? <><ReadOnlyQuestions batch={batch} answers={batch.answers} />{outcome}{withdrawControls}</>
      : frozen ? <>
        {/* Frozen: the oldest submission's answers, in the order Retry exact follows (E7). */}
        <ReadOnlyQuestions batch={batch} answers={frozen.payload.answers} />
        <p className="question-pending result-unknown" role="status">
          {sending ? "Submitting…" : pending.length === 1 ? "Submission outcome unknown." : `${pending.length} submissions with unknown outcome.`}
          {!keepsAfterReload && " This browser can't keep it after a reload."}</p>
        <div className="question-actions"><Button variant="default" type="button" className="primary" disabled={sending}
          onClick={() => void run(() => retryPending(store, controller, message.id))}>Retry exact submission</Button></div>
        {withdrawControls}
      </>
      : <AnswerForm formID={formID} batch={batch} draft={draft} update={update} />}
    {answering && !frozen && <>
      {!keepsAfterReload && Object.keys(draft).length > 0 && <p className="question-storage field-note">This browser can't keep these answers after a reload.</p>}
      <div className="question-actions">
        <span className="disabled-reason" title={channelArchived ? "This channel is archived." : undefined}>
          <Button variant="default" type="button" className="primary" disabled={sending || channelArchived} onClick={submit}>Submit answers</Button></span>
      </div>
      {withdrawControls}
    </>}
    {noticeLine}
    {confirm}
  </section>;
}

/** The answer controls. Enter never submits: there is no submit button, and text areas take new lines. */
function AnswerForm({formID, batch, draft, update}: {formID: string; batch: QuestionBatch; draft: QuestionDraft; update: (draft: QuestionDraft) => void}) {
  return <form className="question-form" onSubmit={(event) => event.preventDefault()}>
    {batch.questions.map((question, index) => {
      const answer = answerOf(draft, question.id);
      const first = `${formID}-q${index}`;
      return <fieldset key={question.id} className="question">
        <legend><span className="question-number">{index + 1}.</span> <span className="question-prompt">{question.prompt}</span></legend>
        {question.choices.map((choice, choiceIndex) => <label key={choice.id} className="question-choice ui-choice">
          <Input className="ui-choice-mark" type={question.multi_select ? "checkbox" : "radio"} name={`${formID}-q${index}-choice`} id={choiceIndex === 0 ? first : undefined}
            checked={answer.choice_ids.includes(choice.id)} onChange={(event) => update(choose(draft, question, choice.id, event.target.checked))} />
          <span className="question-label">{choice.label}</span>
          {choice.recommended && <Badge className="question-recommended" tone="accent">Recommended</Badge>}
        </label>)}
        {!question.multi_select && answer.choice_ids.length > 0 &&
          <Button variant="outline" size="sm" type="button" className="question-clear" onClick={() => update(clearSelection(draft, question))}>Clear selection</Button>}
        <Textarea className="ui-input ui-textarea question-text" id={question.choices.length === 0 ? first : undefined} rows={2} value={answer.text}
          aria-label={question.choices.length === 0 ? `Answer to question ${index + 1}` : `Your own answer to question ${index + 1}`}
          placeholder={question.choices.length === 0 ? "Answer" : "Your own answer"} onChange={(event) => update(setText(draft, question, event.target.value))} />
      </fieldset>;
    })}
  </form>;
}

/** The questions with given answers (submitted, or a frozen submission), read-only. */
function ReadOnlyQuestions({batch, answers}: {batch: QuestionBatch; answers: QuestionAnswer[] | null}) {
  return <ol className="question-list">
    {batch.questions.map((question) => {
      const answer = answers?.find((item) => item.question_id === question.id);
      return <li key={question.id}>
        <p className="question-prompt">{question.prompt}</p>
        {question.choices.length > 0 && <ul className="question-choices">
          {question.choices.map((choice) => {
            const chosen = answer?.choice_ids.includes(choice.id) ?? false;
            return <li key={choice.id} data-chosen={chosen}>
              <span className="question-mark" aria-hidden="true">{chosen && <Icon name="check" />}</span>
              <span className="question-label">{choice.label}</span>
              {choice.recommended && <Badge className="question-recommended" tone="accent">Recommended</Badge>}
              {chosen && <span className="visually-hidden"> (chosen)</span>}
            </li>;
          })}
        </ul>}
        {answer && !isBlank(answer.text) && <p className="question-answer-text"><span className="visually-hidden">Answer: </span>{answer.text}</p>}
      </li>;
    })}
  </ol>;
}

export type {AnswersPayload};

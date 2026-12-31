// SPDX-License-Identifier: Apache-2.0
// The review of a pull request: one draft, which the form at the end of the
// overview and "Finish review" on the changed files both show and submit.
import { createEffect, createSignal, For, Show, untrack } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import { plural } from '../lib/format';
import { describeError, SUBMIT_KEYS } from './common';
import { FormDialog, TextAreaField } from './form-dialog';

export interface ReviewModel {
  verdicts: readonly { value: string; label: string }[];
  verdict: () => string;
  setVerdict: (verdict: string) => void;
  body: () => string;
  setBody: (body: string) => void;
  /** Open inline comments that go with the review. */
  comments: () => number;
  busy: () => boolean;
  canSubmit: () => boolean;
  /** Set once a review was sent, until the next one is started. */
  submitted: () => boolean;
  /** Rejects when the review was not taken; what was written stays. */
  submit: () => Promise<void>;
  texts: { summary: string; verdict: string; placeholder: string; submitted: string };
}

export function createReview(spec: {
  verdicts: ReviewModel['verdicts'];
  /** The verdict to start with. */
  verdict: string;
  comments: () => number;
  /** Whether there is enough to send: a verdict alone, or only with words. */
  complete: (verdict: string, body: string) => boolean;
  send: (verdict: string, body: string) => Promise<void>;
  texts: ReviewModel['texts'];
}): ReviewModel {
  const [verdict, setVerdict] = createSignal(spec.verdict);
  const [body, setBody] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  const [submitted, setSubmitted] = createSignal(false);
  return {
    ...spec,
    verdict,
    setVerdict,
    body,
    setBody,
    busy,
    submitted,
    canSubmit: () => !busy() && spec.complete(verdict(), body().trim()),
    async submit() {
      setBusy(true);
      setSubmitted(false);
      try {
        await spec.send(verdict(), body().trim());
        setBody('');
        setVerdict(spec.verdict);
        setSubmitted(true);
      } finally {
        setBusy(false);
      }
    },
  };
}

/** Says that the review was sent. */
export function Submitted(props: { review: ReviewModel }) {
  return (
    <Show when={props.review.submitted()}>
      <void-alert color="success" role="status">
        <void-alert-description>{props.review.texts.submitted}</void-alert-description>
      </void-alert>
    </Show>
  );
}

/** The review form at the end of the conversation. */
export function ReviewForm(props: { review: ReviewModel; label: string }) {
  const [error, setError] = createSignal<string | null>(null);
  let input: (HTMLElement & { value: string }) | undefined;
  // What was written so far, also on the other tab. The field keeps its own value while typing.
  const initial = untrack(() => props.review.body());
  createEffect(
    () => props.review.body(),
    (body) => {
      if (!body && input) input.value = '';
    },
    { defer: true },
  );

  const submit = async () => {
    setError(null);
    try {
      await props.review.submit();
    } catch (err) {
      setError(describeError(err).detail || 'Could not submit the review.');
    }
  };

  return (
    <void-panel variant="bordered" class="cmb-review-bar" aria-label={props.label}>
      <void-panel-body>
        <void-compose-input
          aria-label={props.review.texts.summary}
          placeholder={props.review.texts.placeholder}
          rows={2}
          max-rows={8}
          value={initial}
          allow-empty={props.review.canSubmit()}
          sending={props.review.busy()}
          prop:keys={SUBMIT_KEYS}
          ref={[
            (el: HTMLElement) => (input = el as HTMLElement & { value: string }),
            listen('void-input', (e: Event) => props.review.setBody(eventValue(e))),
            listen('void-submit', (e: Event) => {
              e.preventDefault();
              if (props.review.canSubmit()) void submit();
            }),
          ]}
        >
          <void-compose-input-actions>
            <void-select size="sm">
              <select aria-label={props.review.texts.verdict} value={props.review.verdict()} onChange={(e) => props.review.setVerdict(e.currentTarget.value)}>
                <For each={props.review.verdicts}>{(v) => <option value={v.value}>{v.label}</option>}</For>
              </select>
            </void-select>
            <void-button variant="filled" size="sm" type="submit" disabled={!props.review.canSubmit()}>
              {props.review.busy() ? 'Submitting…' : 'Submit review'}
              <Show when={props.review.comments()}>
                {' '}
                <void-badge size="sm" color="caution">
                  {plural(props.review.comments(), 'comment')}
                </void-badge>
              </Show>
            </void-button>
          </void-compose-input-actions>
        </void-compose-input>
        <Show when={error()}>
          <void-alert color="error" role="alert">
            <void-alert-description>{error()}</void-alert-description>
          </void-alert>
        </Show>
        <Submitted review={props.review} />
      </void-panel-body>
    </void-panel>
  );
}

/** Opens the review, with the number of open inline comments. */
export function FinishReviewButton(props: { review: ReviewModel; onOpen: () => void }) {
  return (
    <void-button class="cmb-finish-review" onClick={() => props.onOpen()}>
      Finish review
      <Show when={props.review.comments()}>
        {' '}
        <span class="cmb-pill">{props.review.comments()}</span>
      </Show>
    </void-button>
  );
}

/** The same review as a dialog, for the changed files. */
export function FinishReview(props: { review: ReviewModel; open: boolean; onClose: () => void }) {
  return (
    <FormDialog
      open={props.open}
      title="Finish review"
      description={props.review.comments() ? plural(props.review.comments(), 'comment') : undefined}
      submitLabel="Submit review"
      submitDisabled={!props.review.canSubmit()}
      onSubmit={async () => {
        await props.review.submit();
        props.onClose();
      }}
      onClose={props.onClose}
    >
      <void-radio-group
        aria-label={props.review.texts.verdict}
        value={props.review.verdict()}
        ref={listen('void-change', (e: Event) => props.review.setVerdict(eventValue(e)), { descendants: true })}
      >
        <For each={props.review.verdicts}>{(v) => <void-radio value={v.value}>{v.label}</void-radio>}</For>
      </void-radio-group>
      <TextAreaField label="Review summary" value={props.review.body()} onInput={props.review.setBody} />
    </FormDialog>
  );
}

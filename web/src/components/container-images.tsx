// SPDX-License-Identifier: Apache-2.0
// The container images that builds of a repository published. Read-only: tags
// and pins are changed in Factory.
import { createSignal, For, onCleanup, Show } from 'solid-js';
import { api, APIError, repoPath } from '../client';
import type { Wire } from '../lib/answers';
import {
  claimRows,
  formatBytes,
  getReceipts,
  imagesPath,
  platformName,
  readImagePage,
  readImageRepositories,
  receiptsOf,
  shortDigest,
  type Receipts,
} from '../lib/images';
import { createGet, createResource } from '../lib/resource';
import type { BuildReceipt, ContainerImage, ContainerImagePage, ImageRepository, ImageRepositoryList } from '../types';
import { copyText, EmptyState, ErrorState, Link, LoadingRows, Sha, Time } from './common';

/** How long a copy button shows the result. */
const COPY_RESULT_MS = 2000;

function CopyButton(props: { text: string; label: string; name: string }) {
  const [result, setResult] = createSignal<'Copied' | 'Copy failed' | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;
  onCleanup(() => {
    disposed = true;
    clearTimeout(timer);
  });
  const copy = async () => {
    // Nothing may be awaited before copyText: webviews only allow the
    // clipboard while the click is being handled.
    const ok = await copyText(props.text);
    if (disposed) return;
    clearTimeout(timer);
    setResult(ok ? 'Copied' : 'Copy failed');
    timer = setTimeout(() => setResult(null), COPY_RESULT_MS);
  };
  return (
    <>
      <void-button size="sm" variant="ghost" aria-label={props.name} title={props.text} onClick={copy}>
        {result() ?? props.label}
      </void-button>
      {/* The button's name stays the same, so the result is announced here. */}
      <span class="cmb-sr-only" role="status">
        {result()}
      </span>
    </>
  );
}

function ReceiptLine(props: { repo: string; receipt: BuildReceipt }) {
  return (
    <div class="cmb-inline cmb-small" data-receipt={props.receipt.receipt_id}>
      <void-badge size="sm" color="success" variant="outline">
        verified build
      </void-badge>
      <span>
        commit{' '}
        <Link to={{ kind: 'commit', repo: props.repo, sha: props.receipt.commit_sha }} aria-label={`Built from commit ${props.receipt.commit_sha.slice(0, 7)}`}>
          <Sha sha={props.receipt.commit_sha} />
        </Link>
      </span>
      <span class="cmb-muted">
        <code>{props.receipt.workflow_ref}</code> at <Sha sha={props.receipt.workflow_revision} /> · built by {props.receipt.builder_identity} · job{' '}
        <code>{props.receipt.build_job_id}</code>, attempt {props.receipt.attempt} · verified <Time iso={props.receipt.verified_at} />
      </span>
    </div>
  );
}

function ImageRow(props: { repo: string; image: ContainerImage; receipts?: Receipts; receiptsFailed: boolean }) {
  const verified = () => receiptsOf(props.image, props.receipts?.list ?? []);
  const claims = () => claimRows(props.image.client_metadata);
  const without = () => {
    if (props.receipts?.complete) return 'No verified build';
    return props.receipts || props.receiptsFailed ? 'Build receipts could not all be read' : 'Looking for build receipts…';
  };
  return (
    <void-row data-digest={props.image.digest}>
      <void-row-text>
        <div class="cmb-inline">
          <code title={props.image.digest}>{shortDigest(props.image.digest)}</code>
          <CopyButton text={props.image.pull_ref} label="Copy digest reference" name={`Copy pull reference ${props.image.pull_ref}`} />
        </div>
        <Show when={props.image.tags.length}>
          <ul class="cmb-image-list cmb-image-tags" aria-label="Tags">
            <For each={props.image.tags}>
              {(t) => (
                <li class="cmb-inline">
                  <code>{t.name}</code>
                  <Show when={t.protected}>
                    <void-badge size="sm" color="info" variant="outline" title="This tag can't be moved or deleted">
                      protected
                    </void-badge>
                  </Show>
                  <CopyButton text={t.pull_ref} label="Copy tag reference" name={`Copy pull reference ${t.pull_ref}`} />
                </li>
              )}
            </For>
          </ul>
        </Show>
        <Show when={verified().length} fallback={<span class="cmb-muted cmb-small">{without()}</span>}>
          <For each={verified()}>{(r) => <ReceiptLine repo={props.repo} receipt={r} />}</For>
        </Show>
        <span class="cmb-muted cmb-small">
          {formatBytes(props.image.size_bytes)} · pushed <Time iso={props.image.pushed_at} />
          <Show when={props.image.pushed_by}> by {props.image.pushed_by}</Show>
        </span>
        <Show when={props.image.platforms.length}>
          <ul class="cmb-image-list cmb-small" aria-label="Platforms">
            <For each={props.image.platforms}>
              {(p) => (
                <li class="cmb-inline">
                  <span>{platformName(p)}</span>
                  <code class="cmb-muted" title={p.digest}>
                    {shortDigest(p.digest)}
                  </code>
                  <span class="cmb-muted">{formatBytes(p.size_bytes)}</span>
                </li>
              )}
            </For>
          </ul>
        </Show>
        <Show when={claims().length}>
          <void-collapsible>
            <void-collapsible-trigger>Unverified details from the uploader</void-collapsible-trigger>
            <void-collapsible-content>
              <p class="cmb-muted cmb-small">Whoever pushed the image wrote these. Combine has not checked them.</p>
              <dl class="cmb-claims cmb-small">
                <For each={claims()}>
                  {([name, value]) => (
                    <div>
                      <dt>{name}</dt>
                      <dd>{value}</dd>
                    </div>
                  )}
                </For>
              </dl>
            </void-collapsible-content>
          </void-collapsible>
        </Show>
      </void-row-text>
    </void-row>
  );
}

function ImageRepositoryImages(props: { repo: string; of: ImageRepository; receipts?: Receipts; receiptsFailed: boolean }) {
  const [first, { refetch }] = createGet<ContainerImagePage>(() => imagesPath(props.repo, props.of), readImagePage);
  const [more, setMore] = createSignal<ContainerImagePage | null>(null);
  const [loadingMore, setLoadingMore] = createSignal(false);
  const [moreError, setMoreError] = createSignal<unknown>(undefined);
  const images = () => [...(first()?.images ?? []), ...(more()?.images ?? [])];
  const next = () => (more() ?? first())?.next_page_token ?? '';

  const loadMore = async () => {
    if (loadingMore()) return;
    setLoadingMore(true);
    setMoreError(undefined);
    const before = more()?.images ?? [];
    try {
      const page = readImagePage(await api.get<Wire<ContainerImagePage>>(imagesPath(props.repo, props.of, next())));
      setMore({ images: [...before, ...page.images], next_page_token: page.next_page_token });
    } catch (err) {
      setMoreError(() => err);
    } finally {
      setLoadingMore(false);
    }
  };

  return (
    <div data-image-repo={props.of.image_repo_id}>
      <h3>
        <code>{props.of.full_name}</code>
      </h3>
      <Show when={first.loading && !first()}>
        <LoadingRows rows={2} />
      </Show>
      <Show when={first.error}>
        <ErrorState error={first.error} onRetry={() => void refetch()} />
      </Show>
      <Show when={first()}>
        <Show when={images().length} fallback={<EmptyState title="No images" />}>
          <void-rows>
            <For each={images()}>
              {(i) => <ImageRow repo={props.repo} image={i} receipts={props.receipts} receiptsFailed={props.receiptsFailed} />}
            </For>
          </void-rows>
        </Show>
      </Show>
      <Show when={moreError()}>
        <ErrorState error={moreError()} />
      </Show>
      <Show when={next()}>
        <void-button size="sm" disabled={loadingMore()} onClick={() => void loadMore()}>
          Show more images
        </void-button>
      </Show>
    </div>
  );
}

export function ContainerImages(props: { repo: string }) {
  const [repositories, { refetch }] = createGet<ImageRepositoryList>(() => `/repos/${repoPath(props.repo)}/image-repositories`, readImageRepositories);
  // Without a sign-in Factory shows nothing, so there is nothing to say about images either.
  const signedOut = () => repositories.error instanceof APIError && repositories.error.status === 401;
  const [receipts] = createResource(
    () => (repositories()?.repositories.length ? props.repo : null),
    getReceipts,
    (repo) => `build-receipts ${repo}`,
  );
  return (
    <Show when={!signedOut()}>
      <void-section aria-label="Container images">
        <void-section-head>
          <h2>Container images</h2>
        </void-section-head>
        <Show when={repositories.loading && !repositories()}>
          <LoadingRows rows={2} />
        </Show>
        <Show when={repositories.error}>
          <ErrorState error={repositories.error} onRetry={() => void refetch()} />
        </Show>
        <Show when={repositories()}>
          {(list) => (
            <Show when={list().repositories.length} fallback={<EmptyState title="No container images that you can see" />}>
              <For each={list().repositories}>
                {(r) => <ImageRepositoryImages repo={props.repo} of={r} receipts={receipts()} receiptsFailed={!!receipts.error} />}
              </For>
            </Show>
          )}
        </Show>
      </void-section>
    </Show>
  );
}

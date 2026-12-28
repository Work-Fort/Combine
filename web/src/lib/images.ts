// SPDX-License-Identifier: Apache-2.0
// Container images of a repository and the verified receipts of their builds.
// Reads the wire form of workfort.factory.v1 (registry.proto) and
// workfort.combine.v1 (build_receipt.proto); see ./answers.
import { api, qs, repoPath } from '../client';
import type { BuildReceipt, ContainerImage, ContainerImagePage, ImageRepository, ImageRepositoryList, UntrustedClientMetadata } from '../types';
import type { Wire } from './answers';

const IMAGES_PER_PAGE = 20;
const RECEIPTS_PER_PAGE = 200;
/** Receipts are only looked up for so many pages. */
const MAX_RECEIPT_PAGES = 10;

export interface Receipts {
  list: BuildReceipt[];
  /** False if there are more: an image without a receipt here may still have one. */
  complete: boolean;
}

export function readImageRepositories(a: Wire<ImageRepositoryList>): ImageRepositoryList {
  const repositories = (a.repositories ?? []).map((r) => ({
    factory_id: r.factory_id ?? '',
    image_repo_id: r.image_repo_id ?? '',
    namespace_id: r.namespace_id ?? '',
    name: r.name ?? '',
    full_name: r.full_name ?? '',
  }));
  return { repositories };
}

function readImage(a: Wire<ContainerImage>): ContainerImage {
  const claims = a.client_metadata;
  return {
    factory_id: a.factory_id ?? '',
    image_repo_id: a.image_repo_id ?? '',
    namespace_id: a.namespace_id ?? '',
    digest: a.digest ?? '',
    media_type: a.media_type ?? '',
    size_bytes: Number(a.size_bytes ?? 0),
    pushed_at: a.pushed_at,
    pushed_by: a.pushed_by ?? '',
    pull_ref: a.pull_ref ?? '',
    tags: (a.tags ?? []).map((t) => ({ name: t.name ?? '', pull_ref: t.pull_ref ?? '', protected: t.protected ?? false })),
    platforms: (a.platforms ?? []).map((p) => ({
      digest: p.digest ?? '',
      os: p.os ?? '',
      architecture: p.architecture ?? '',
      variant: p.variant ?? '',
      size_bytes: Number(p.size_bytes ?? 0),
    })),
    client_metadata: claims && {
      annotations: (claims.annotations ?? {}) as Record<string, string>,
      labels: (claims.labels ?? {}) as Record<string, string>,
      import_source_ref: claims.import_source_ref,
      import_source_digest: claims.import_source_digest,
    },
  };
}

export function readImagePage(a: Wire<ContainerImagePage>): ContainerImagePage {
  return { images: (a.images ?? []).map(readImage), next_page_token: a.next_page_token ?? '' };
}

function readReceipt(a: Wire<BuildReceipt>): BuildReceipt {
  return {
    receipt_id: a.receipt_id ?? '',
    commit_sha: a.commit_sha ?? '',
    build_job_id: a.build_job_id ?? '',
    attempt: Number(a.attempt ?? 0),
    workflow_ref: a.workflow_ref ?? '',
    workflow_revision: a.workflow_revision ?? '',
    builder_identity: a.builder_identity ?? '',
    factory_id: a.factory_id ?? '',
    image_repo_id: a.image_repo_id ?? '',
    namespace_id: a.namespace_id ?? '',
    digest: a.digest ?? '',
    verified_at: a.verified_at,
  };
}

/** The API path of a page of images. */
export function imagesPath(repo: string, of: ImageRepository, pageToken = ''): string {
  const ids = `${encodeURIComponent(of.factory_id)}/${encodeURIComponent(of.image_repo_id)}`;
  return `/repos/${repoPath(repo)}/image-repositories/${ids}/images${qs({ page_size: IMAGES_PER_PAGE, page_token: pageToken })}`;
}

export async function getReceipts(repo: string): Promise<Receipts> {
  const list: BuildReceipt[] = [];
  let token = '';
  for (let i = 0; i < MAX_RECEIPT_PAGES; i++) {
    const page = await api.get<Wire<{ receipts: BuildReceipt[]; next_page_token: string }>>(
      `/repos/${repoPath(repo)}/build-receipts${qs({ page_size: RECEIPTS_PER_PAGE, page_token: token })}`,
    );
    list.push(...(page.receipts ?? []).map(readReceipt));
    token = page.next_page_token ?? '';
    if (!token) return { list, complete: true };
  }
  return { list, complete: false };
}

/** The receipts for exactly this image. IDs are only unique within one Factory, so all of them count, and names never do. */
export function receiptsOf(image: ContainerImage, all: BuildReceipt[]): BuildReceipt[] {
  return all.filter(
    (r) =>
      r.digest === image.digest &&
      r.factory_id === image.factory_id &&
      r.namespace_id === image.namespace_id &&
      r.image_repo_id === image.image_repo_id,
  );
}

/** What the pusher wrote, as rows to show. */
export function claimRows(m: UntrustedClientMetadata | undefined): [string, string][] {
  if (!m) return [];
  const rows: [string, string][] = [];
  if (m.import_source_ref) rows.push(['Import source', m.import_source_ref]);
  if (m.import_source_digest) rows.push(['Import source digest', m.import_source_digest]);
  return [...rows, ...Object.entries(m.labels), ...Object.entries(m.annotations)];
}

export function platformName(p: { os: string; architecture: string; variant: string }): string {
  return [p.os, p.architecture, p.variant].filter(Boolean).join('/') || 'unknown platform';
}

/** "sha256:0123456789ab" */
export function shortDigest(digest: string): string {
  const [algorithm, hex] = digest.split(':');
  return hex ? `${algorithm}:${hex.slice(0, 12)}` : digest;
}

export function formatBytes(n: number): string {
  if (n < 1000) return `${n} B`;
  let unit = 'B';
  for (const next of ['kB', 'MB', 'GB', 'TB']) {
    if (Math.round(n * 10) / 10 < 1000) break;
    n /= 1000;
    unit = next;
  }
  return `${n.toFixed(1)} ${unit}`;
}

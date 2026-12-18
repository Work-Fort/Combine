// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { APIError, parseErrorBody } from '../src/client';
import { describeError } from '../src/components/common';
import { truncatedFilesNotice } from '../src/lib/format';

const GENERIC = "You don't have access to this. Ask a Combine admin for access.";

describe('describeError 403', () => {
  it.each(['', 'forbidden', 'Forbidden', 'access denied', 'Permission Denied', 'FORBIDDEN.'])('keeps the friendly fallback for %j', (msg) => {
    expect(describeError(new APIError(403, msg))).toEqual({ title: 'Permission denied', detail: GENERIC });
  });

  it.each([
    ['username belongs to another identity: "kazw"', 'username belongs to another identity: "kazw". Ask a Combine admin for help.'],
    ['forbidden: needs repo:forge_admin', 'forbidden: needs repo:forge_admin. Ask a Combine admin for help.'],
    ['write access required.', 'write access required. Ask a Combine admin for help.'],
  ])('surfaces the specific reason %j', (msg, detail) => {
    const d = describeError(new APIError(403, msg));
    expect(d).toEqual({ title: 'Permission denied', detail });
    expect(d.detail.split(msg).length).toBe(2);
  });
});

describe('parseErrorBody', () => {
  it('reads Combine error bodies', () => {
    expect(parseErrorBody('{"error":"username belongs to another identity: \\"kazw\\""}', 'Forbidden')).toEqual({
      message: 'username belongs to another identity: "kazw"',
      code: 'username belongs to another identity: "kazw"',
    });
    expect(parseErrorBody('{"code":"no_merge_base","error":"no merge base"}')).toEqual({ message: 'no merge base', code: 'no_merge_base' });
  });

  it('prefers a specific message over a bare error code', () => {
    expect(parseErrorBody('{"error":"forbidden","message":"needs repo:forge_admin"}', 'Forbidden')).toEqual({
      message: 'needs repo:forge_admin',
      code: 'forbidden',
    });
    expect(parseErrorBody('{"message":"write access required"}')).toEqual({ message: 'write access required', code: undefined });
  });

  it('falls back to plain text and the status text', () => {
    expect(parseErrorBody('  boom\n', 'Internal Server Error')).toEqual({ message: 'boom', code: undefined });
    expect(parseErrorBody('', 'Forbidden')).toEqual({ message: 'Forbidden', code: undefined });
    expect(parseErrorBody('{}', 'Forbidden')).toEqual({ message: 'Forbidden', code: undefined });
  });
});

describe('truncatedFilesNotice', () => {
  it('agrees in number', () => {
    expect(truncatedFilesNotice(1)).toBe('The remaining 1 file exceeds the diff size limit and is not shown.');
    expect(truncatedFilesNotice(3)).toBe('The remaining 3 files exceed the diff size limit and are not shown.');
  });
});

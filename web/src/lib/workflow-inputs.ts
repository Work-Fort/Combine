// SPDX-License-Identifier: Apache-2.0

/** Reads workflow inputs written as one key=value per line, like the CLI's --input flags. Values may hold any character but a line break. */
export function parseInputs(text: string): Record<string, string> | undefined {
  const inputs = new Map<string, string>();
  for (const line of text.split(/\r?\n/)) {
    if (!line.trim()) continue;
    const at = line.indexOf('=');
    const key = line.slice(0, Math.max(at, 0)).trim();
    if (!key) throw new Error(`"${line.trim()}" is not key=value`);
    if (inputs.has(key)) throw new Error(`${key} is given twice`);
    inputs.set(key, line.slice(at + 1));
  }
  return inputs.size ? Object.fromEntries(inputs) : undefined;
}

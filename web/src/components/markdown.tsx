// SPDX-License-Identifier: Apache-2.0
import { createMemo } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { parseMarkdown, type Block, type Inline } from '../lib/markdown';

function inlines(nodes: Inline[]): JSX.Element {
  return nodes.map((n) => {
    switch (n.type) {
      case 'text':
        return n.text;
      case 'code':
        return <code>{n.text}</code>;
      case 'break':
        return <br />;
      case 'strong':
        return <strong>{inlines(n.children)}</strong>;
      case 'em':
        return <em>{inlines(n.children)}</em>;
      case 'del':
        return <del>{inlines(n.children)}</del>;
      case 'link':
        return (
          <a href={n.href} target="_blank" rel="noopener noreferrer">
            {inlines(n.children)}
          </a>
        );
    }
  });
}

/** One level down: the page has its own <h1>. */
function heading(level: number, children: JSX.Element): JSX.Element {
  switch (level) {
    case 1:
      return <h2>{children}</h2>;
    case 2:
      return <h3>{children}</h3>;
    case 3:
      return <h4>{children}</h4>;
    case 4:
      return <h5>{children}</h5>;
    default:
      return <h6>{children}</h6>;
  }
}

function blocks(nodes: Block[], tight = false): JSX.Element {
  return nodes.map((b) => {
    switch (b.type) {
      case 'paragraph':
        return tight ? inlines(b.children) : <p>{inlines(b.children)}</p>;
      case 'heading':
        return heading(b.level, inlines(b.children));
      case 'code':
        return (
          <pre>
            <code>{b.text}</code>
          </pre>
        );
      case 'quote':
        return <blockquote>{blocks(b.children)}</blockquote>;
      case 'rule':
        return <hr />;
      case 'list': {
        const items = b.items.map((item) => <li>{blocks(item, !b.loose)}</li>);
        return b.ordered ? <ol start={b.start}>{items}</ol> : <ul>{items}</ul>;
      }
    }
  });
}

/** A description or comment written in Markdown. `compact` is for comments. */
export function Markdown(props: { text: string; compact?: boolean }) {
  const tree = createMemo(() => parseMarkdown(props.text));
  return <void-prose compact={props.compact}>{blocks(tree())}</void-prose>;
}

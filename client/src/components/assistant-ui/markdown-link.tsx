import type { ComponentPropsWithoutRef } from "react";

import { undoMarkdownEncoding } from "@/components/assistant-ui/markdown-image";

// Anything with a scheme (https:, mailto:, tel:, …), a protocol-relative URL,
// an in-page anchor, a query, or an API URL is already something the browser
// can follow. Everything else is a filesystem path the model wrote.
const PASSTHROUGH = /^([a-z][a-z0-9+.-]*:|\/\/|#|\?|\/api\/)/i;

/**
 * fileHref maps what the model wrote in `[label](…)` onto a URL.
 *
 * send-docs makes `[label](path)` a file attachment on WeCom and Discord. Web
 * renders markdown itself, so the same link used to reach the browser as a
 * bare relative href, resolve against the site origin and 404. Like mediaSrc
 * for images, this does NO path interpretation: the raw path goes to
 * /api/file?path=… and the server makes the single resolve-and-contain call.
 */
export function fileHref(raw: string | undefined): string | undefined {
  if (raw == null) return raw;
  const href = raw.trim();
  if (!href || PASSTHROUGH.test(href)) return raw;
  return `/api/file?path=${encodeURIComponent(undoMarkdownEncoding(href))}`;
}

type Props = ComponentPropsWithoutRef<"a">;

/** MarkdownLink is the `a` renderer for every markdown surface. */
export function MarkdownLink({ href, ...rest }: Props) {
  const resolved = fileHref(href);
  const isFile = resolved !== href;
  return (
    <a
      href={resolved}
      target="_blank"
      rel="noreferrer"
      {...(isFile ? { title: undoMarkdownEncoding(href ?? "") } : {})}
      {...rest}
    />
  );
}

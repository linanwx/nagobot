import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronRight } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/collapsible";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  fetchSession,
  type ApiMessage,
  type SessionDetail,
} from "@/lib/api";
import { cn } from "@/lib/utils";

// Raw session.jsonl inspector, styled after the pre-React dashboard: one card
// per message with a role-colored edge, every persisted field surfaced —
// frontmatter as a key/value grid, reasoning and tool calls collapsible,
// compressed messages toggling between what the bot sees and the original.
//
// The default view is what the session sends to the model: thread.ApplyCompressed
// over the (already sanitized) file. Entries marked heartbeat_trim are dropped,
// `compressed` replaces content, and trimmed reasoning is not shown. The
// "include pre-compression content" box shows the whole file in original form.

const roleEdge: Record<string, string> = {
  user: "border-s-sky-400",
  assistant: "border-s-emerald-400",
  system: "border-s-amber-400",
  tool: "border-s-violet-400",
};

const roleBadge: Record<string, string> = {
  user: "bg-sky-400 text-sky-950",
  assistant: "bg-emerald-400 text-emerald-950",
  system: "bg-amber-400 text-amber-950",
  tool: "bg-violet-400 text-violet-950",
};

function fmtTok(n: number): string {
  return n >= 1000 ? (n / 1000).toFixed(1) + "k" : String(n);
}

function fmtTime(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleString();
}

// Wake payloads are YAML frontmatter + body. One level of nesting is enough:
// the dashboard did the same, and deeper nesting falls back to plain text.
//
// Values can span lines: go-yaml emits multi-line strings (e.g. the wake
// `action` hint) as block scalars (`|-` + indented lines), so a field ends
// only at the next unindented `key:` line — everything in between folds into
// the current value.

// Frontmatter keys are snake_case identifiers at zero indentation; anything
// else (indented hint lines, `1.` list items, backtick code) is value text.
const fmKeyRe = /^([A-Za-z_][A-Za-z0-9_.-]*):\s?(.*)$/;

function foldValue(lines: string[]): string {
  const head = lines[0].trim();
  const rest = lines.slice(1);
  while (rest.length > 0 && rest[rest.length - 1].trim() === "") rest.pop();
  if (rest.length === 0) return head;
  const indent = Math.min(
    ...rest
      .filter((l) => l.trim() !== "")
      .map((l) => l.length - l.trimStart().length),
  );
  const body = rest.map((l) => l.slice(indent)).join("\n");
  // A block-scalar indicator (|, |-, >-, …) carries no content of its own.
  if (/^[|>][+-]?\d?$/.test(head)) return body;
  return head === "" ? body : head + "\n" + body;
}

function splitFrontmatter(
  content: string,
): { fields: [string, string][]; body: string } | null {
  const m = /^---\n([\s\S]*?)\n---\n?/.exec(content);
  if (!m) return null;
  const fields: [string, string][] = [];
  let key: string | null = null;
  let lines: string[] = [];
  const flush = () => {
    if (key != null) fields.push([key, foldValue(lines)]);
  };
  for (const line of m[1].split("\n")) {
    const km = fmKeyRe.exec(line);
    if (km) {
      flush();
      key = km[1];
      lines = [km[2]];
    } else if (key != null) {
      lines.push(line);
    }
  }
  flush();
  if (fields.length === 0) return null;
  return { fields, body: content.slice(m[0].length) };
}

function prettyJSON(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}

function Chip({
  className,
  children,
  title,
  onClick,
}: {
  className?: string;
  children: React.ReactNode;
  title?: string;
  onClick?: () => void;
}) {
  const Tag = onClick ? "button" : "span";
  return (
    <Tag
      type={onClick ? "button" : undefined}
      onClick={onClick}
      title={title}
      className={cn(
        "rounded px-1.5 py-px font-mono text-[10px] leading-4",
        onClick && "cursor-pointer",
        className,
      )}
    >
      {children}
    </Tag>
  );
}

// Long bodies clamp to a preview height; the full text stays in the DOM and a
// click reveals it (the dashboard's msg-body-truncated behavior).
const clampChars = 1200;

function RawText({ text, className }: { text: string; className?: string }) {
  const [expanded, setExpanded] = useState(false);
  const long = text.length > clampChars;
  return (
    <div className={className}>
      <pre
        className={cn(
          "font-mono text-xs leading-relaxed break-words whitespace-pre-wrap",
          long && !expanded && "max-h-48 overflow-hidden",
        )}
      >
        {text}
      </pre>
      {long && (
        <Button
          type="button"
          variant="link"
          size="xs"
          onClick={() => setExpanded((v) => !v)}
          className="text-muted-foreground mt-1 h-auto px-0 py-0.5"
        >
          {expanded ? "collapse" : `expand (${text.length} chars)`}
        </Button>
      )}
    </div>
  );
}

// A fold-away block inside one message card, closed by default.
function RawSection({
  summary,
  children,
}: {
  summary: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <Collapsible className="border-border/50 border-t">
      <CollapsibleTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          className="text-muted-foreground w-full justify-start gap-1 rounded-none px-3 text-[11px] font-normal hover:bg-transparent dark:hover:bg-transparent"
        >
          <ChevronRight className="size-3 transition-transform [[data-state=open]>&]:rotate-90" />
          {summary}
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="px-3 pb-2">{children}</CollapsibleContent>
    </Collapsible>
  );
}

function BodyView({ text }: { text: string }) {
  const fm = splitFrontmatter(text);
  if (!fm) return <RawText text={text} className="px-3 py-2" />;
  // Nested frontmatter: system-sender wakes wrap another frontmatter block.
  const nested = splitFrontmatter(fm.body);
  return (
    <div className="px-3 py-2">
      <FieldGrid fields={fm.fields} />
      {nested ? (
        <>
          <FieldGrid fields={nested.fields} className="mt-2" />
          {nested.body.trim() !== "" && (
            <RawText text={nested.body} className="mt-2" />
          )}
        </>
      ) : (
        fm.body.trim() !== "" && <RawText text={fm.body} className="mt-2" />
      )}
    </div>
  );
}

function FieldGrid({
  fields,
  className,
}: {
  fields: [string, string][];
  className?: string;
}) {
  return (
    <div
      className={cn(
        "grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 font-mono text-[11px]",
        className,
      )}
    >
      {fields.map(([k, v], i) => (
        // Duplicate keys are possible in merged wake payloads; index the key.
        <div key={`${k}-${i}`} className="contents">
          <span className="text-muted-foreground">{k}</span>
          <span className="break-words whitespace-pre-wrap">{v}</span>
        </div>
      ))}
    </div>
  );
}

// Mirrors thread.ApplyCompressed: these entries are not sent to the model.
function sentToModel(m: ApiMessage): boolean {
  return !m.heartbeat_trim;
}

function MessageCard({
  msg,
  index,
  original,
}: {
  msg: ApiMessage;
  index: number;
  original: boolean;
}) {
  // Starts from the dialog-wide choice; the chip flips one card.
  const [showOriginal, setShowOriginal] = useState(original);
  const role = msg.role || "system";
  const showReasoning = showOriginal || !msg.reasoning_trimmed;
  const displayText = msg.compressed && !showOriginal
    ? msg.compressed
    : (msg.content ?? "");

  return (
    <div
      className={cn(
        // shrink-0: cards are flex-column children of a height-capped
        // scroller — without it they compress to slivers instead of
        // overflowing into scroll once the list outgrows the dialog.
        "border-border shrink-0 overflow-hidden rounded-md border border-s-4",
        roleEdge[role] ?? "border-s-border",
        msg.heartbeat_trim && "opacity-60",
      )}
    >
      <div className="flex flex-wrap items-center gap-1.5 px-3 pt-2 pb-1">
        <span className="text-muted-foreground/60 font-mono text-[10px]">
          #{index}
        </span>
        <Chip className={cn("font-semibold", roleBadge[role] ?? "bg-muted")}>
          {role}
        </Chip>
        {msg.timestamp && (
          <span
            className="text-muted-foreground text-[10px]"
            title={msg.timestamp}
          >
            {fmtTime(msg.timestamp)}
          </span>
        )}
        {msg.source && <Chip className="bg-muted">{msg.source}</Chip>}
        {msg.name && (
          <Chip className="bg-violet-500/15 text-violet-700 dark:text-violet-300">
            {msg.name}
          </Chip>
        )}
        {msg.compressed && (
          <Chip
            onClick={() => setShowOriginal((v) => !v)}
            title="Toggle original/compressed view"
            className="bg-violet-500/20 text-violet-700 dark:text-violet-300"
          >
            {showOriginal ? "showing original" : "showing compressed"}
          </Chip>
        )}
        {msg.heartbeat_trim && (
          <Chip className="bg-amber-500/20 text-amber-700 dark:text-amber-300">
            heartbeat-trim
          </Chip>
        )}
        {msg.skip_trim && <Chip className="bg-muted">skip-trim</Chip>}
        {msg.id && (
          <span
            // No fixed cap: the header wraps, so a long id takes its own line
            // and stays readable. min-w-0 keeps truncate as the last resort
            // for an id wider than the whole row.
            className="text-muted-foreground/50 min-w-0 truncate font-mono text-[10px]"
            title={msg.id}
          >
            {msg.id}
          </span>
        )}
        {(msg.tokens ?? 0) > 0 && (
          <Chip className="bg-muted ms-auto" title="context tokens / original tokens">
            {msg.compressed_tokens && msg.compressed_tokens !== msg.tokens
              ? `${fmtTok(msg.compressed_tokens)}/${fmtTok(msg.tokens ?? 0)} tok`
              : `${fmtTok(msg.tokens ?? 0)} tok`}
          </Chip>
        )}
      </div>

      {displayText !== "" && <BodyView text={displayText} />}

      {msg.media && msg.media.length > 0 && (
        <div className="px-3 pb-2">
          {msg.media.map((m) => (
            <div key={m} className="text-muted-foreground font-mono text-[10px] break-all">
              {m}
            </div>
          ))}
        </div>
      )}

      {showReasoning && msg.reasoning_content && (
        <RawSection
          summary={
            <>
              Reasoning
              {(msg.reasoning_tokens ?? 0) > 0 &&
                ` (${fmtTok(msg.reasoning_tokens ?? 0)} tok)`}
              {msg.reasoning_trimmed && (
                <Chip className="bg-amber-500/20 text-amber-700 dark:text-amber-300 ms-1.5">
                  trimmed
                </Chip>
              )}
            </>
          }
        >
          <RawText text={msg.reasoning_content} />
        </RawSection>
      )}

      {showReasoning && msg.reasoning_details != null && (
        <RawSection summary="Reasoning details">
          <RawText text={JSON.stringify(msg.reasoning_details, null, 2)} />
        </RawSection>
      )}

      {msg.tool_calls && msg.tool_calls.length > 0 && (
        <RawSection
          summary={`Tool calls: ${msg.tool_calls
            .map((tc) => tc.function?.name || "unknown")
            .join(", ")}`}
        >
          <div className="flex flex-col gap-2">
            {msg.tool_calls.map((tc, i) => (
              <div key={tc.id ?? i}>
                <div className="font-mono text-[11px] font-semibold">
                  {tc.function?.name || "unknown"}
                  {tc.id && (
                    <span className="text-muted-foreground/60 ms-2 font-normal">
                      {tc.id}
                    </span>
                  )}
                </div>
                {tc.function?.arguments && (
                  <RawText text={prettyJSON(tc.function.arguments)} />
                )}
              </div>
            ))}
          </div>
        </RawSection>
      )}

      {role === "tool" && msg.tool_call_id && (
        <div className="border-border/50 text-muted-foreground/60 border-t px-3 py-1 font-mono text-[10px] break-all">
          call_id: {msg.tool_call_id}
        </div>
      )}
    </div>
  );
}

export function SessionRawDialog({
  sessionKey,
  open,
  onOpenChange,
}: {
  sessionKey: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const { t } = useTranslation();
  const [detail, setDetail] = useState<SessionDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [includeOriginal, setIncludeOriginal] = useState(false);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setDetail(null);
    setError(null);
    fetchSession(sessionKey)
      .then((d) => {
        if (!cancelled) setDetail(d);
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e));
      });
    return () => {
      cancelled = true;
    };
  }, [open, sessionKey]);

  const totalTokens =
    detail?.messages.reduce(
      (sum, m) =>
        sentToModel(m) ? sum + (m.compressed_tokens ?? m.tokens ?? 0) : sum,
      0,
    ) ?? 0;

  // Keep each entry's position in the file, so #n means the same line in
  // both views.
  const shown = (detail?.messages ?? [])
    .map((m, i) => ({ m, i }))
    .filter(({ m }) => includeOriginal || sentToModel(m));

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[85dvh] flex-col sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{t("chat.rawSessionData")}</DialogTitle>
          <DialogDescription className="font-mono text-xs">
            {sessionKey} · session.jsonl
            {detail &&
              ` · ${shown.length}/${detail.messages.length} messages · ~${fmtTok(totalTokens)} tok in context`}
          </DialogDescription>
          <label className="flex w-fit cursor-pointer items-center gap-1.5 text-xs select-none">
            <input
              type="checkbox"
              checked={includeOriginal}
              onChange={(e) => setIncludeOriginal(e.target.checked)}
            />
            {t("chat.includePreCompression")}
          </label>
        </DialogHeader>
        {error ? (
          <div className="text-destructive flex items-center gap-3 text-sm">
            <span>{error}</span>
            <Button size="sm" variant="outline" onClick={() => onOpenChange(false)}>
              Close
            </Button>
          </div>
        ) : detail == null ? (
          <p className="text-muted-foreground text-sm">{t("common.loading")}</p>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto overscroll-contain pe-1">
            {shown.map(({ m, i }) => (
              <MessageCard
                // The view is part of the key so per-card toggles reset
                // when the box changes.
                key={`${m.id || i}-${includeOriginal}`}
                msg={m}
                index={i}
                original={includeOriginal}
              />
            ))}
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

import { useCallback, useMemo } from "react";
import { renderSafeMarkdown } from "../lib/markdown";

interface MarkdownContentProps {
  source: string;
  className?: string;
}

export function MarkdownContent({ source, className }: MarkdownContentProps) {
  const html = useMemo(() => renderSafeMarkdown(source), [source]);

  const handleClick = useCallback((e: React.MouseEvent<HTMLDivElement>) => {
    const target = e.target as HTMLElement | null;
    const btn = target?.closest<HTMLButtonElement>("button[data-copy-code]");
    if (!btn) return;
    const codeEl = btn.closest(".md-codeblock")?.querySelector("pre > code");
    const text = codeEl?.textContent ?? "";
    if (!text) return;
    void navigator.clipboard?.writeText(text).then(() => {
      const prev = btn.textContent;
      btn.textContent = "Copied";
      btn.dataset.copied = "true";
      window.setTimeout(() => {
        btn.textContent = prev || "Copy";
        delete btn.dataset.copied;
      }, 1400);
    });
  }, []);

  return (
    <div
      className={className ? `markdown-body ${className}` : "markdown-body"}
      onClick={handleClick}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
}

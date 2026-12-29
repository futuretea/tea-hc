import { renderSafeMarkdown } from "../lib/markdown";

export function okRender(s: string) {
  return renderSafeMarkdown(s);
}

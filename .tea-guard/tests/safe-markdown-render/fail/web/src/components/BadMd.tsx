import MarkdownIt from "markdown-it";

export function badRender(s: string) {
  return new MarkdownIt().render(s);
}

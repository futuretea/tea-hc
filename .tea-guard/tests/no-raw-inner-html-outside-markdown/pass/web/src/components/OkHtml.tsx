import { MarkdownContent } from "./MarkdownContent";

export function OkHtml({ src }: { src: string }) {
  return <MarkdownContent source={src} />;
}

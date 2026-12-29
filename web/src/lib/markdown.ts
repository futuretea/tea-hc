import MarkdownIt from "markdown-it";

const ALLOWED_URL_SCHEMES = /^(https?:|mailto:)/i;

const md = new MarkdownIt({
  html: false,
  breaks: true,
  linkify: true,
  typographer: false,
});

// Strict link scheme allowlist: blocks javascript:, data:, vbscript:, file:, etc.
md.validateLink = (url: string): boolean => {
  const trimmed = url.trim();
  return ALLOWED_URL_SCHEMES.test(trimmed);
};

const defaultLinkOpen =
  md.renderer.rules.link_open ??
  ((tokens, idx, options, _env, self) => self.renderToken(tokens, idx, options));

md.renderer.rules.link_open = (tokens, idx, options, env, self) => {
  const token = tokens[idx];
  if (token) {
    token.attrSet("target", "_blank");
    token.attrSet("rel", "noopener noreferrer");
  }
  return defaultLinkOpen(tokens, idx, options, env, self);
};

/**
 * Renders untrusted Markdown (assistant replies, plan docs, tool output) to safe HTML.
 * Raw HTML tags are always escaped (never parsed) and non-http(s)/mailto links are stripped.
 */
export function renderSafeMarkdown(source: string): string {
  if (!source) return "";
  return md.render(source);
}

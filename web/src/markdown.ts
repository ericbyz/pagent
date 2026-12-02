// Markdown rendering with sanitization (assistant output is untrusted).
import DOMPurify from "dompurify";
import { marked } from "marked";

marked.setOptions({ gfm: true, breaks: true });

export function renderMarkdown(text: string): string {
  const html = marked.parse(text, { async: false }) as string;
  return DOMPurify.sanitize(html, {
    FORBID_TAGS: ["style", "form", "input", "iframe"],
    FORBID_ATTR: ["style", "onerror", "onload"],
  });
}

export function sanitizeMarkdown(html: string): string {
  return DOMPurify.sanitize(html);
}

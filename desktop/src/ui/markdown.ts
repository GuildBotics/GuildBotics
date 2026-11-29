import DOMPurify from "dompurify";
import { Marked } from "marked";

const SAFE_URL = /^(?:https?:|mailto:|#|\/(?!\/))/i;

// Its own instance: Mermaid adds hooks to the shared one that would undo these.
const purify = DOMPurify(window);
purify.addHook("afterSanitizeAttributes", (node) => {
  for (const attr of ["href", "src"]) {
    const value = node.getAttribute(attr);
    if (value !== null && !SAFE_URL.test(value.trim())) node.removeAttribute(attr);
  }
  if (node.tagName === "A" && node.getAttribute("href")) {
    node.setAttribute("target", "_blank");
    node.setAttribute("rel", "noopener noreferrer nofollow");
  }
});

/** Markdown → sanitized HTML string. Exported for tests. */
export function renderMarkdown(
  source: string,
  decorateLink?: (link: HTMLAnchorElement) => void,
): string {
  // Only the Markdown renderer knows this marker's value. Raw HTML goes through
  // the same sanitizer and cannot supply a checkbox or a matching marker.
  const taskMarker = crypto.getRandomValues(new Uint32Array(4)).join("-");
  const checkedTask = `${taskMarker}-checked`;
  const marked = new Marked({
    gfm: true,
    breaks: false,
    async: false,
    renderer: {
      checkbox({ checked }) {
        return `<span data-markdown-task="${checked ? checkedTask : taskMarker}"></span> `;
      },
      // A Mermaid block stays readable source until the page draws it.
      code({ text, lang }) {
        if (lang?.match(/^\S*/)?.[0] !== "mermaid") return false;
        const escaped = text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
        return `<pre data-mermaid=""><code>${escaped}</code></pre>\n`;
      },
    },
  });
  const html = marked.parse(source) as string;
  const clean = purify.sanitize(html, {
    RETURN_DOM_FRAGMENT: true,
    USE_PROFILES: { html: true },
    FORBID_TAGS: [
      "style",
      "form",
      "input",
      "button",
      "textarea",
      "select",
      "iframe",
      "object",
      "embed",
      "svg",
      "math",
    ],
    FORBID_ATTR: ["style", "class", "id"],
  });
  for (const marker of clean.querySelectorAll("[data-markdown-task]")) {
    const value = marker.getAttribute("data-markdown-task");
    marker.removeAttribute("data-markdown-task");
    if (marker.tagName !== "SPAN" || (value !== taskMarker && value !== checkedTask)) continue;
    const checkbox = document.createElement("input");
    checkbox.type = "checkbox";
    checkbox.disabled = true;
    checkbox.defaultChecked = value === checkedTask;
    marker.replaceWith(checkbox);
  }
  if (decorateLink) clean.querySelectorAll<HTMLAnchorElement>("a").forEach(decorateLink);
  const template = document.createElement("template");
  template.content.append(clean);
  return template.innerHTML;
}

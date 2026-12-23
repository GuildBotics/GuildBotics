import { Modal, useComputedColorScheme } from "@mantine/core";
import { useTranslation } from "react-i18next";
import { renderMarkdown } from "./markdown";
import { useEffect, useMemo, useRef, useState } from "react";

export type MarkdownTranslate = (
  key:
    | "markdown.diagramError"
    | "markdown.diagramSource"
    | "markdown.diagram"
    | "markdown.diagramFullSize"
    | "common.close",
) => string;

/** Render sanitized Markdown, including lazy diagrams. */
export function MarkdownView({
  source,
  decorateLink,
  className,
}: {
  source: string;
  decorateLink?: (link: HTMLAnchorElement) => void;
  className?: string;
}) {
  const { t } = useTranslation("shared");
  const html = useMemo(() => renderMarkdown(source, decorateLink), [source, decorateLink]);
  const ref = useRef<HTMLDivElement>(null);
  // Diagrams take the tokens' colors, which change with the color scheme.
  const scheme = useComputedColorScheme("light");
  const [fullSize, setFullSize] = useState<{ src: string; alt: string; opened: boolean }>();
  useEffect(() => {
    const container = ref.current;
    const blocks = [...(container?.querySelectorAll<HTMLPreElement>("pre[data-mermaid]") ?? [])];
    if (!container || blocks.length === 0) return;
    let cancelled = false;
    void (async () => {
      for (const pre of blocks) {
        if (cancelled) return;
        let image;
        try {
          const { drawDiagram } = await import("./diagram");
          image = await drawDiagram(pre.textContent ?? "", container);
        } catch (e) {
          if (!cancelled)
            showDiagramError(
              pre,
              `${t("markdown.diagramError")}: ${e instanceof Error ? e.message : String(e)}`,
            );
          continue;
        }
        if (!cancelled) showDiagram(pre, image, t);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [html, scheme, t]);
  return (
    <>
      <div
        ref={ref}
        className={["markdown", className].filter(Boolean).join(" ")}
        dangerouslySetInnerHTML={{ __html: html }}
        onClick={(e) => {
          const img = (e.target as Element)
            .closest("button[data-diagram-open]")
            ?.querySelector("img");
          if (img) setFullSize({ src: img.src, alt: img.alt, opened: true });
        }}
      />
      <Modal
        opened={fullSize?.opened ?? false}
        onClose={() => setFullSize((shown) => shown && { ...shown, opened: false })}
        title={fullSize?.alt}
        size="auto"
        closeButtonProps={{ "aria-label": t("common.close") }}
        centered
      >
        {fullSize && <img className="diagram-full-size" src={fullSize.src} alt={fullSize.alt} />}
      </Modal>
    </>
  );
}

// What this code put beside each Mermaid block: the body's own HTML may carry the same data attributes.
const drawnImages = new WeakMap<HTMLPreElement, HTMLImageElement>();
const errorNotes = new WeakMap<HTMLPreElement, HTMLElement>();

/** Puts the drawn diagram in place of its source, which stays one click away. */
function showDiagram(
  pre: HTMLPreElement,
  image: { src: string; alt: string },
  t: MarkdownTranslate,
): void {
  errorNotes.get(pre)?.remove();
  errorNotes.delete(pre);
  let img = drawnImages.get(pre);
  if (!img) {
    img = document.createElement("img");
    const figure = document.createElement("figure");
    figure.dataset.diagram = "";
    const open = document.createElement("button");
    open.type = "button";
    open.dataset.diagramOpen = "";
    open.append(img);
    const details = document.createElement("details");
    const summary = document.createElement("summary");
    summary.className = "disclosure-heading";
    const mark = document.createElement("span");
    mark.className = "disclosure-mark";
    mark.setAttribute("aria-hidden", "true");
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("width", "14");
    svg.setAttribute("height", "14");
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.setAttribute("d", "m9 18 6-6-6-6");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "2");
    path.setAttribute("stroke-linecap", "round");
    path.setAttribute("stroke-linejoin", "round");
    svg.append(path);
    mark.append(svg);
    summary.append(mark, t("markdown.diagramSource"));
    pre.replaceWith(figure);
    details.append(summary, pre);
    figure.append(open, details);
    drawnImages.set(pre, img);
  }
  img.src = image.src;
  img.alt = image.alt || t("markdown.diagram");
  img.parentElement!.title = `${t("markdown.diagramFullSize")}: ${img.alt}`;
}

/** Leaves the source in view, with what Mermaid said about it (announced once, not at each redraw). */
function showDiagramError(pre: HTMLPreElement, message: string): void {
  let note = errorNotes.get(pre);
  if (!note) {
    note = document.createElement("p");
    note.dataset.diagramError = "";
    note.setAttribute("role", "alert");
    pre.before(note);
    errorNotes.set(pre, note);
  }
  if (note.textContent !== message) note.textContent = message;
}

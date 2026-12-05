// Draws a Mermaid diagram as an image. An SVG shown through <img> runs no
// script, loads nothing, and keeps its styles to itself, so the diagram needs
// none of the limits on Markdown's HTML relaxed. Loaded only by pages that
// have a diagram.

import mermaid from "mermaid";

/** Below this, a Gantt chart's date ticks overlap; a wider chart scales down and opens full size. */
const GANTT_WIDTH = 800;

const SERIES = [
  "--color-series-1",
  "--color-series-2",
  "--color-series-3",
  "--color-series-4",
  "--color-series-5",
  "--color-series-6",
] as const;

const TOKENS = [
  "--color-text-main",
  "--color-text-muted",
  "--color-bg-panel",
  "--color-bg-panel-subtle",
  "--color-brand",
  "--color-brand-bg-subtle",
  "--color-info-bg",
  "--color-series-text",
  ...SERIES,
] as const;

let drawn = 0;
// Mermaid's configuration is global and read again during a draw, so draws take turns.
let previous: Promise<unknown> = Promise.resolve();

/**
 * The diagram as a data: URL, and its accessible title and description if the
 * source gives them. Its colors are the design tokens where it appears, as
 * colors: an image cannot read the page's CSS variables.
 */
export function drawDiagram(
  source: string,
  where: HTMLElement,
): Promise<{ src: string; alt: string }> {
  const turn = previous.then(() => draw(source, where));
  previous = turn.catch(() => undefined);
  return turn;
}

async function draw(source: string, where: HTMLElement): Promise<{ src: string; alt: string }> {
  const { colors: c, supplementSize } = diagramTokens(where);
  // Mermaid reserves twelve slots. Chart labels and the indexed pie legend also distinguish repeated colors.
  const series = Array.from({ length: 12 }, (_, i) => c[SERIES[i % SERIES.length]!]);
  const seriesText = c["--color-series-text"];
  mermaid.initialize({
    startOnLoad: false,
    securityLevel: "strict",
    // SVG text labels: HTML labels are foreignObject, which an image may not draw.
    htmlLabels: false,
    theme: "base",
    // The tokens are already the color scheme's; Mermaid's darkMode would darken them again.
    themeVariables: {
      background: c["--color-bg-panel"],
      primaryColor: c["--color-brand-bg-subtle"],
      primaryBorderColor: c["--color-brand"],
      primaryTextColor: c["--color-text-main"],
      secondaryColor: c["--color-info-bg"],
      tertiaryColor: c["--color-bg-panel-subtle"],
      lineColor: c["--color-text-muted"],
      textColor: c["--color-text-main"],
      ...Object.fromEntries(
        series.flatMap((color, i) => [
          [`pie${i + 1}`, color],
          [`cScale${i}`, color],
          [`cScaleLabel${i}`, seriesText],
        ]),
      ),
      scaleLabelColor: seriesText,
      pieOpacity: 1,
      pieStrokeColor: c["--color-bg-panel"],
      pieSectionTextColor: seriesText,
      pieTitleTextColor: c["--color-text-main"],
      pieLegendTextColor: c["--color-text-main"],
    },
    // A Gantt chart spans the width of where it is drawn, which is off screen.
    gantt: { useWidth: Math.max(where.clientWidth, GANTT_WIDTH) },
  });
  const id = `branvil-diagram-${++drawn}`;
  let rendered;
  try {
    rendered = await mermaid.render(id, source);
  } finally {
    // A failed render leaves its drawing area at the end of the page.
    document.getElementById(`d${id}`)?.remove();
  }
  if (rendered.diagramType === "pie") {
    const { db } = await mermaid.mermaidAPI.getDiagramFromText(source);
    if ("getSections" in db && typeof db.getSections === "function") {
      const sections: ReadonlyMap<string, number> = db.getSections();
      return svgImage(rendered.svg, {
        values: [...sections.values()],
        text: seriesText,
        fontSize: supplementSize,
      });
    }
  }
  return svgImage(rendered.svg);
}

/** Mermaid's SVG as an image. Mermaid writes it as HTML (`&nbsp;`, …), which an XML parser refuses. */
export function svgImage(
  svg: string,
  pie?: { values: readonly number[]; text: string; fontSize: string },
): { src: string; alt: string } {
  const root = new DOMParser().parseFromString(svg, "text/html").querySelector("svg")!;
  if (pie) labelPie(root, pie.values, pie.text, pie.fontSize);
  // An image needs its own size: Mermaid's SVG fills its container.
  const [, , width, height] = (root.getAttribute("viewBox") ?? "").split(/[\s,]+/).map(Number);
  if (width && height) {
    root.setAttribute("width", String(width));
    root.setAttribute("height", String(height));
    root.removeAttribute("style");
  }
  const alt = [root.querySelector(":scope > title"), root.querySelector(":scope > desc")]
    .map((e) => e?.textContent?.trim())
    .filter(Boolean)
    .join(": ");
  return {
    src: `data:image/svg+xml;charset=utf-8,${encodeURIComponent(new XMLSerializer().serializeToString(root))}`,
    alt,
  };
}

/** Match slice labels and legend entries by number, including pies with repeated colors. */
function labelPie(root: SVGSVGElement, values: readonly number[], text: string, fontSize: string) {
  const legend = root.querySelectorAll(".legend");
  const slices = root.querySelectorAll("text.slice");
  const total = values.reduce((sum, value) => sum + value, 0);
  // Mermaid omits slices below 1%, while keeping their entries in the legend.
  const visible = values.flatMap((value, index) => (value / total >= 0.01 ? [index] : []));
  if (legend.length !== values.length || slices.length !== visible.length) return;

  legend.forEach((entry, index) => {
    const key = root.ownerDocument.createElementNS(root.namespaceURI, "text");
    key.setAttribute("x", "9");
    key.setAttribute("y", "9");
    key.setAttribute("text-anchor", "middle");
    key.setAttribute("dominant-baseline", "central");
    key.setAttribute("style", `fill: ${text}; font-size: ${fontSize}`);
    key.textContent = String(index + 1);
    entry.append(key);
  });
  slices.forEach((label, index) => {
    label.textContent = `${visible[index]! + 1} · ${label.textContent}`;
  });
}

/** Resolve tokens to values the SVG can use outside the page's stylesheet. */
function diagramTokens(where: HTMLElement) {
  const probe = where.appendChild(document.createElement("span"));
  probe.style.fontSize = "var(--mantine-font-size-xs)";
  const supplementSize = getComputedStyle(probe).fontSize;
  const pixel = document.createElement("canvas").getContext("2d", { willReadFrequently: true })!;
  const colors = Object.fromEntries(
    TOKENS.map((token) => {
      probe.style.color = `var(${token})`;
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = getComputedStyle(probe).color;
      pixel.fillRect(0, 0, 1, 1);
      const [r, g, b] = pixel.getImageData(0, 0, 1, 1).data;
      return [token, `#${[r, g, b].map((v) => v!.toString(16).padStart(2, "0")).join("")}`];
    }),
  ) as Record<(typeof TOKENS)[number], string>;
  probe.remove();
  return { colors, supplementSize };
}

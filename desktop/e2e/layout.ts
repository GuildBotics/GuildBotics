import { expect, type Locator } from "@playwright/test";

// Use the rendered V, including CSS rotations on ancestors, in screen coordinates.
export async function expectDisclosure(button: Locator, panel: Locator, open: boolean) {
  await expect(button).toHaveAttribute("aria-expanded", String(open));
  await expect(panel).toBeVisible({ visible: open });
  const frame = button.locator(".disclosure-mark");
  await expect(frame).toHaveCSS("width", "22px");
  await expect(frame).toHaveCSS("height", "22px");
  await expect(frame.locator("svg")).toHaveCSS("width", "14px");
  await expect(frame.locator("svg")).toHaveCSS("height", "14px");
  const mark = button.locator("svg :is(path,polyline)");
  await expect(mark).toBeVisible();
  await expect
    .poll(
      () =>
        mark.evaluate((node: SVGGeometryElement) => {
          const point = (fraction: number) =>
            node
              .getPointAtLength(node.getTotalLength() * fraction)
              .matrixTransform(node.getScreenCTM()!);
          // A filled chevron traces both sides of the V back to its start.
          const start = point(0);
          const closed = Math.hypot(start.x - point(1).x, start.y - point(1).y) < 0.1;
          const end = point(closed ? 0.5 : 1);
          const tip = point(closed ? 0.25 : 0.5);
          const dx = tip.x - (start.x + end.x) / 2;
          const dy = tip.y - (start.y + end.y) / 2;
          if (Math.abs(dx) > 4 * Math.abs(dy)) return dx > 0 ? "right" : "left";
          if (Math.abs(dy) > 4 * Math.abs(dx)) return dy > 0 ? "down" : "up";
          return "indeterminate";
        }),
      { message: `Disclosure direction: ${button}` },
    )
    .toBe(open ? "down" : "right");
}

// Measure only the page and its main scroller. Tables can scroll inside it.
export function layoutProblems(workspace: Locator) {
  return workspace.evaluate((root) => {
    const problems: string[] = [];
    for (const area of [document.documentElement, root]) {
      if (area.scrollWidth > area.clientWidth)
        problems.push(
          `horizontal overflow ${area.localName}.${area.className}: ${area.scrollWidth} > ${area.clientWidth}px`,
        );
    }
    const dialog = Array.from(
      document.querySelectorAll('dialog[open], [role="dialog"][aria-modal="true"]'),
    )
      .filter((el) => el.checkVisibility({ visibilityProperty: true }))
      .at(-1);
    const scope = dialog ?? root;
    const bounds = scope.getBoundingClientRect();
    // A scrolled row can pass behind a pinned heading. Its own controls and
    // fixed overlays still need the same hit test as the rest of the page.
    function behindHeading(hit: Element, control: Element, x: number, y: number) {
      if (!scope.contains(hit) || scope.scrollTop <= 0) return false;
      let pinned = false;
      for (let el: Element | null = hit; el && el !== scope; el = el.parentElement) {
        const style = getComputedStyle(el);
        if (style.position === "fixed") return false;
        if (style.position !== "sticky" || style.top === "auto") continue;
        if (el.contains(control)) return false;
        const rect = el.getBoundingClientRect();
        const inset = parseFloat(getComputedStyle(scope).paddingTop) + parseFloat(style.top);
        pinned ||=
          Math.abs(rect.top - bounds.top - scope.clientTop - inset) < 1 &&
          x >= rect.left &&
          x < rect.right &&
          y >= rect.top &&
          y < rect.bottom;
      }
      return pinned;
    }
    for (const control of scope.querySelectorAll(
      "button:enabled,input:enabled,textarea:enabled,select:enabled",
    )) {
      if (
        !control.checkVisibility({ opacityProperty: true, visibilityProperty: true }) ||
        control.closest('[inert],[aria-disabled="true"],[aria-hidden="true"]')
      )
        continue;
      const rect = control.getBoundingClientRect();
      const x = rect.left + rect.width / 2,
        y = rect.top + rect.height / 2;
      if (
        !rect.width ||
        !rect.height ||
        x < bounds.left ||
        x >= bounds.right ||
        y < bounds.top ||
        y >= bounds.bottom ||
        x >= innerWidth ||
        y >= innerHeight ||
        x < 0 ||
        y < 0
      )
        continue;
      const hit = document.elementFromPoint(x, y);
      // Chromium can round a fractional center at the viewport edge out of bounds.
      if (!hit) continue;
      if (!control.contains(hit) && hit.closest("label")?.control !== control) {
        if (behindHeading(hit, control, x, y)) continue;
        const name =
          control.getAttribute("aria-label") ||
          control.id ||
          control.textContent?.trim().slice(0, 40);
        problems.push(
          `blocked ${control.localName} ${name} at ${x},${y} by ${hit.localName}.${hit.className}`,
        );
      }
    }
    return problems;
  });
}

export async function expectLayout(workspace: Locator) {
  await expect
    .poll(() => layoutProblems(workspace), {
      message: `Expected no overflow or blocked controls in ${workspace}`,
    })
    .toEqual([]);
}

export async function expectPinned(workspace: Locator, heading: Locator, save: Locator) {
  await expect(save).toBeVisible();
  const top = await workspace.evaluate((root) => {
    root.scrollTo({ top: root.scrollHeight, behavior: "instant" });
    return root.getBoundingClientRect().top + root.clientTop;
  });
  await expect
    .poll(() => workspace.evaluate((root) => root.scrollTop), { message: `Scroll ${workspace}` })
    .toBeGreaterThan(0);
  await expect
    .poll(
      () =>
        heading.evaluate((header, edge) => {
          const gap = header.getBoundingClientRect().top - edge;
          return {
            gap: Math.round(gap),
            position: getComputedStyle(header).position,
            background: getComputedStyle(header).backgroundColor,
          };
        }, top),
      { message: `Pinned heading ${heading} at scrollport top (px)` },
    )
    .toEqual({ gap: 0, position: "sticky", background: expect.not.stringMatching(/^rgba\(/) });
  await expect(save).toBeInViewport({ ratio: 1 });
  await save.click({ trial: true });
}

export async function expectBelowHeading(
  destination: Locator,
  heading: Locator,
  maxGap = Infinity,
) {
  await expect(destination).toBeInViewport();
  await expect
    .poll(
      async () => {
        const [target, header] = await Promise.all([
          destination.boundingBox(),
          heading.boundingBox(),
        ]);
        if (!target || !header) return "missing";
        const gap = target.y - header.y - header.height;
        return gap >= 0 && gap <= maxGap ? "visible" : gap;
      },
      { message: `Expected ${destination} 0–${maxGap}px below ${heading}` },
    )
    .toBe("visible");
}

// Fit the closed list, so opening the row introduces a vertical scrollbar.
export async function expectStableExpansion(button: Locator, landmarks: Locator) {
  const page = button.page();
  const viewport = page.viewportSize()!;
  const workspace = page.locator(".workspace");
  const card = workspace.locator(".mantine-Card-root").first();
  const height = await card.evaluate((node) => Math.ceil(node.getBoundingClientRect().bottom) + 25);
  await page.setViewportSize({ ...viewport, height });
  const overflow = () => workspace.evaluate((node) => node.scrollHeight - node.clientHeight);
  const positions = () =>
    card
      .or(button)
      .or(landmarks)
      .evaluateAll((nodes) =>
        nodes.map((node) => {
          const { x, y, width } = node.getBoundingClientRect();
          return [x, y, width];
        }),
      );
  expect(await overflow()).toBe(0);
  const closed = await positions();
  await button.click();
  expect(await overflow()).toBeGreaterThan(0);
  expect(await positions()).toEqual(closed);
  await workspace.evaluate((node) => {
    node.scrollTop = node.scrollHeight;
  });
  await button.press("Enter");
  expect(await overflow()).toBe(0);
  expect(await positions()).toEqual(closed);
  await page.setViewportSize(viewport);
}

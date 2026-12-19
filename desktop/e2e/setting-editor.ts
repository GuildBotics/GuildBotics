import { expect, type Locator } from "@playwright/test";

export async function expectEditorAligned(editor: Locator, label: Locator) {
  await expect(editor).toBeVisible();
  await expect(label).toBeVisible();
  // Measure the text or avatar inside the label, excluding its padding.
  const left = await label.evaluate((element) => {
    const range = document.createRange();
    range.selectNodeContents(element);
    return range.getBoundingClientRect().x;
  });
  expect((await editor.boundingBox())!.x).toBeCloseTo(left, 1);
}

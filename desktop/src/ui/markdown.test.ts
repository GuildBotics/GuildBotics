import { describe, expect, it } from "vitest";
import { renderMarkdown } from "./markdown";

describe("shared Markdown rendering", () => {
  it("preserves GFM and Mermaid source while excluding executable HTML", () => {
    const html = renderMarkdown(
      "# Heading\n\n**bold** and `inline`\n\n```mermaid\ngraph TD; A[<b>a</b>]-->B\n```\n\n```ts\nconst x = 1;\n```\n\n<script>alert(1)</script>\n\n[x](javascript:alert(1))",
    );
    expect(html).toContain("<h1>Heading</h1>");
    expect(html).toContain("<strong>bold</strong>");
    const body = document.createElement("div");
    body.innerHTML = html;
    expect(body.querySelector("p code")).toHaveTextContent("inline");
    expect(body.querySelector("pre[data-mermaid] code")).toHaveTextContent(
      "graph TD; A[<b>a</b>]-->B",
    );
    expect(body.querySelector("pre:not([data-mermaid]) code")).toHaveTextContent("const x = 1;");
    expect(body.querySelector("b")).toBeNull();
    expect(html).not.toMatch(/<script|javascript:/);
  });

  it.each([
    ["tight", "- [x] Completed\n- [ ] Remaining"],
    ["nested in ordered items", "1. Steps\n   - [x] Completed\n   - [ ] Remaining"],
    ["loose and ordered", "1. [x] Completed\n\n2. [ ] Remaining"],
  ])("renders %s task lists with disabled checkboxes", (_, source) => {
    const element = document.createElement("div");
    element.innerHTML = renderMarkdown(source);
    const checkboxes = [...element.querySelectorAll<HTMLInputElement>("li input")];
    expect(checkboxes.map(({ type, disabled, checked }) => [type, disabled, checked])).toEqual([
      ["checkbox", true, true],
      ["checkbox", true, false],
    ]);
    expect(checkboxes.map((checkbox) => checkbox.nextSibling?.textContent)).toEqual([
      " Completed",
      " Remaining",
    ]);
  });

  it("only creates checkboxes from Markdown task syntax", () => {
    const element = document.createElement("div");
    element.innerHTML = renderMarkdown(
      [
        "- [x] Real task",
        '- <input type="checkbox" checked disabled> Raw input',
        '- <span data-markdown-task="true"></span> Raw marker',
        '<form><button onclick="alert(1)">Send</button><input></form>',
        '<p id="x" class="task" style="color:red" onclick="alert(2)">Text</p>',
      ].join("\n\n"),
    );
    expect(element.querySelectorAll("input")).toHaveLength(1);
    expect(element.querySelector("input")).toBeChecked();
    expect(
      element.querySelector(
        "form, button, [onclick], [id], [class], [style], [data-markdown-task]",
      ),
    ).toBeNull();
  });

  it("preserves the structure of nested block quotes and their contents", () => {
    const element = document.createElement("div");
    element.innerHTML = renderMarkdown(
      "> Quoted paragraph\n>\n> > - Quoted list\n> >\n> > ```\n> > code\n> > ```\n\nOutside",
    );
    expect(element.querySelector("blockquote > p")).toHaveTextContent("Quoted paragraph");
    expect(element.querySelector("blockquote > blockquote ul > li")).toHaveTextContent(
      "Quoted list",
    );
    expect(element.querySelector("blockquote > blockquote pre > code")).toHaveTextContent("code");
    expect(element.querySelector(":scope > p")).toHaveTextContent("Outside");
  });

  it.each(["https://example.com", "mailto:a@example.com", "/files/image.png", "#heading"])(
    "allows %s",
    (url) => {
      const element = document.createElement("div");
      element.innerHTML = renderMarkdown(`[link](${url})`);
      const link = element.querySelector("a")!;
      expect(link.getAttribute("href")).toBe(url);
      expect(link.rel).toBe("noopener noreferrer nofollow");
    },
  );

  it.each(["//external.example/x", "data:text/html,bad", "file:///etc/passwd"])(
    "removes %s",
    (url) => {
      expect(renderMarkdown(`<img src="${url}"><a href="${url}">link</a>`)).not.toContain(url);
    },
  );
});

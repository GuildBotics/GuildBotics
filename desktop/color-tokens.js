import { ident, lexer, tokenize, tokenTypes } from "@eslint/css-tree";
import path from "node:path";

const colorFunctions = new Set([
  "rgb",
  "rgba",
  "hsl",
  "hsla",
  "hwb",
  "lab",
  "lch",
  "oklab",
  "oklch",
  "color",
  "device-cmyk",
]);
const allowedKeywords = new Set(["transparent", "currentcolor", "inherit"]);
const mantinePalette =
  /^(dark|gray|red|pink|grape|violet|indigo|blue|cyan|teal|green|lime|yellow|orange)(\.\d+)?$/i;
const mantineColorVariable = /^--mantine-(?:primary-)?color-/;
const isPaletteVariable = (name) =>
  name.startsWith("--literal-") || mantineColorVariable.test(name);
const hexColor = /^#(?:[\da-f]{3}|[\da-f]{4}|[\da-f]{6}|[\da-f]{8})$/i;
const colorProperty =
  /^(?:c|bg|fill|stroke|caret|outline|background|boxShadow|textShadow|border(?:Top|Right|Bottom|Left|Block|Inline)?|.*color(?:s|(?:hover|focus|active|disabled))?|--.+)$/i;

function forbiddenColor(value, colorContext) {
  let found = false;
  tokenize(value, (type, start, end) => {
    if (found) return;
    const token = value.slice(start, end);
    if (type === tokenTypes.Ident) {
      const name = ident.decode(token);
      const keyword = name.toLowerCase();
      found =
        isPaletteVariable(name) ||
        (colorContext &&
          !allowedKeywords.has(keyword) &&
          Boolean(lexer.matchType("color", keyword).matched));
    } else if (type === tokenTypes.Hash) {
      const hash = "#" + ident.decode(token.slice(1));
      // A bare decimal hash in prose may be a ticket reference.
      found = hexColor.test(hash) && (colorContext || /[a-f]/i.test(hash));
    } else if (type === tokenTypes.Function) {
      found = colorFunctions.has(ident.decode(token.slice(0, -1)).toLowerCase());
    }
  });
  return found;
}

const functionNodes = new Set([
  "FunctionDeclaration",
  "FunctionExpression",
  "ArrowFunctionExpression",
]);

function returnsColor(fn) {
  const binding = fn.parent;
  const name =
    binding.type === "VariableDeclarator"
      ? binding.id.name
      : ["Property", "MethodDefinition"].includes(binding.type)
        ? (binding.key.name ?? binding.key.value)
        : undefined;
  return colorProperty.test(fn.id?.name) || colorProperty.test(name);
}

function isColorExpression(node) {
  for (let child = node, parent = node.parent; parent; child = parent, parent = parent.parent) {
    switch (parent.type) {
      case "JSXExpressionContainer":
      case "TSAsExpression":
      case "TSNonNullExpression":
      case "TSSatisfiesExpression":
      case "LogicalExpression":
      case "ArrayExpression":
      case "ObjectExpression":
        break;
      case "ConditionalExpression":
        if (parent.test === child) return false;
        break;
      case "JSXAttribute":
        return colorProperty.test(parent.name.name);
      case "MemberExpression":
        if (child !== parent.object) return false;
        break;
      case "Property": {
        if (child !== parent.value) return false;
        const name = parent.key.name ?? parent.key.value;
        if (colorProperty.test(name)) return true;
        // A record that declares its own color can also have display metadata.
        if (
          (name === "label" || name === "title") &&
          parent.parent.properties.some(
            (sibling) =>
              sibling.type === "Property" &&
              !sibling.computed &&
              (sibling.key.name ?? sibling.key.value) === "color",
          )
        ) {
          return false;
        }
        break;
      }
      case "VariableDeclarator":
        return child === parent.init && colorProperty.test(parent.id.name);
      case "ArrowFunctionExpression":
        return child === parent.body && returnsColor(parent);
      case "ReturnStatement": {
        let fn = parent.parent;
        while (fn && !functionNodes.has(fn.type)) fn = fn.parent;
        return fn ? returnsColor(fn) : false;
      }
      case "AssignmentExpression":
        return (
          child === parent.right &&
          colorProperty.test(parent.left.name ?? parent.left.property?.name)
        );
      default:
        return false;
    }
  }
  return false;
}

export const colorTokens = {
  rules: {
    "use-semantic-color": {
      meta: {
        type: "problem",
        messages: { color: "Use a semantic color token from src/styles.css or a semantic tone." },
      },
      create(context) {
        const { sourceCode, filename } = context;
        const report = (node) => context.report({ node, messageId: "color" });
        if (filename.endsWith(".css")) {
          const tokenFile = filename === path.join(import.meta.dirname, "src/styles.css");
          return {
            Declaration(node) {
              const block = sourceCode.getParent(node);
              const rule = sourceCode.getParent(block);
              const selector = rule?.type === "Rule" ? sourceCode.getText(rule.prelude) : "";
              const tokenDefinition =
                tokenFile &&
                /^:root(?:\[data-mantine-color-scheme=["']?(?:light|dark)["']?\])?$/.test(
                  selector,
                ) &&
                /^(?:--literal-|--color-|--shadow-)/.test(node.property);
              const value = sourceCode.getText(node.value);
              if (
                !tokenDefinition &&
                (isPaletteVariable(ident.decode(node.property)) || forbiddenColor(value, true))
              ) {
                report(node);
              }
            },
          };
        }

        const themeFile = filename === path.join(import.meta.dirname, "src/ui/theme.ts");
        const check = (node, value) => {
          if (typeof value !== "string") return;
          const parent = node.parent;
          if (themeFile && parent.type === "Property") {
            // These keys name Mantine's variables. Their values are still checked.
            if (parent.key === node && mantineColorVariable.test(value)) return;
            if (parent.key.name === "primaryColor" && value === "teal") return;
          }
          const colorContext = isColorExpression(node);
          if (
            (colorContext && mantinePalette.test(value.trim())) ||
            forbiddenColor(value, colorContext)
          ) {
            report(node);
          }
        };
        return {
          Literal: (node) => check(node, node.value),
          TemplateLiteral: (node) =>
            check(node, node.quasis.map(({ value }) => value.cooked ?? value.raw).join(" ")),
          Identifier(node) {
            if (!isColorExpression(node)) return;
            // Catch literal color names passed through a local constant.
            let scope = sourceCode.getScope(node);
            while (scope && !scope.set.has(node.name)) scope = scope.upper;
            const definition = scope?.set.get(node.name)?.defs[0];
            const initial = definition?.node.init;
            if (
              definition?.parent?.kind === "const" &&
              initial?.type === "Literal" &&
              typeof initial.value === "string" &&
              !isColorExpression(initial) &&
              (mantinePalette.test(initial.value.trim()) || forbiddenColor(initial.value, true)) &&
              !forbiddenColor(initial.value, false)
            ) {
              report(node);
            }
          },
        };
      },
    },
  },
};

import {
  Accordion,
  ActionIcon,
  Alert,
  Anchor,
  Avatar,
  Badge,
  Button,
  Card,
  Chip,
  Code,
  Combobox,
  Input,
  Menu,
  Notification,
  Overlay,
  Pill,
  Tabs,
  Text,
  ThemeIcon,
  Tooltip,
  createTheme,
  defaultVariantColorsResolver,
  rem,
  type CSSVariablesResolver,
} from "@mantine/core";

import { comboboxThemeComponents } from "./comboboxTheme";

/**
 * Colours with a semantic token set in `styles.css` (`--color-<tone>`,
 * `-bg`, `-border`, `-text`).
 *
 * Mantine does not put the `color` prop on the element as an attribute, so a
 * stylesheet cannot select by colour. Every colour-dependent look is decided
 * here, through the CSS variables and styles Mantine applies to the element
 * itself.
 */
const TONES = ["success", "warning", "danger", "info"] as const;

const toneOf = (color: string | undefined) => TONES.find((tone) => tone === color);

const badgeColors = (background: string, text: string, border: string) => ({
  "--badge-bg": background,
  "--badge-color": text,
  "--badge-bd": `1px solid ${border}`,
});

const toneBadge = (tone: (typeof TONES)[number]) =>
  badgeColors(
    `var(--color-${tone}-bg)`,
    `var(--color-${tone}-text)`,
    `var(--color-${tone}-border)`,
  );

// Neutral and info badges label things rather than report a state, so they stay quiet.
const BADGE_COLORS: Record<string, ReturnType<typeof badgeColors>> = {
  neutral: badgeColors(
    "var(--color-bg-hover)",
    "var(--color-text-subtle)",
    "var(--color-border-subtle)",
  ),
  info: badgeColors(
    "var(--color-bg-hover-subtle)",
    "var(--color-text-subtle)",
    "var(--color-border-subtle)",
  ),
  success: toneBadge("success"),
  warning: toneBadge("warning"),
  danger: toneBadge("danger"),
};

const OUTLINE_BADGE = badgeColors("transparent", "var(--color-text-muted)", "var(--color-border)");

// Mantine shares some palette steps across components. The components below
// override those steps locally when their purposes call for different tokens.
const mantineColors = {
  "--mantine-color-body": "var(--color-bg-panel)",
  "--mantine-color-text": "var(--color-text-main)",
  "--mantine-color-default": "var(--color-bg-panel)",
  "--mantine-color-default-color": "var(--color-text-main)",
  "--mantine-color-default-hover": "var(--color-bg-hover)",
  "--mantine-color-default-border": "var(--color-control-border-subtle)",
  "--mantine-color-disabled": "var(--color-bg-muted)",
  "--mantine-color-disabled-color": "var(--color-text-muted)",
  "--mantine-color-disabled-border": "var(--color-control-border-subtle)",
  "--mantine-color-white": "var(--color-on-primary)",
  "--mantine-color-black": "var(--color-text-main)",
  "--mantine-color-gray-0": "var(--color-bg-panel-subtle)",
  "--mantine-color-gray-1": "var(--color-bg-panel-subtle)",
  "--mantine-color-gray-2": "var(--color-control-border-subtle)",
  "--mantine-color-gray-3": "var(--color-border)",
  "--mantine-color-gray-4": "var(--color-control-border-subtle)",
  "--mantine-color-gray-5": "var(--color-text-muted)",
  "--mantine-color-gray-6": "var(--color-text-subtle)",
  "--mantine-color-gray-7": "var(--color-text-subtle)",
  "--mantine-color-gray-8": "var(--color-text-main)",
  "--mantine-color-gray-9": "var(--color-text-main)",
  "--mantine-color-dark-0": "var(--color-text-main)",
  "--mantine-color-dark-1": "var(--color-text-subtle)",
  "--mantine-color-dark-2": "var(--color-text-muted)",
  "--mantine-color-dark-3": "var(--color-text-muted)",
  "--mantine-color-dark-4": "var(--color-control-border-subtle)",
  "--mantine-color-dark-5": "var(--color-bg-panel)",
  "--mantine-color-dark-6": "var(--color-bg-panel)",
  "--mantine-color-dark-7": "var(--color-bg-panel)",
  "--mantine-color-dark-8": "var(--color-bg-panel-subtle)",
  "--mantine-color-dark-9": "var(--color-bg-base)",
  "--mantine-color-blue-filled": "var(--color-brand)",
  "--mantine-color-dimmed": "var(--color-text-muted)",
  "--mantine-color-placeholder": "var(--color-text-muted)",
  "--mantine-color-anchor": "var(--color-link)",
  "--mantine-color-teal-filled": "var(--color-primary-fill)",
  "--mantine-color-teal-filled-hover": "var(--color-primary-fill-hover)",
  "--mantine-color-teal-6": "var(--color-brand)",
  "--mantine-color-teal-8": "var(--color-primary-fill)",
  "--mantine-color-teal-light": "var(--color-brand-bg-subtle)",
  "--mantine-color-teal-light-hover": "var(--color-bg-hover)",
  "--mantine-color-teal-light-color": "var(--color-brand)",
  "--mantine-color-teal-text": "var(--color-brand)",
  "--mantine-color-teal-outline": "var(--color-brand)",
  "--mantine-color-error": "var(--color-danger-text)",
  "--mantine-color-success": "var(--color-success-text)",
};

export const cssVariablesResolver: CSSVariablesResolver = () => ({
  variables: {},
  light: mantineColors,
  dark: mantineColors,
});

const nearShadow = `0 ${rem(1)} ${rem(3)} var(--color-shadow-near)`;
function elevatedShadow(offset: number, blur: number, falloff: number, spread: number) {
  return [
    nearShadow,
    `0 ${rem(offset)} ${rem(blur)} ${rem(-spread)} var(--color-shadow-near)`,
    `0 ${rem(falloff)} ${rem(falloff)} ${rem(-spread)} var(--color-shadow-far)`,
  ].join(", ");
}

export const theme = createTheme({
  primaryColor: "teal",
  defaultRadius: "md",
  spacing: { xxs: rem(6) },
  shadows: {
    xs: `${nearShadow}, 0 ${rem(1)} ${rem(2)} var(--color-shadow-tight)`,
    sm: elevatedShadow(10, 15, 7, 5),
    md: elevatedShadow(20, 25, 10, 5),
    lg: elevatedShadow(28, 23, 12, 7),
    xl: elevatedShadow(36, 28, 17, 7),
  },
  headings: {
    sizes: {
      h3: { fontSize: "var(--mantine-font-size-md)" },
      h4: { fontSize: "var(--mantine-font-size-md)" },
      h5: { fontSize: "var(--mantine-font-size-sm)" },
      h6: { fontSize: "var(--mantine-font-size-sm)" },
    },
  },
  variantColorResolver: (input) => {
    const danger = input.color === "danger";
    if (input.variant === "default") {
      const color = danger ? "var(--color-danger-text)" : "var(--color-text-main)";
      return {
        background: "var(--color-bg-panel)",
        color,
        border: `1px solid ${danger ? color : "var(--color-control-border-subtle)"}`,
        hover: danger ? "var(--color-danger-bg)" : "var(--color-bg-hover)",
        hoverColor: color,
      };
    }
    // An icon-only control: its icon shows the action, and the hover background shows it can be pressed.
    if (input.variant === "subtle") {
      const tone = danger ? "danger" : input.color === "success" ? "success" : undefined;
      return {
        background: "transparent",
        color: tone ? `var(--color-${tone}-text)` : "var(--color-text-subtle)",
        border: "1px solid transparent",
        hover: danger ? "var(--color-danger-bg)" : "var(--color-bg-hover)",
        hoverColor: tone ? `var(--color-${tone}-text)` : "var(--color-text-main)",
      };
    }
    return defaultVariantColorsResolver(input);
  },
  components: {
    ...comboboxThemeComponents,
    Anchor: Anchor.extend({ defaultProps: { underline: "always" } }),
    Avatar: Avatar.extend({
      defaultProps: { color: "neutral" },
      vars: (_theme, { color, variant }) => ({
        root: {
          "--avatar-bg":
            variant === "transparent"
              ? "transparent"
              : color === "brand"
                ? "var(--color-brand-bg-subtle)"
                : "var(--color-bg-muted)",
          "--avatar-color": color === "brand" ? "var(--color-brand)" : "var(--color-text-subtle)",
        },
      }),
    }),
    ThemeIcon: ThemeIcon.extend({
      vars: (_theme, { color }) => ({
        root:
          color === "warning"
            ? {
                "--ti-bg": "var(--color-warning-bg)",
                "--ti-color": "var(--color-warning)",
                "--ti-bd": "1px solid var(--color-warning-border)",
              }
            : {},
      }),
    }),
    Chip: Chip.extend({
      styles: {
        root: {
          "--mantine-color-gray-3": "var(--color-control-border-subtle)",
          "--mantine-color-gray-0": "var(--color-bg-hover)",
          "--mantine-color-dark-5": "var(--color-bg-hover)",
        },
      },
    }),
    Code: Code.extend({ defaultProps: { color: "var(--color-bg-panel-subtle)" } }),
    Combobox: Combobox.extend({
      styles: {
        option: {
          "--mantine-color-gray-0": "var(--color-bg-hover)",
          "--mantine-color-dark-7": "var(--color-bg-hover)",
        },
      },
    }),
    Menu: Menu.extend({ styles: { item: { "--menu-item-hover": "var(--color-bg-hover)" } } }),
    Notification: Notification.extend({
      vars: (_theme, { color }) => {
        const tone = toneOf(color);
        return { root: { "--notification-color": tone ? `var(--color-${tone})` : undefined } };
      },
    }),
    Overlay: Overlay.extend({
      vars: () => ({ root: { "--overlay-bg": "var(--color-dialog-backdrop)" } }),
    }),
    Pill: Pill.extend({
      styles: {
        root: {
          "--mantine-color-gray-1": "var(--color-bg-muted)",
          "--mantine-color-dark-7": "var(--color-bg-muted)",
        },
      },
    }),
    Tabs: Tabs.extend({
      styles: {
        root: {
          "--tab-border-color": "var(--color-border)",
          "--tab-hover-color": "var(--color-bg-hover)",
        },
      },
    }),
    Tooltip: Tooltip.extend({
      styles: {
        tooltip: {
          "--tooltip-bg": "var(--color-tooltip-bg)",
          "--tooltip-color": "var(--color-tooltip-text)",
        },
      },
    }),
    Text: Text.extend({ defaultProps: { size: "sm" } }),
    InputWrapper: Input.Wrapper.extend({
      styles: {
        label: { fontWeight: "normal" },
        description: { fontSize: "var(--mantine-font-size-xs)" },
        error: { fontSize: "var(--mantine-font-size-xs)" },
      },
    }),
    Card: Card.extend({
      styles: {
        root: {
          backgroundColor: "var(--color-bg-panel-subtle)",
          borderColor: "var(--color-border-subtle)",
          borderWidth: "1px",
          borderStyle: "solid",
          boxShadow: "var(--shadow-premium)",
          borderRadius: "10px",
          transition: "box-shadow 0.2s ease, border-color 0.2s ease",
        },
      },
    }),
    Alert: Alert.extend({
      vars: (_theme, { color }) => {
        const tone = toneOf(color);
        return {
          root: {
            "--alert-bg": tone ? `var(--color-${tone}-bg)` : "var(--color-bg-panel-subtle)",
            "--alert-bd": `1px solid ${tone ? `var(--color-${tone}-border)` : "var(--color-border-subtle)"}`,
            "--alert-color": tone ? `var(--color-${tone}-text)` : "var(--color-text-main)",
            "--alert-radius": "10px",
          },
        };
      },
      styles: (_theme, { color }) => {
        const tone = toneOf(color);
        return {
          root: {
            borderLeftWidth: "4px",
            borderLeftColor: tone ? `var(--color-${tone})` : "var(--color-border)",
            padding: "12px 16px",
            boxShadow: "var(--shadow-premium)",
          },
          message: { color: tone ? `var(--color-${tone}-text)` : "var(--color-text-subtle)" },
          icon: tone ? { color: `var(--color-${tone})` } : {},
        };
      },
    }),
    Badge: Badge.extend({
      vars: (_theme, { color, variant }) => ({
        root: {
          "--badge-radius": "6px",
          ...(variant === "outline" ? OUTLINE_BADGE : BADGE_COLORS[color ?? ""]),
        },
      }),
      styles: {
        root: {
          textTransform: "none",
          fontSize: "var(--mantine-font-size-xs)",
          fontWeight: "normal",
        },
      },
    }),
    Button: Button.extend({
      defaultProps: { variant: "default" },
      styles: { root: { fontWeight: "normal" } },
      vars: (_theme, { variant, color }) => ({
        root:
          variant === "filled" && !color
            ? {
                "--button-bg": "var(--color-primary-fill)",
                "--button-hover": "var(--color-primary-fill-hover)",
                "--button-color": "var(--color-on-primary)",
                "--button-hover-color": "var(--color-on-primary)",
              }
            : {},
      }),
    }),
    Accordion: Accordion.extend({
      defaultProps: { chevronPosition: "left" },
      classNames: { chevron: "accordion-chevron" },
    }),
    ActionIcon: ActionIcon.extend({ defaultProps: { variant: "subtle" } }),
  },
});

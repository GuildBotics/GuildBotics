import { Button, Modal } from "@mantine/core";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import terms from "../../../guildbotics/templates/locales/intelligences/service_terms.json";
import { Guidance } from "./Guidance";

const apis = ["openai", "anthropic", "gemini"] as const;
type Api = (typeof apis)[number];
/** A service with terms, as the settings name it. */
type Service = Api | "jev" | "slack";
type Worded = { en: string; ja: string };
declare const __TERMS_CHECKED__: Record<Service, string>;

const withTerms = (names: (string | undefined)[]) =>
  ([...apis, "jev", "slack"] as const).filter((service) => names.includes(service));

/** The terms of one service, or of several model APIs together. */
function useWording(services: Service[], sendsOnly = false) {
  const { i18n } = useTranslation();
  const language = i18n.resolvedLanguage === "ja" ? "ja" : "en";
  const word = (text: Worded) => text[language];
  const selected = apis.filter((api) => services.includes(api));
  const shared = terms.models;
  const entry = terms[services.find((name) => name === "jev" || name === "slack") ?? "models"];
  const single = selected.length === 1 ? terms[selected[0]] : undefined;
  const product = single?.product ?? word(shared.product);
  const provider = single?.provider ?? word(shared.provider);
  const space = single && language === "ja" ? " " : "";
  const render = (text: Worded) =>
    word(text)
      .replaceAll("{product}", product)
      .replaceAll("{api}", space + product)
      .replaceAll("{company}", space + provider + space)
      .replaceAll("{provider}", provider + space)
      .replaceAll("{recipient}", single ? provider + space : word(shared.recipient));
  const dates = services.map((service) => __TERMS_CHECKED__[service]);
  const date =
    new Set(dates).size === 1
      ? dates[0]
      : selected.map((api, i) => terms[api].product + " " + dates[i]).join(" / ");
  const basic = entry.basic.map(render);
  for (const api of selected) {
    const { product, links } = terms[api];
    if (!single) basic.push("**" + product + "**");
    basic.push(links.map(({ label, url }) => "[" + word(label) + "](" + url + ")").join("　"));
  }
  basic.push(word(shared.review), render(entry.scope));
  const details = sendsOnly ? [shared.limit] : [shared.limit, ...entry.details];
  if (selected.includes("gemini")) details.push(...terms.gemini.details);
  return {
    // It tells which ones these are, also where the text speaks of them together.
    title: word(entry.title).replace(
      "{product}",
      selected.map((api) => terms[api].product).join(" / "),
    ),
    basic: basic.join("\n\n"),
    checked: word(shared.checked) + " " + date,
    details: details.map(render).join("\n\n"),
  };
}

function TermsDialog({
  services,
  sendsOnly,
  opened,
  onClose,
}: {
  services: Service[];
  sendsOnly: boolean;
  opened: boolean;
  onClose: () => void;
}) {
  const { t } = useTranslation();
  const { title, ...guidance } = useWording(services, sendsOnly);
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title={title}
      size="xl"
      closeButtonProps={{ "aria-label": t("setup.intelligence.environment.termsClose") }}
    >
      <Guidance {...guidance} />
    </Modal>
  );
}

/**
 * The dialog with the terms of the services a screen chooses among. It opens by
 * itself for a service the saved settings do not use, once until the next save.
 * With `sendsOnly`, GuildBotics reads nothing from the service, so the dialog
 * leaves out what becomes of the conversations read there.
 */
export function useServiceTerms({ sendsOnly = false } = {}) {
  const [services, setServices] = useState<Service[]>([]);
  const [opened, setOpened] = useState(false);
  const shown = useRef(new Set<Service>());
  const closed = useRef<() => void>(undefined);

  /** Resolves once the dialog is closed. */
  const show = (names: (string | undefined)[]) => {
    const next = withTerms(names);
    for (const service of next) shown.current.add(service);
    setServices(next);
    setOpened(true);
    return new Promise<void>((resolve) => {
      closed.current = resolve;
    });
  };
  return {
    show,
    /** Shows the terms of a service being chosen, unless it is saved or was shown. */
    choose: async (name: string, saved: (string | undefined)[] = []) => {
      const unread = withTerms([name]).filter(
        (service) => !saved.includes(service) && !shown.current.has(service),
      );
      if (unread.length) await show(unread);
    },
    /** From here on the saved settings tell what is in use. */
    settle: () => shown.current.clear(),
    dialog: (
      <TermsDialog
        services={services}
        sendsOnly={sendsOnly}
        opened={opened}
        onClose={() => {
          setOpened(false);
          closed.current?.();
        }}
      />
    ),
  };
}

export type ServiceTerms = ReturnType<typeof useServiceTerms>;

export function ServiceTermsButton({
  services,
  terms: { show },
}: {
  services: (string | undefined)[];
  terms: ServiceTerms;
}) {
  const { t } = useTranslation();
  const { title } = useWording(withTerms(services));
  if (!withTerms(services).length) return null;
  return (
    <Button
      size="compact-xs"
      variant="default"
      style={{ alignSelf: "flex-start" }}
      onClick={() => void show(services)}
    >
      {t("setup.showServiceTerms", { title })}
    </Button>
  );
}

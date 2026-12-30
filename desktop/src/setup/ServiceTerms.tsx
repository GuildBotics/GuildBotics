import { useTranslation } from "react-i18next";

import terms from "../../../guildbotics/templates/locales/intelligences/service_terms.json";
import { InfoCallout } from "../ui/formParts";
import { Guidance } from "./Guidance";

const apis = ["openai", "anthropic", "gemini"] as const;
type Api = (typeof apis)[number];
type Service = "jev" | "slack";
type Worded = { en: string; ja: string };
declare const __TERMS_CHECKED__: Record<Api | Service, string>;

export function ServiceTerms(
  props: { service: Service } | { service: "models"; providers: (string | undefined)[] },
) {
  const { i18n } = useTranslation();
  const language = i18n.resolvedLanguage === "ja" ? "ja" : "en";
  const word = (text: Worded) => text[language];
  const { service } = props;
  const selected =
    props.service === "models" ? apis.filter((api) => props.providers.includes(api)) : [];
  if (service === "models" && !selected.length) return null;
  const shared = terms.models;
  const entry = terms[service];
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
  const dates =
    service === "models"
      ? selected.map((api) => __TERMS_CHECKED__[api])
      : [__TERMS_CHECKED__[service]];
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
  const details = [shared.limit, ...entry.details];
  if (selected.includes("gemini")) details.push(...terms.gemini.details);
  return (
    <InfoCallout title={render(entry.title)}>
      <Guidance
        basic={basic.join("\n\n")}
        checked={word(shared.checked) + " " + date}
        details={details.map(render).join("\n\n")}
      />
    </InfoCallout>
  );
}

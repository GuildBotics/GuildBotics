import { useTranslation } from "react-i18next";

import terms from "../../../guildbotics/templates/locales/intelligences/service_terms.json";
import { InfoCallout } from "../ui/formParts";
import { Guidance } from "./Guidance";

type Worded = { en: string; ja: string };
type Service = {
  title: Worded;
  basic: Worded[];
  details?: Worded[];
  links?: Array<{ label: Worded; url: string }>;
};

/** What a person should know of an outside service while choosing it. */
export function ServiceTerms({ service }: { service: keyof typeof terms }) {
  const { i18n } = useTranslation();
  const language = i18n.resolvedLanguage === "ja" ? "ja" : "en";
  const { title, basic, details, links }: Service = terms[service];
  const markdown = (paragraphs: Worded[]) =>
    paragraphs.map((paragraph) => paragraph[language]).join("\n\n");
  return (
    <InfoCallout title={title[language]}>
      <Guidance
        basic={markdown(basic)}
        details={details && markdown(details)}
        links={links?.map(({ label, url }) => ({ label: label[language], url }))}
      />
    </InfoCallout>
  );
}

import { Anchor } from "@mantine/core";
import { Link, useLocation } from "react-router";
import { useTranslation } from "react-i18next";
import { workspaceFromPath, workspacePath } from "./api/client";
export function RelatedNotes({ url }: { url: string }) {
  const { t } = useTranslation("desktop");
  const workspace = workspaceFromPath(useLocation().pathname);
  return (
    <Anchor
      component={Link}
      size="sm"
      to={(workspace ? workspacePath(workspace) : "") + "/notes?source=" + encodeURIComponent(url)}
    >
      {t("notes.related")}
    </Anchor>
  );
}

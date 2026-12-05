import { Button, Stack, Text } from "@mantine/core";
import { AlertBand } from "../../ui/AlertBand";
import { useWorkspacePath } from "../../ui/workspaceLinks";
import { useState } from "react";
import { useT } from "../i18n";
import { useDiagnostics, useRunnerLabel } from "../query/hooks";
import { Link } from "../router/Router";
import { href } from "../router/routes";

interface Warning {
  id: string;
  title: string;
  detail: string;
  repository?: string;
}

export function RepositoryAlertBands({ hubOperating }: { hubOperating: boolean }) {
  const t = useT();
  const scope = useWorkspacePath();
  const diagnostics = useDiagnostics();
  const label = useRunnerLabel();
  const [dismissed, setDismissed] = useState<Set<string>>(() => new Set());
  const d = diagnostics.data;
  const warnings: Warning[] = [];
  const runner = d?.runner;
  const showRunner =
    runner &&
    (runner.state === "stopping"
      ? !hubOperating
      : runner.state === "no_runner" || runner.state === "executor_unavailable");
  if (runner && showRunner) {
    const key =
      runner.state === "stopping"
        ? "stopping"
        : runner.state === "no_runner"
          ? "noRunner"
          : "executorUnavailable";
    const mismatch = key === "executorUnavailable" ? runner.version_mismatch : undefined;
    warnings.push({
      id: `runner:${runner.state}:${runner.detail}`,
      title: t(`alert.${key}Title`),
      detail: mismatch
        ? t("ci.runnerVersionMismatch", { ...mismatch, name: label(mismatch.name) })
        : t(`alert.${key}`),
    });
  }
  for (const p of d?.upstream?.problems ?? []) {
    warnings.push({
      id: `upstream:${p.repository}:${p.problem}`,
      title: t("alert.upstreamTitle", { repository: p.repository }),
      detail: t("alert.upstream"),
      repository: p.repository,
    });
  }
  const shown = warnings.filter((w) => !dismissed.has(w.id));
  if (shown.length === 0) return null;
  return (
    <Stack gap="xs" role="region" aria-label={t("alert.region")}>
      {shown.map((w) => (
        <AlertBand
          key={w.id}
          tone="warning"
          title={w.title}
          onClose={() => setDismissed(new Set([...dismissed, w.id]))}
        >
          <Stack gap="xs" align="flex-start">
            <Text size="sm">{w.detail}</Text>
            {w.repository && (
              <Button
                component={Link}
                to={scope + href.settings()}
                variant="default"
                size="compact-sm"
              >
                {t("alert.openSettings")}
              </Button>
            )}
          </Stack>
        </AlertBand>
      ))}
    </Stack>
  );
}

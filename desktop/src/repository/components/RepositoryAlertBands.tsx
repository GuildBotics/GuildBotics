import { useLocation } from "react-router";
import { DiskWarnings, diskTone } from "./DiskWarnings";
import { Button, Stack, Text } from "@mantine/core";
import { AlertBand } from "../../ui/AlertBand";
import { useWorkspacePath } from "../../ui/workspaceLinks";
import { useState } from "react";
import { useT } from "../i18n";
import { useQueries } from "@tanstack/react-query";
import { useRepos, spaceQuery, useDiagnostics, useRunnerLabel } from "../query/hooks";
import { Link } from "../router/Router";
import { href } from "../router/routes";

interface Warning {
  id: string;
  title: string;
  detail: string;
  repository?: string;
  ci?: string;
  alerts?: string[];
}

export function RepositoryAlertBands({ hubOperating }: { hubOperating: boolean }) {
  const t = useT();
  const scope = useWorkspacePath();
  const { pathname } = useLocation();
  const diagnostics = useDiagnostics();
  const label = useRunnerLabel();
  const [dismissed, setDismissed] = useState<Set<string>>(() => new Set());
  const d = diagnostics.data;
  const warnings: Warning[] = [];
  const repos = useRepos().data?.items.filter((r) => !r.archived) ?? [];
  const spaces = useQueries({ queries: repos.map((r) => spaceQuery(r.path)) });
  spaces.forEach(({ data, error }, i) => {
    const active = data?.filter((r) => r.areas[0]?.state === "warning");
    if (error || !active?.length) return;
    const repo = repos[i]!.path;
    if (pathname === href.ci(repo.split("/")[0]!, repo)) return;
    const alerts = active.flatMap((j) =>
      j.areas
        .filter((r) => r.state === "warning")
        .map((r) => JSON.stringify([repo, j.job, r.area, r.alert?.id])),
    );
    if (alerts.every((id) => dismissed.has(id))) return;
    warnings.push({
      id: "ci:" + repo,
      alerts,
      title: t("space.banner", { repo, count: active.length }),
      detail: t("space.info"),
      ci: href.ci(repo.split("/")[0]!, repo),
    });
  });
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
  const disks = (runner?.runners ?? []).filter(
    (r) => r.disk_paused || (r.machine?.disk && diskTone(r.machine.disk) === "danger"),
  );
  if (shown.length === 0 && disks.length === 0) return null;
  return (
    <Stack gap="xs" role="region" aria-label={t("alert.region")}>
      <DiskWarnings runners={disks} />
      {shown.map((w) => (
        <AlertBand
          key={w.id}
          tone="warning"
          title={w.title}
          onClose={() => setDismissed(new Set([...dismissed, ...(w.alerts ?? [w.id])]))}
        >
          <Stack gap="xs" align="flex-start">
            <Text size="sm">{w.detail}</Text>
            {w.ci && <Link to={w.ci}>{t("nav.ci")}</Link>}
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

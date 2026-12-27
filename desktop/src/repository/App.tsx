// Dispatch repository routes inside the shared application shell.

import {
  Button,
  Card,
  Code,
  Group,
  Indicator,
  Select,
  Stack,
  Tabs,
  Text,
  UnstyledButton,
  useTabsContext,
} from "@mantine/core";
import { Check } from "lucide-react";
import { useEffect, useState } from "react";
import { Navigate, useNavigate } from "react-router";
import { AttentionDot } from "../ui/AttentionDot";
import { Header } from "../ui/Header";
import { readStored, writeStored } from "../ui/storage";
import { useOwnerPulls, useWorkspaceRepos } from "./query/hooks";
import { ErrorMessage, Loading } from "./components/common";
import { NewWorkspaceModal } from "./components/NewWorkspace";
import { useT } from "./i18n";
import { Link } from "./router/Router";
import { href, type Route } from "./router/routes";
import { CommitView } from "./views/CommitView";
import { JobView } from "./views/JobView";
import { PullsView } from "./views/PullsView";
import { CheckDrawer, type CheckTarget } from "./views/pull/Checks";
import { PullView } from "./views/PullView";
import { SpacesView, useSpaceCounts } from "./views/SpacesView";
import { ReleasesView } from "./views/ReleasesView";
import { RelationsView } from "./views/RelationsView";
import { TestFailuresView } from "./views/TestFailuresView";
import { TicketView } from "./views/TicketView";
import { TicketDrawer } from "./views/ticket/TicketDrawer";
import type { CurrentWorkspace } from "./workspace";

export function RepositoryPage({
  route,
  current,
}: {
  route: Exclude<Route, { name: "settings" }>;
  current: CurrentWorkspace;
}) {
  const t = useT();
  switch (route.name) {
    case "home":
      return <Home current={current} />;
    case "workspace":
      return (
        <TicketDrawer key={route.workspace}>
          <RelationsView workspace={route.workspace} />
        </TicketDrawer>
      );
    case "repo":
    case "pulls":
    case "ci":
    case "releases": {
      const workspace = route.name === "repo" ? route.repo.split("/")[0]! : route.workspace;
      return (
        <RepositoryLists
          workspace={workspace}
          repo={route.name === "pulls" ? null : route.repo}
          tab={route.name}
        />
      );
    }
    case "ticket":
      return (
        <TicketView key={`${route.repo}#${route.key}`} repo={route.repo} ticketKey={route.key} />
      );
    case "pull":
      return (
        <PullView key={`${route.repo}#${route.number}`} repo={route.repo} number={route.number} />
      );
    case "commit":
      return <CommitView repo={route.repo} sha={route.sha} />;
    case "test_failures":
      return <TestFailuresView key={route.repo} repo={route.repo} />;
    case "job":
      return (
        <JobView
          key={`${route.repo}#${route.attemptId}`}
          repo={route.repo}
          attemptId={route.attemptId}
        />
      );
    case "not_found":
      return (
        <Stack gap="lg">
          <Header title={t("notFound.title")} />
          <Card p="lg">
            <Stack gap="sm" align="flex-start">
              <Code style={{ overflowWrap: "anywhere" }}>{route.pathname}</Code>
              <Button component={Link} to={href.home()} variant="default">
                {t("nav.home")}
              </Button>
            </Stack>
          </Card>
        </Stack>
      );
  }
}

/** `/` opens the shown workspace's first page; with no workspace yet, offers to create one. */
function Home({ current }: { current: CurrentWorkspace }) {
  const t = useT();
  const [creating, setCreating] = useState(false);
  if (current.name) return <Navigate to={href.workspace(current.name)} replace />;
  if (current.query.isError) return null;
  if (current.query.isPending) return <Loading />;
  return (
    <Stack gap="lg" align="flex-start">
      <Header title={t("workspace.noneTitle")} />
      <Text size="sm" c="dimmed">
        {t("workspace.noneHelp")}
      </Text>
      <Button variant="filled" onClick={() => setCreating(true)}>
        {t("workspace.new")}
      </Button>
      <NewWorkspaceModal opened={creating} onClose={() => setCreating(false)} />
    </Stack>
  );
}

function RepositoryLists({
  workspace,
  repo,
  tab,
}: {
  workspace: string;
  repo: string | null;
  tab: "repo" | "pulls" | "ci" | "releases";
}) {
  const t = useT();
  const navigate = useNavigate();
  const { query, repos } = useWorkspaceRepos(workspace);
  const paths = repos.map((r) => r.path);
  const owner = useOwnerPulls(workspace);
  const waiting = new Map(owner.data?.items.map((item) => [item.repository, item.count]));
  // The shown repository's list says which of its own wait.
  const elsewhere = [...waiting].reduce(
    (sum, [path, count]) => sum + (path === repo ? 0 : count),
    0,
  );
  const key = "branvil.repository." + workspace;
  const target = (path: string) =>
    tab === "ci" || tab === "releases" ? href[tab](workspace, path) : href.repo(path);
  useEffect(() => {
    if (repo && repos.some((r) => r.path === repo)) writeStored(key, repo);
  }, [key, repo, repos]);
  if (!repo && paths.length) {
    const last = readStored(key);
    return <Navigate replace to={target(last && paths.includes(last) ? last : paths[0]!)} />;
  }
  // Archived repositories remain addressable through their own URLs.
  if (repo && !paths.includes(repo)) paths.unshift(repo);
  return (
    <Stack gap="lg">
      <Group gap="sm">
        <Header title={t("nav.repositories")} />
        {repo &&
          (paths.length === 1 ? (
            <Text c="dimmed" style={{ overflowWrap: "anywhere" }}>
              {repo}
            </Text>
          ) : (
            <Indicator disabled={!elsewhere} color="var(--color-warning)" size={10} withBorder>
              <Select
                aria-label={t("pulls.repository")}
                title={elsewhere ? t("pulls.ownerElsewhere", { count: elsewhere }) : undefined}
                w={220}
                maw="100%"
                value={repo}
                allowDeselect={false}
                data={paths}
                renderOption={({ option, checked }) => {
                  const count = waiting.get(option.value);
                  return (
                    <Group gap="xxs" wrap="nowrap" flex={1}>
                      <span className="attention-slot">
                        {count ? <AttentionDot label={t("pulls.ownerCount", { count })} /> : null}
                      </span>
                      <Text span size="sm" style={{ overflowWrap: "anywhere" }}>
                        {option.label}
                      </Text>
                      {checked && <Check size={14} style={{ marginLeft: "auto" }} aria-hidden />}
                    </Group>
                  );
                }}
                onChange={(path) => path && navigate(target(path))}
              />
            </Indicator>
          ))}
      </Group>
      {query.error && <ErrorMessage error={query.error} />}
      {owner.error && <ErrorMessage error={owner.error} />}
      {repo ? (
        <>
          <Tabs value={target(repo)}>
            <RepositoryTabs workspace={workspace} repo={repo} />
          </Tabs>
          {tab === "ci" ? (
            <CiView key={repo} repo={repo} />
          ) : tab === "releases" ? (
            <ReleasesView key={repo} repo={repo} />
          ) : (
            <PullsView key={repo} repo={repo} />
          )}
        </>
      ) : query.isPending ? (
        <Loading />
      ) : (
        !query.error && (
          <Card p="lg">
            <div className="empty-row">{t("release.noRepositories", { workspace })}</div>
          </Card>
        )
      )}
    </Stack>
  );
}

// These tabs navigate to separate URLs, so keep native links and their keyboard behavior.
function RepositoryTabs({ workspace, repo }: { workspace: string; repo: string }) {
  const t = useT();
  const counts = useSpaceCounts(repo);
  const { getStyles, variant, value } = useTabsContext();
  return (
    <nav {...getStyles("list", { variant })} aria-label={t("nav.repositories")}>
      {[
        { to: href.repo(repo), label: t("nav.pulls") },
        {
          to: href.ci(workspace, repo),
          label: (
            <>
              {t("nav.ci")}
              {counts}
            </>
          ),
        },
        { to: href.releases(workspace, repo), label: t("nav.releases") },
      ].map(({ to, label }) => (
        <UnstyledButton
          key={to}
          component={Link}
          to={to}
          {...getStyles("tab", { variant })}
          mod={{ active: value === to }}
          aria-current={value === to ? "page" : undefined}
        >
          {label}
        </UnstyledButton>
      ))}
    </nav>
  );
}

function CiView({ repo }: { repo: string }) {
  const [job, setJob] = useState<CheckTarget | null>(null);
  return (
    <>
      <SpacesView repo={repo} onOpen={(attemptId) => setJob({ attemptId })} />
      <CheckDrawer repo={repo} check={job} onClose={() => setJob(null)} />
    </>
  );
}

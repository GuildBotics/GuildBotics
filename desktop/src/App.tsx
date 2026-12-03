import { useHubStatus, HubUpdateNotice } from "./HubStatus";
import { RunFiles } from "./commands/RunFiles";
import { HubStatusBand } from "./ui/HubStatus";
import { usePageTitle } from "./usePageTitle";
import { Loading, Notice, Refusal } from "./repository/components/common";
import { AppShell, useSidebarCompact } from "./ui/AppShell";
import {
  ActionIcon,
  Alert,
  Anchor,
  Avatar,
  Badge,
  Button,
  Card,
  CopyButton,
  Divider,
  Drawer,
  Group,
  Loader,
  Modal,
  NumberInput,
  SegmentedControl,
  Select,
  Stack,
  Switch,
  Tabs,
  Text,
  TextInput,
  Title,
  Tooltip,
} from "@mantine/core";
import {
  useIsMutating,
  useMutation,
  useMutationState,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import type { TFunction } from "i18next";
import {
  Activity,
  ChartGantt,
  CheckCircle2,
  Copy,
  ExternalLink,
  GitPullRequest,
  Users,
  Play,
  RotateCcw,
  Search,
  Settings,
  Sparkles,
  Square,
  Tag,
  Terminal,
  Ticket,
  TriangleAlert,
  Workflow,
  XCircle,
} from "lucide-react";
import {
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";
import {
  Link,
  Navigate,
  Route,
  Routes,
  useLocation,
  useNavigate,
  useSearchParams,
} from "react-router";

import { MemberStatusPage } from "./memberStatus/MemberStatus";
import { TicketTimelinePage } from "./timeline/TicketTimeline";
import { CommandsPage } from "./commands/CommandsPage";
import { TroubleshootingDrawer } from "./diagnostics/TroubleshootingDrawer";
import { requestNavigation } from "./navigationGuard";
import {
  getConfigStatus,
  getGlobalRecords,
  getMemberPullRequests,
  getMemoryEvents,
  getRuntimeDebug,
  getSchedulerStatus,
  getServiceSettings,
  getSystemAlerts,
  getTeam,
  getTraceDetail,
  getTraces,
  getTranscriptSettings,
  dismissSystemAlert,
  memberAvatarUrl,
  resetChatReceiveState,
  runScenarioDiagnostics,
  startScheduler,
  stopScheduler,
  updateRuntimeDebug,
  updateServiceSettings,
  updateTranscriptSettings,
  verify as verifyConfiguration,
  workspaceFromPath,
  type ChatReceiveResetResponse,
  type MemoryEvent,
  type RuntimeActiveWork,
  type RuntimeStatus,
  type RuntimeUnitStatus,
  type ServiceSettings,
  type ProviderOption,
  type SystemAlert,
  type TraceDetailResponse,
  type TraceRecord,
  type TroubleshootingFocus,
  type TraceSummary,
  type TranscriptSettingsStatus,
} from "./api/client";
import { useServiceProviders } from "./setup/providers";
import { RepositoryPage } from "./repository/App";
import { AlertBand } from "./repository/components/AlertBand";
import { WorkspaceSelect } from "./repository/components/Sidebar";
import { href, parseRoute, workspacePath } from "./repository/router/routes";
import { useCurrentWorkspace } from "./repository/workspace";
import { WorkspaceNavLink } from "./ui/workspaceLinks";
import { ChangeStreamLost } from "./repository/query/events";
import { useRunnerLabel } from "./repository/query/hooks";
import { ServerMachineBadge, useServerMachineLabel } from "./serverMachine";
import { SetupPage } from "./setup/SetupPage";
import {
  tracePresentationLabel,
  tracePresentationMessage,
  tracePresentationTone,
} from "./tracePresentation";
import { isTerminalTraceStatus, traceStatusColor } from "./traceStatus";
const EXECUTION_LIMIT = 200;
const MEMORY_EVENT_LIMIT = 500;
const MEMORY_FILTER_ALL = "__all__";
const WORKSPACE_PAGES = new Set([
  "/members",
  "/timeline",
  "/service",
  "/commands",
  "/diagnostics",
  "/setup",
]);
type DiagnosticsTab = "executions" | "memory" | "settings";
const DIAGNOSTICS_TABS = new Set<DiagnosticsTab>(["executions", "memory", "settings"]);
type NavRuntimeState = "running" | "stopping" | "stopped";

type MemoryEventFocus = {
  docId: string;
  traceId: string;
  timestamp: string;
  action: string;
  personId: string;
};
const MEMORY_FOCUS_SEARCH_PARAMS = [
  "memory_trace_id",
  "doc_id",
  "timestamp",
  "action",
  "person_id",
] as const;

export function App() {
  const { t } = useTranslation();
  const { t: repositoryT } = useTranslation("repository");
  const { pathname, search, hash } = useLocation();
  const navigate = useNavigate();
  const streamLost = useContext(ChangeStreamLost);
  const hub = useHubStatus();
  const workspace = workspaceFromPath(pathname);
  const route = parseRoute(pathname);
  const repositorySettings = route.name === "settings" ? route : undefined;
  const repository = pathname !== "/" && route.name !== "not_found" && route.name !== "settings";
  useEffect(() => {
    document.documentElement.dataset.screen = repository ? "repository" : "desktop";
  }, [repository]);
  const config = useQuery({
    queryKey: ["config"],
    queryFn: getConfigStatus,
    refetchInterval: (query) =>
      query.state.data?.workspace_problem || query.state.data?.input_store_problem ? 2000 : false,
  });
  const configured = Boolean(config.data?.project_file_exists);
  const hosted = config.data?.branvil_available !== false;
  const current = useCurrentWorkspace(workspace, config.data?.workspace_name, hosted);
  const page =
    (workspace ? pathname.replace(/^\/workspaces\/[^/]+/, "") : pathname).replace(/\/+$/, "") ||
    "/";
  const labels = {
    "/members": t("app.nav.members"),
    "/timeline": t("app.nav.timeline"),
    "/service": t("app.nav.service"),
    "/commands": t("app.nav.commands"),
    "/diagnostics": t("app.nav.diagnostics"),
    "/setup": t("app.nav.setup"),
    relations: repositoryT("nav.relations"),
    pulls: repositoryT("nav.pulls"),
    releases: repositoryT("nav.releases"),
  };
  const repositoryLabel = {
    home: repositoryT("nav.home"),
    workspace: labels.relations,
    ticket: labels.relations,
    pulls: labels.pulls,
    repo: labels.pulls,
    pull: labels.pulls,
    commit: labels.pulls,
    job: labels.pulls,
    test_failures: labels.pulls,
    releases: labels.releases,
    settings: labels["/setup"],
    not_found: repositoryT("notFound.title"),
  }[route.name];
  usePageTitle(
    page === "/overview"
      ? labels["/service"]
      : Object.hasOwn(labels, page) && page.startsWith("/")
        ? labels[page as keyof typeof labels]
        : repositoryLabel,
  );
  const selectsWorkspace =
    !workspace &&
    (route.name === "home" ||
      Boolean(repositorySettings) ||
      page === "/overview" ||
      WORKSPACE_PAGES.has(page));
  // A failed list cannot tell us whether the remembered workspace still exists.
  const rememberedWorkspaceUnresolved =
    current.query.isError &&
    Boolean(current.rememberedName) &&
    current.rememberedName !== config.data?.workspace_name;
  const waitingForWorkspace =
    selectsWorkspace &&
    (config.isPending || (hosted && (current.query.isPending || rememberedWorkspaceUnresolved)));
  const visibleWorkspace = waitingForWorkspace ? null : current.name;
  const scope = visibleWorkspace ? workspacePath(visibleWorkspace) : "";
  const runtimeStatus = useQuery({
    queryKey: ["scheduler"],
    queryFn: getSchedulerStatus,
    enabled: configured && !waitingForWorkspace,
    refetchInterval: 5000,
  });
  const serviceNavState = serviceRuntimeNavState(runtimeStatus.data);
  const commandNavState = commandRuntimeNavState(runtimeStatus.data);
  let workspaceRedirect: string | undefined;
  if (selectsWorkspace && visibleWorkspace) {
    if (repositorySettings)
      workspaceRedirect = href.settings(repositorySettings.section ?? undefined, visibleWorkspace);
    else if (page === "/") workspaceRedirect = scope;
    else if (page === "/overview") workspaceRedirect = scope + "/service";
    else if (WORKSPACE_PAGES.has(page)) workspaceRedirect = scope + page;
  }
  const switchWorkspace = (name: string) => {
    const prefix = workspacePath(name);
    let destination = href.workspace(name);
    if (route.name === "pulls") destination = href.pulls(name);
    else if (route.name === "settings")
      destination = href.settings(route.repo ? undefined : (route.section ?? undefined), name);
    else if (WORKSPACE_PAGES.has(page)) {
      destination = prefix + page;
      if (page === "/setup") {
        const section = new URLSearchParams(search).get("section");
        if (section) destination += "?" + new URLSearchParams({ section });
      }
    }
    requestNavigation(() => navigate(destination));
  };
  return (
    <AppShell
      collapseLabel={repositoryT("nav.collapse")}
      expandLabel={repositoryT("nav.expand")}
      sidebar={
        <WorkspaceSelect
          current={{ ...current, name: visibleWorkspace }}
          available={hosted}
          onWorkspaceChange={switchWorkspace}
          hubVersion={hub.data?.current}
        >
          <nav className="nav" aria-label={repositoryT("nav.main")}>
            {configured || visibleWorkspace ? (
              <GuardedNavLink
                to={scope + "/members"}
                icon={<Users size={18} />}
                label={labels["/members"]}
              />
            ) : null}
            {visibleWorkspace && hosted && (
              <>
                <GuardedNavLink
                  to={href.workspace(visibleWorkspace)}
                  active={route.name === "ticket"}
                  icon={<Workflow size={18} />}
                  label={labels.relations}
                />
                <GuardedNavLink
                  to={scope + "/timeline"}
                  icon={<ChartGantt size={18} />}
                  label={labels["/timeline"]}
                />
                <GuardedNavLink
                  to={href.pulls(visibleWorkspace)}
                  active={["repo", "pull", "commit", "job", "test_failures"].includes(route.name)}
                  icon={<GitPullRequest size={18} />}
                  label={labels.pulls}
                />
                <GuardedNavLink
                  to={href.releases(visibleWorkspace)}
                  active={route.name === "releases"}
                  icon={<Tag size={18} />}
                  label={labels.releases}
                />
              </>
            )}
            <GuardedNavLink
              to={scope + "/service"}
              icon={<Activity size={18} />}
              label={labels["/service"]}
            >
              <NavStatusIndicator
                label={t(`app.navStatus.service.${serviceNavState}`)}
                state={serviceNavState}
              />
            </GuardedNavLink>
            <GuardedNavLink
              to={scope + "/commands"}
              icon={<Terminal size={18} />}
              label={labels["/commands"]}
            >
              <NavStatusIndicator
                label={t(`app.navStatus.commands.${commandNavState}`)}
                state={commandNavState}
              />
            </GuardedNavLink>
            <GuardedNavLink
              to={scope + "/diagnostics"}
              icon={<TriangleAlert size={18} />}
              label={labels["/diagnostics"]}
            />
            <GuardedNavLink
              to={scope + "/setup"}
              active={route.name === "settings" || page === "/setup"}
              icon={<Settings size={18} />}
              label={labels["/setup"]}
            />
          </nav>
        </WorkspaceSelect>
      }
    >
      {config.data?.workspace_problem ? (
        <Alert color="danger" role="alert">
          {t("systemAlerts.workspaceProblem")}
        </Alert>
      ) : null}
      {config.data?.input_store_problem &&
      config.data.input_store_problem !== config.data.workspace_problem ? (
        <Alert color="danger" role="alert">
          {t("systemAlerts.inputStoreProblem")}
        </Alert>
      ) : null}
      {streamLost ? (
        <Alert color="warning" role="alert" icon={<TriangleAlert size={18} />}>
          {repositoryT("alert.streamLost")}
        </Alert>
      ) : null}
      <HubStatusBand status={hub.data} t={t} />
      {hub.data?.update && <HubUpdateNotice key={hub.data.update.sha} update={hub.data.update} />}
      {hosted ? <AlertBand hubOperating={Boolean(hub.data?.operation)} /> : null}
      {configured && !waitingForWorkspace ? <SystemAlertBand key={visibleWorkspace} /> : null}
      {waitingForWorkspace ? null : workspaceRedirect ? (
        <Navigate replace to={workspaceRedirect + search + hash} />
      ) : page === "/setup" || repositorySettings ? (
        <SetupPage
          workspace={current.name}
          repositoriesAvailable={hosted}
          repositorySettings={repositorySettings}
        />
      ) : repository ? (
        <RepositoryPage route={route} current={current} />
      ) : (
        <Routes>
          <Route path={workspace ? "/workspaces/:workspace" : "/"}>
            {desktopRoutes(
              configured,
              config.isLoading,
              scope,
              <RepositoryPage
                route={route.name === "not_found" ? route : { name: "not_found", pathname }}
                current={current}
              />,
            )}
          </Route>
        </Routes>
      )}
    </AppShell>
  );
}

function desktopRoutes(configured: boolean, loading: boolean, scope: string, notFound: ReactNode) {
  return (
    <>
      <Route
        index
        element={
          loading ? null : <Navigate replace to={scope + (configured ? "/members" : "/setup")} />
        }
      />
      <Route
        path="members"
        element={<ConfiguredRoute configured={configured} loading={loading} scope={scope} />}
      />
      <Route path="timeline" element={<TicketTimelinePage />} />
      <Route path="service" element={<ServicePage />} />
      <Route path="overview" element={<Navigate replace to={scope + "/service"} />} />
      <Route path="commands" element={<CommandsPage />} />
      <Route path="diagnostics" element={<DiagnosticsPage />} />
      <Route path="*" element={notFound} />
    </>
  );
}

function SystemAlertBand() {
  const { t } = useTranslation();
  const machine = useServerMachineLabel();
  const providers = useServiceProviders();
  const queryClient = useQueryClient();
  const alerts = useQuery({
    queryKey: ["system-alerts"],
    queryFn: getSystemAlerts,
    refetchInterval: 5000,
  });
  const diagnostics = useMutation<boolean, Error, string>({
    mutationFn: async () => {
      const verification = await verifyConfiguration();
      const scenario = await runScenarioDiagnostics();
      return verification.ok && scenario.ok;
    },
    onSettled: async () => {
      await queryClient.invalidateQueries({ queryKey: ["system-alerts"] });
    },
  });
  const dismiss = useMutation({
    mutationFn: (alertId: string) => dismissSystemAlert(alertId),
    onSuccess: (response) => {
      queryClient.setQueryData(["system-alerts"], response);
    },
  });
  const activeAlerts = alerts.data?.alerts ?? [];
  const diagnosticsResult = diagnostics.isPending ? (
    <Loading />
  ) : diagnostics.isError || diagnostics.data === false ? (
    <Refusal>{t("systemAlerts.actions.diagnosticsFailed")}</Refusal>
  ) : diagnostics.data === true ? (
    <Notice>{t("systemAlerts.actions.diagnosticsComplete")}</Notice>
  ) : null;
  if (activeAlerts.length === 0 && !diagnosticsResult) return null;
  return (
    <Stack aria-label={t("systemAlerts.region")} gap="xs" role="region">
      {activeAlerts.map((alert) => (
        <Alert
          color={alert.severity === "critical" ? "danger" : "warning"}
          icon={<TriangleAlert size={18} />}
          key={alert.id}
          title={t(`systemAlerts.severity.${alert.severity}`)}
        >
          <Stack gap="xs">
            <Text size="sm">{systemAlertMessage(t, alert, machine, providers)}</Text>
            <Group gap="md" align="flex-start">
              {alert.actions.includes("diagnostics") && (
                <Stack gap="xs" align="flex-start">
                  <Button
                    size="compact-sm"
                    variant="light"
                    disabled={diagnostics.isPending}
                    onClick={() => diagnostics.mutate(alert.id)}
                  >
                    {t("systemAlerts.actions.diagnostics")}
                  </Button>
                  {diagnostics.variables === alert.id && diagnosticsResult}
                </Stack>
              )}
              {alert.actions.length > 0 && (
                <Group gap="xs">
                  {alert.actions.includes("setup") ? (
                    <Anchor
                      component={WorkspaceNavLink}
                      size="sm"
                      to={systemAlertSetupTarget(alert)}
                      underline="hover"
                    >
                      {t("systemAlerts.actions.setup")}
                    </Anchor>
                  ) : null}
                  {alert.actions.includes("service") ? (
                    <Anchor component={WorkspaceNavLink} size="sm" to="/service" underline="hover">
                      {t("systemAlerts.actions.service")}
                    </Anchor>
                  ) : null}
                  {alert.actions.includes("trace") && alert.trace_id ? (
                    <Anchor
                      component={WorkspaceNavLink}
                      size="sm"
                      to={`/diagnostics?tab=executions&trace_id=${encodeURIComponent(alert.trace_id)}`}
                      underline="hover"
                    >
                      {t("systemAlerts.actions.trace")}
                    </Anchor>
                  ) : null}
                </Group>
              )}
              {alert.dismissible && (
                <Stack gap="xs" align="flex-start">
                  <Button
                    size="compact-sm"
                    variant="subtle"
                    loading={dismiss.isPending && dismiss.variables === alert.id}
                    disabled={dismiss.isPending}
                    onClick={() => dismiss.mutate(alert.id)}
                  >
                    {t("systemAlerts.actions.dismiss")}
                  </Button>
                  {dismiss.isError && dismiss.variables === alert.id && (
                    <Refusal>{t("systemAlerts.actions.dismissFailed")}</Refusal>
                  )}
                </Stack>
              )}
            </Group>
          </Stack>
        </Alert>
      ))}
      {!activeAlerts.some(
        (alert) => alert.id === diagnostics.variables && alert.actions.includes("diagnostics"),
      ) && diagnosticsResult}
    </Stack>
  );
}

// Use the affected setting to tell the reader how to resolve a device alert.
const DEVICE_FIXES = [
  "runtime",
  "declaration",
  "image",
  "snapshot",
  "building",
  "filesystem",
] as const;
// A workspace key the provider refused says why, which decides what to do.
const KEY_ALERTS = new Set<SystemAlert["code"]>(["credential_llm", "credential_jev"]);
const KEY_REFUSALS = ["authentication", "credit"] as const;

export function systemAlertMessage(
  t: TFunction,
  alert: SystemAlert,
  machine: string,
  providers: ProviderOption[] = [],
) {
  const message = t(`systemAlerts.codes.${alert.code}`, {
    person: alert.person_id || t("systemAlerts.unknownMember"),
    command: alert.command || t("systemAlerts.unknownCommand"),
    provider:
      providers.find((provider) => provider.name === alert.provider)?.title || alert.provider,
    count: alert.occurrence_count,
    machine,
  });
  const refusal = KEY_REFUSALS.find((reason) => reason === alert.reason);
  if (KEY_ALERTS.has(alert.code) && refusal) {
    return `${message} ${t(`systemAlerts.keyRefusals.${refusal}`)}`;
  }
  const fix = DEVICE_FIXES.find((part) => part === alert.setting);
  if (alert.code !== "agent_environment_unavailable" || !fix) return message;
  return `${message} ${t(`systemAlerts.environmentFix.${fix}`, { machine })}`;
}

export function systemAlertSetupTarget(alert: SystemAlert): string {
  if (alert.code === "agent_environment_unavailable" && alert.setting === "declaration") {
    const search = new URLSearchParams({
      section: "environment",
      focus: "agent-environment-declaration",
    });
    return `/setup?${search.toString()}`;
  }
  if (
    alert.code === "agent_environment_slot_blocked" ||
    (alert.code === "agent_environment_unavailable" && alert.setting === "filesystem")
  ) {
    const search = new URLSearchParams({
      section: "environment",
      focus: "grants-device",
    });
    return `/setup?${search.toString()}`;
  }
  if (
    alert.code === "agent_environment_unavailable" ||
    alert.code === "agent_environment_image_differs" ||
    alert.code === "agent_environment_tool_unavailable"
  ) {
    // The device's environment card, at the row that is the problem: the
    // runtime, the base image, or the snapshot for the device, the tool's
    // own row for a tool.
    const focus =
      alert.code === "agent_environment_tool_unavailable" && alert.command
        ? `agent-environment-tool-${alert.command}`
        : alert.code === "agent_environment_image_differs" ||
            alert.setting === "runtime" ||
            alert.setting === "image"
          ? `agent-environment-${alert.code === "agent_environment_image_differs" ? "image" : alert.setting}`
          : "agent-environment-snapshot";
    return `/setup?${new URLSearchParams({ section: "environment", focus }).toString()}`;
  }
  if (KEY_ALERTS.has(alert.code)) {
    return `/setup?${new URLSearchParams({ section: "intelligence" }).toString()}`;
  }
  if (!["credential", "credential_missing"].includes(alert.code) || !alert.person_id) {
    return "/setup";
  }
  // The member's account with the provider whose credential failed.
  const search = new URLSearchParams({
    section: "members",
    person_id: alert.person_id,
    tab: alert.provider,
  });
  return `/setup?${search.toString()}`;
}

// A NavLink that routes through the app-wide navigation guard so a page with
// unsaved changes (e.g. the command editor) can confirm before the sidebar
// discards its buffer.
function GuardedNavLink({
  to,
  active,
  icon,
  label,
  children,
}: {
  to: string;
  active?: boolean;
  icon: ReactNode;
  label: string;
  children?: ReactNode;
}) {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const compact = useSidebarCompact();
  const isActive = active || pathname === to;
  return (
    <Tooltip label={label} position="right" disabled={!compact}>
      <Link
        to={to}
        aria-current={isActive ? "page" : undefined}
        className={isActive ? "nav-item active" : "nav-item"}
        onClick={(event) => {
          if (
            event.button !== 0 ||
            event.metaKey ||
            event.ctrlKey ||
            event.shiftKey ||
            event.altKey
          )
            return;
          event.preventDefault();
          requestNavigation(() => navigate(to));
        }}
      >
        {icon}
        <span className="nav-item-label">{label}</span>
        {children}
      </Link>
    </Tooltip>
  );
}

function NavStatusIndicator({ state, label }: { state: NavRuntimeState; label: string }) {
  if (state === "stopped") {
    return null;
  }
  return (
    <span
      aria-label={label}
      className={`nav-status-indicator ${state}`}
      role="status"
      title={label}
    />
  );
}

function serviceRuntimeNavState(status: RuntimeStatus | undefined): NavRuntimeState {
  if (!status) {
    return "stopped";
  }
  if (runtimeUnitsStopping(status)) {
    return "stopping";
  }
  const nonManualWorkRunning = (status.active_works ?? []).some((work) => work.source !== "manual");
  if (status.scheduler.running || status.events.running || nonManualWorkRunning) {
    return "running";
  }
  return "stopped";
}

function commandRuntimeNavState(status: RuntimeStatus | undefined): NavRuntimeState {
  const manualWorkRunning = (status?.active_works ?? []).some((work) => work.source === "manual");
  if (!manualWorkRunning) {
    return "stopped";
  }
  return status && runtimeUnitsStopping(status) ? "stopping" : "running";
}

function runtimeUnitsStopping(status: RuntimeStatus) {
  return (
    status.scheduler.state === "stopping" ||
    status.events.state === "stopping" ||
    isStopTimeoutPending(status.scheduler) ||
    isStopTimeoutPending(status.events)
  );
}

function ConfiguredRoute({
  configured,
  loading,
  scope,
}: {
  configured: boolean;
  loading: boolean;
  scope: string;
}) {
  if (loading) {
    return null;
  }
  return configured ? (
    <MemberStatusPage workspace={workspaceFromPath(scope)} />
  ) : (
    <Navigate replace to={scope + "/setup"} />
  );
}

const SERVICE_SETTINGS_QUERY_KEY = ["service-settings"];

// The service settings live on the server, so every screen and
// `guildbotics service start` run with the same ones. A change shows at once, only
// the change is sent, and changes are saved in the order made. While any is
// on its way -- also one made before this screen was opened again -- the
// changes in the QueryClient are the truth: the screen does not read the
// server, which still has what they replace, and a start waits for them.
function useServiceSettings() {
  const queryClient = useQueryClient();
  const saving = useIsMutating({ mutationKey: SERVICE_SETTINGS_QUERY_KEY }) > 0;
  const query = useQuery({
    queryKey: SERVICE_SETTINGS_QUERY_KEY,
    queryFn: getServiceSettings,
    enabled: !saving,
  });
  const mutation = useMutation({
    mutationKey: SERVICE_SETTINGS_QUERY_KEY,
    scope: { id: "service-settings" },
    mutationFn: (change: Partial<ServiceSettings>) => updateServiceSettings(change),
    // Read the saved settings back once the last change has landed.
    onSettled: () => {
      if (queryClient.isMutating({ mutationKey: SERVICE_SETTINGS_QUERY_KEY }) === 1) {
        void queryClient.invalidateQueries({ queryKey: SERVICE_SETTINGS_QUERY_KEY });
      }
    },
  });
  // Why the latest change failed, whichever screen made it.
  const changes = useMutationState({
    filters: { mutationKey: SERVICE_SETTINGS_QUERY_KEY },
    select: (change) => change.state,
  });
  const latestChange = changes[changes.length - 1];
  const save = (change: Partial<ServiceSettings>) => {
    const current = queryClient.getQueryData<ServiceSettings>(SERVICE_SETTINGS_QUERY_KEY);
    if (!current) {
      return;
    }
    // A read already under way would bring back what this change replaces.
    void queryClient.cancelQueries({ queryKey: SERVICE_SETTINGS_QUERY_KEY });
    queryClient.setQueryData(SERVICE_SETTINGS_QUERY_KEY, { ...current, ...change });
    mutation.mutate(change);
  };
  return {
    settings: query.data,
    loadError: query.error,
    save,
    saving,
    saveError: latestChange?.status === "error" ? latestChange.error : null,
  };
}

function ServicePage() {
  const { t, i18n } = useTranslation();
  const queryClient = useQueryClient();
  const { settings, loadError, save, saving, saveError } = useServiceSettings();
  // At least one source runs: the last one left on cannot be switched off.
  const onlySource = settings
    ? [settings.scheduled, settings.routine, settings.event_queue].filter(Boolean).length === 1
    : false;
  const config = useQuery({ queryKey: ["config"], queryFn: getConfigStatus });
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam, retry: false });
  const scheduler = useQuery({
    queryKey: ["scheduler"],
    queryFn: getSchedulerStatus,
    refetchInterval: 5000,
  });
  const schedulerStatus = scheduler.data?.scheduler;
  const memberPullRequests = useQuery({
    queryKey: ["memberPullRequests", schedulerStatus?.started_at, i18n.language],
    queryFn: getMemberPullRequests,
    enabled: schedulerStatus?.state === "running",
    refetchInterval: 5000,
  });
  const hasProjectConfig = Boolean(config.data?.project_file_exists);

  const startMutation = useMutation({
    mutationFn: () => startScheduler(),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["scheduler"] }),
  });
  const stopMutation = useMutation({
    mutationFn: () => stopScheduler(),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["scheduler"] }),
  });
  const forceStopMutation = useMutation({
    mutationFn: () => stopScheduler({ force: true }),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["scheduler"] }),
  });
  const activeWorks = scheduler.data?.active_works ?? [];
  const activeMembers = team.data?.members.filter((member) => member.is_active) ?? [];
  const runtimeRunning = scheduler.data?.has_active_work ?? false;
  const runtimeStarting = Boolean(
    startMutation.isPending ||
    scheduler.data?.scheduler.state === "starting" ||
    scheduler.data?.events.state === "starting",
  );
  const runtimeStopPending = Boolean(
    isStopTimeoutPending(scheduler.data?.scheduler) || isStopTimeoutPending(scheduler.data?.events),
  );
  const runtimeStopping = Boolean(
    stopMutation.isPending ||
    forceStopMutation.isPending ||
    runtimeStopPending ||
    scheduler.data?.scheduler.state === "stopping" ||
    scheduler.data?.events.state === "stopping",
  );
  const runtimeBusy = Boolean(runtimeStarting || runtimeStopping);
  const runtimeActive = Boolean(runtimeRunning || runtimeBusy);
  const showStopAction = Boolean(runtimeRunning || runtimeStopping);
  // A start reads the saved settings, so it waits for the last change to land.
  const startDisabled = !hasProjectConfig || runtimeActive || !settings || saving;
  // Settings stay editable while the service runs -- a service `guildbotics
  // start` runs has no stopped screen to edit them on -- and apply at the
  // next start.
  const sourceSwitchDisabled = (enabled: boolean | undefined) =>
    !settings || (Boolean(enabled) && onlySource);
  const stopDisabled = !runtimeActive;

  return (
    <Stack gap="lg">
      <Group justify="space-between">
        <Title order={2}>{t("service.title")}</Title>
        {showStopAction ? (
          <Group gap="xs">
            <Button
              leftSection={<Square size={16} />}
              loading={stopMutation.isPending}
              variant="default"
              disabled={stopDisabled || stopMutation.isPending}
              onClick={() => stopMutation.mutate()}
            >
              {t("overview.stop")}
            </Button>
            {runtimeStopping ? (
              <Button
                color="danger"
                leftSection={<TriangleAlert size={16} />}
                loading={forceStopMutation.isPending}
                variant="light"
                disabled={stopDisabled || forceStopMutation.isPending}
                onClick={() => forceStopMutation.mutate()}
              >
                {t("overview.forceStop")}
              </Button>
            ) : null}
          </Group>
        ) : (
          <Button
            leftSection={<Play size={16} />}
            loading={runtimeStarting}
            disabled={startDisabled}
            onClick={() => startMutation.mutate()}
          >
            {t("overview.start")}
          </Button>
        )}
      </Group>

      {!hasProjectConfig ? (
        <Alert color="warning" title={t("overview.setupRequiredTitle")}>
          <Group justify="space-between" align="center">
            <Text size="sm">{t("overview.setupRequiredBody")}</Text>
            <Button component={WorkspaceNavLink} to="/setup" variant="light">
              {t("overview.openSetup")}
            </Button>
          </Group>
        </Alert>
      ) : null}

      {loadError ? (
        <Alert color="danger" title={t("service.loadError")}>
          {loadError.message}
        </Alert>
      ) : null}

      {activeWorks.length > 0 ? <ActiveWorkNotice works={activeWorks} /> : null}

      {runtimeActive ? (
        <Text c="dimmed" size="sm">
          {t("service.settingsApplyAtNextStart")}
        </Text>
      ) : null}

      <Card withBorder radius="md" p="lg">
        <Stack>
          <div className="service-unit-grid">
            <ServiceRuntimeSection
              title={t("overview.routineSourceCard.title")}
              description={t("overview.routineSourceCard.description")}
              unit={scheduler.data?.scheduler}
              state={sourceState(
                scheduler.data?.scheduler,
                scheduler.data?.scheduler.routine_source_enabled,
              )}
              enabled={Boolean(settings?.routine)}
              disabled={sourceSwitchDisabled(settings?.routine)}
              switchLabel={t("service.sourceTarget")}
              onEnabledChange={(routine) => save({ routine })}
              rows={[
                [
                  t("overview.routineSourceCard.status"),
                  sourceEnabledLabel(
                    t,
                    scheduler.data?.scheduler.routine_source_enabled ?? settings?.routine,
                  ),
                ],
              ]}
            >
              <Stack gap="xs">
                <Group>
                  <Button
                    component={WorkspaceNavLink}
                    to="/setup?section=members&tab=patrol"
                    variant="light"
                  >
                    {t("overview.openMemberPatrolSettings")}
                  </Button>
                </Group>
                <NumberInput
                  label={t("overview.routineIntervalMinutes")}
                  min={1}
                  max={1440}
                  step={1}
                  allowDecimal={false}
                  clampBehavior="strict"
                  disabled={!settings?.routine}
                  value={settings?.routine_interval_minutes ?? ""}
                  onChange={(value) => {
                    if (typeof value === "number") {
                      save({ routine_interval_minutes: value });
                    }
                  }}
                />
              </Stack>
            </ServiceRuntimeSection>
            <ServiceRuntimeSection
              title={t("overview.eventsCard.title")}
              description={t("overview.eventsCard.description")}
              unit={scheduler.data?.events}
              state={eventSourceState(scheduler.data?.scheduler, scheduler.data?.events)}
              enabled={Boolean(settings?.event_queue)}
              disabled={sourceSwitchDisabled(settings?.event_queue)}
              switchLabel={t("service.sourceTarget")}
              onEnabledChange={(event_queue) => save({ event_queue })}
              rows={[
                [
                  t("overview.eventsCard.subscriptions"),
                  String(scheduler.data?.events.subscription_count ?? 0),
                ],
                [
                  t("overview.eventsCard.processed"),
                  t("overview.eventsCard.processedValue", {
                    drained: scheduler.data?.events.events_drained_count ?? 0,
                    failures: scheduler.data?.events.cycle_failure_count ?? 0,
                  }),
                ],
                [
                  t("overview.eventsCard.workers"),
                  t("overview.eventsCard.workerValue", {
                    workers: scheduler.data?.scheduler.event_queue_source_enabled
                      ? (scheduler.data?.scheduler.worker_count ?? 0)
                      : 0,
                  }),
                ],
              ]}
            >
              <ChatReceiveResetControl disabled={runtimeActive} />
            </ServiceRuntimeSection>
            <ServiceRuntimeSection
              title={t("overview.scheduledSourceCard.title")}
              description={t("overview.scheduledSourceCard.description")}
              unit={scheduler.data?.scheduler}
              state={sourceState(
                scheduler.data?.scheduler,
                scheduler.data?.scheduler.scheduled_source_enabled,
              )}
              enabled={Boolean(settings?.scheduled)}
              disabled={sourceSwitchDisabled(settings?.scheduled)}
              switchLabel={t("service.sourceTarget")}
              onEnabledChange={(scheduled) => save({ scheduled })}
              rows={[
                [
                  t("overview.scheduledSourceCard.status"),
                  sourceEnabledLabel(
                    t,
                    scheduler.data?.scheduler.scheduled_source_enabled ?? settings?.scheduled,
                  ),
                ],
              ]}
            >
              <Group>
                <Button
                  component={WorkspaceNavLink}
                  to="/setup?section=members&tab=patrol"
                  variant="light"
                >
                  {t("overview.openMemberPatrolSettings")}
                </Button>
              </Group>
            </ServiceRuntimeSection>
            <ServiceRuntimeSection
              title={t("overview.workerCard.title")}
              description={t("overview.workerCard.description")}
              unit={scheduler.data?.scheduler}
              state={scheduler.data?.scheduler.state}
              rows={[
                [
                  t("overview.workerCard.workers"),
                  t("overview.workerCard.workerValue", {
                    workers: scheduler.data?.scheduler.worker_count ?? 0,
                    members: scheduler.data?.scheduler.active_member_count ?? activeMembers.length,
                  }),
                ],
                [
                  t("overview.workerCard.sources"),
                  workerSourceStatusLabel(t, scheduler.data?.scheduler, {
                    scheduled: Boolean(settings?.scheduled),
                    routine: Boolean(settings?.routine),
                    eventQueue: Boolean(settings?.event_queue),
                  }),
                ],
              ]}
            >
              <NumberInput
                label={t("overview.maxConsecutiveErrors")}
                min={1}
                max={20}
                step={1}
                allowDecimal={false}
                clampBehavior="strict"
                disabled={!settings}
                value={settings?.max_consecutive_errors ?? ""}
                onChange={(value) => {
                  if (typeof value === "number") {
                    save({ max_consecutive_errors: value });
                  }
                }}
              />
              <NumberInput
                label={t("service.openPullRequestLimit")}
                description={t("service.openPullRequestLimitDescription")}
                min={1}
                max={20}
                allowDecimal={false}
                clampBehavior="strict"
                disabled={!settings}
                value={settings?.max_open_pull_requests ?? ""}
                onChange={(value) => {
                  if (typeof value === "number") save({ max_open_pull_requests: value });
                }}
              />
              {schedulerStatus?.state === "running" &&
                (memberPullRequests.isError ? (
                  <Text c="danger">
                    {t("service.pullRequestsLoadError", {
                      reason: memberPullRequests.error.message,
                    })}
                  </Text>
                ) : (
                  Object.entries(memberPullRequests.data ?? {}).map(([personId, load]) => {
                    const person =
                      activeMembers.find((member) => member.person_id === personId)?.name ??
                      personId;
                    return (
                      <Text key={personId}>
                        {"error" in load
                          ? t("service.pullRequestCountError", { person, reason: load.error })
                          : `${t("service.pullRequestLoad", { person, ...load })} — ${t(
                              load.deferred
                                ? "service.pullRequestDeferred"
                                : "service.pullRequestAvailable",
                            )}`}
                      </Text>
                    );
                  })
                ))}
            </ServiceRuntimeSection>
          </div>
          <ServiceSwitchSetting
            title={t("service.startWithServer.title")}
            description={t("service.startWithServer.description")}
            enabled={Boolean(settings?.start_with_server)}
            disabled={!settings}
            onChange={(start_with_server) => save({ start_with_server })}
          />
          <ServiceSwitchSetting
            title={t("service.keepAwake.title")}
            description={t("service.keepAwake.description")}
            serverMachine
            enabled={Boolean(settings?.keep_awake)}
            disabled={!settings}
            onChange={(keep_awake) => save({ keep_awake })}
          />
          {saveError ? (
            <Alert color="danger" title={t("service.saveError")}>
              {saveError.message}
            </Alert>
          ) : null}
          {startMutation.error ? (
            <Alert color="danger" title={t("overview.startError")}>
              {startMutation.error.message}
            </Alert>
          ) : null}
          {stopMutation.error || forceStopMutation.error ? (
            <Alert color="danger" title={t("overview.stopError")}>
              {(stopMutation.error ?? forceStopMutation.error)?.message}
            </Alert>
          ) : null}
        </Stack>
      </Card>
    </Stack>
  );
}

function DiagnosticsPage() {
  const { t } = useTranslation();
  const [searchParams, setSearchParams] = useSearchParams();
  const activeTab = diagnosticsTabFromSearch(searchParams.get("tab"));
  const memoryFocus = memoryFocusFromSearch(searchParams);
  const team = useQuery({ queryKey: ["team"], queryFn: getTeam, retry: false });

  const changeDiagnosticsTab = (value: string | null) => {
    const next = new URLSearchParams(searchParams);
    const tab = diagnosticsTabFromSearch(value);
    if (tab === "memory") {
      clearMemoryFocusSearchParams(next);
    }
    if (tab === "executions") {
      next.delete("tab");
    } else {
      next.set("tab", tab);
    }
    setSearchParams(next);
  };
  return (
    <Stack className="diagnostics-page workspace-fill" gap="lg">
      <Group justify="space-between">
        <div>
          <Title order={2}>{t("diagnostics.title")}</Title>
        </div>
        <Button
          leftSection={<Sparkles size={15} />}
          variant="light"
          onClick={() => {
            const next = new URLSearchParams(searchParams);
            next.set("tab", "executions");
            next.set("assist", "1");
            setSearchParams(next);
          }}
        >
          {t("diagnostics.troubleshooting.open")}
        </Button>
      </Group>
      <Tabs className="diagnostics-tabs" value={activeTab} onChange={changeDiagnosticsTab}>
        <Tabs.List>
          <Tabs.Tab value="executions">{t("diagnostics.tabs.executions")}</Tabs.Tab>
          <Tabs.Tab value="memory">{t("diagnostics.tabs.memory")}</Tabs.Tab>
          <Tabs.Tab value="settings">{t("diagnostics.tabs.settings")}</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel className="diagnostics-fill-panel" value="executions" pt="md">
          <TraceExplorer members={team.data?.members ?? []} />
        </Tabs.Panel>
        <Tabs.Panel className="diagnostics-fill-panel" value="memory" pt="md">
          <MemoryEventsPanel
            key={memoryFocusKey(memoryFocus)}
            members={team.data?.members ?? []}
            focus={memoryFocus}
          />
        </Tabs.Panel>
        <Tabs.Panel value="settings" pt="md">
          <Card withBorder radius="md" p="lg">
            <Stack gap="md">
              <RuntimeDebugSettings />
              <TranscriptSettingsPanel />
            </Stack>
          </Card>
        </Tabs.Panel>
      </Tabs>
    </Stack>
  );
}

function diagnosticsTabFromSearch(value: string | null): DiagnosticsTab {
  return value && DIAGNOSTICS_TABS.has(value as DiagnosticsTab)
    ? (value as DiagnosticsTab)
    : "executions";
}

function memoryFocusFromSearch(searchParams: URLSearchParams): MemoryEventFocus {
  return {
    docId: searchParams.get("doc_id") ?? "",
    traceId: searchParams.get("memory_trace_id") ?? "",
    timestamp: searchParams.get("timestamp") ?? "",
    action: searchParams.get("action") ?? "",
    personId: searchParams.get("person_id") ?? "",
  };
}

const TRACE_SOURCES = [
  "all",
  "interactive",
  "routine",
  "scheduled",
  "event_listener",
  "manual",
  "diagnostics",
] as const;

const RECORD_FILTERS = ["all", "error", "ai", "memory", "event", "log"] as const;

// The Global/system view only holds unscoped events and logs: AI io records
// always run inside a trace, and memory records are merged into per-trace
// detail only, so those filters can never match there.
const GLOBAL_RECORD_FILTERS = ["all", "error", "event", "log"] as const;

export type RecordScopeFilter = {
  kind: "span" | "call" | "subtree";
  value: string;
  label: string;
};

// Sentinel selection for the pinned "Global / system" view, which shows
// unscoped records (service lifecycle events + global logs) that do not belong
// to any trace.
const GLOBAL_TRACE_ID = "__global__";

function traceIdsFromSearch(searchParams: URLSearchParams): string[] {
  const rawValues = searchParams.getAll("trace_ids");
  const commaValue = searchParams.get("trace_ids");
  const values = rawValues.length > 0 ? rawValues : commaValue ? [commaValue] : [];
  return Array.from(
    new Set(
      values
        .flatMap((value) => value.split(","))
        .map((value) => value.trim())
        .filter((value) => value.length > 0),
    ),
  );
}

function compositeTraceRecords(details: TraceDetailResponse[]): TraceRecord[] {
  return details
    .flatMap((detail) => detail.records)
    .sort((left, right) => timestampMillis(left.timestamp) - timestampMillis(right.timestamp));
}

function compositeTraceSummary(
  details: TraceDetailResponse[],
  traceIds: string[],
  t: TFunction,
): TraceSummary | null {
  if (traceIds.length === 0) {
    return null;
  }
  const summaries = details.map((detail) => detail.summary).filter(Boolean) as TraceSummary[];
  const records = compositeTraceRecords(details);
  const startedAt =
    minTimestamp([
      ...summaries.map((summary) => summary.started_at),
      ...records.map((record) => record.timestamp),
    ]) ?? "";
  const updatedAt =
    maxTimestamp([
      ...summaries.map((summary) => summary.updated_at),
      ...records.map((record) => record.timestamp),
    ]) ?? startedAt;
  return {
    trace_id: traceIds.join(","),
    source: "",
    person_id: "",
    command: "",
    workflow: "",
    title: t("diagnostics.executions.compositeTitle"),
    started_at: startedAt,
    updated_at: updatedAt,
    status: compositeTraceStatus(summaries),
    event_count: summaries.reduce((total, summary) => total + summary.event_count, 0),
    log_count: summaries.reduce((total, summary) => total + summary.log_count, 0),
    error_count: summaries.reduce((total, summary) => total + summary.error_count, 0),
    span_count: summaries.reduce((total, summary) => total + summary.span_count, 0),
    attributes: {},
  };
}

function compositeTraceStatus(summaries: TraceSummary[]): TraceSummary["status"] {
  if (
    summaries.some(
      (summary) =>
        summary.status === "failed" ||
        summary.status === "abandoned" ||
        summary.status === "incomplete",
    )
  ) {
    return "failed";
  }
  if (summaries.some((summary) => summary.status === "running")) {
    return "running";
  }
  if (summaries.some((summary) => summary.status === "retry_scheduled")) {
    return "retry_scheduled";
  }
  if (summaries.some((summary) => summary.status === "awaiting_checks")) {
    return "awaiting_checks";
  }
  if (summaries.length > 0 && summaries.every((summary) => summary.status === "success")) {
    return "success";
  }
  return "info";
}

function minTimestamp(values: string[]): string | null {
  return extremeTimestamp(values, Math.min);
}

function maxTimestamp(values: string[]): string | null {
  return extremeTimestamp(values, Math.max);
}

function extremeTimestamp(
  values: string[],
  select: (...values: number[]) => number,
): string | null {
  const parsed = values
    .map((value) => ({ value, millis: timestampMillis(value) }))
    .filter((item) => Number.isFinite(item.millis));
  if (parsed.length === 0) {
    return null;
  }
  const target = select(...parsed.map((item) => item.millis));
  return parsed.find((item) => item.millis === target)?.value ?? null;
}

function timestampMillis(value: string): number {
  const millis = Date.parse(value);
  return Number.isNaN(millis) ? Number.POSITIVE_INFINITY : millis;
}

type MemoryEventFilters = {
  personId: string;
  action: string;
  query: string;
  docId: string;
  traceId: string;
};

function MemoryEventsPanel({
  members,
  focus,
}: {
  members: Array<{ person_id: string; name: string; person_type?: string }>;
  focus: MemoryEventFocus;
}) {
  const { t } = useTranslation();
  const [selectedId, setSelectedId] = useState("");
  const [searchInput, setSearchInput] = useState("");
  const [filters, setFilters] = useState<MemoryEventFilters>({
    personId: focus.personId || MEMORY_FILTER_ALL,
    action: focus.action || MEMORY_FILTER_ALL,
    query: "",
    docId: focus.docId,
    traceId: focus.traceId,
  });
  const memoryEvents = useQuery({
    queryKey: ["diagnostics-memory-events", filters],
    queryFn: () =>
      getMemoryEvents({
        personId: filters.personId === MEMORY_FILTER_ALL ? undefined : filters.personId,
        action: filters.action === MEMORY_FILTER_ALL ? undefined : filters.action,
        docId: filters.docId || undefined,
        traceId: filters.traceId || undefined,
        query: filters.query.trim() || undefined,
        limit: MEMORY_EVENT_LIMIT,
      }),
    refetchInterval: 5000,
  });
  const events = sortMemoryEventsDescending(memoryEvents.data?.events ?? []);
  const selectableMembers = members.filter((member) => member.person_type !== "human");
  const selectedEvent =
    events.find((event) => memoryEventKey(event) === selectedId) ??
    events.find((event) => memoryEventMatchesFocus(event, focus)) ??
    events[0] ??
    null;
  const selectedKey = selectedEvent ? memoryEventKey(selectedEvent) : "";
  const updateFilters = (next: MemoryEventFilters) => {
    setFilters(next);
    setSelectedId("");
  };
  const applySearch = () => {
    updateFilters({ ...filters, query: searchInput });
  };
  const clearSearch = () => {
    setSearchInput("");
    updateFilters({ ...filters, query: "" });
  };
  const changePerson = (value: string | null) => {
    updateFilters({ ...filters, personId: value ?? MEMORY_FILTER_ALL });
  };
  const changeAction = (value: string | null) => {
    updateFilters({ ...filters, action: value ?? MEMORY_FILTER_ALL });
  };
  const submitOnEnter = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.key === "Enter") {
      applySearch();
    }
  };
  const hasSearch = Boolean(searchInput || filters.query);
  return (
    <Card className="diagnostics-fill-card memory-fill-card" withBorder radius="md" p="lg">
      <div className="memory-header">
        <div>
          <Title order={3}>{t("diagnostics.memory.title")}</Title>
          <Text c="dimmed" size="sm">
            {t("diagnostics.memory.description")}
          </Text>
        </div>
      </div>
      <div className="memory-toolbar">
        <Select
          aria-label={t("diagnostics.memory.person")}
          data={[
            { value: MEMORY_FILTER_ALL, label: t("diagnostics.memory.allPeople") },
            ...selectableMembers.map((member) => ({
              value: member.person_id,
              label: `${member.name} (${member.person_id})`,
            })),
          ]}
          value={filters.personId}
          onChange={changePerson}
        />
        <Select
          aria-label={t("diagnostics.memory.action")}
          data={[
            { value: MEMORY_FILTER_ALL, label: t("diagnostics.memory.allActions") },
            ...["record", "recall", "get", "touch", "update", "archive", "promote"].map(
              (action) => ({
                value: action,
                label: memoryActionLabel(t, action),
              }),
            ),
          ]}
          value={filters.action}
          onChange={changeAction}
        />
        <TextInput
          className="exec-search"
          aria-label={t("diagnostics.memory.search")}
          placeholder={t("diagnostics.memory.searchPlaceholder")}
          leftSection={<Search size={15} />}
          rightSection={
            hasSearch ? (
              <ActionIcon
                size="sm"
                variant="transparent"
                color="neutral"
                aria-label={t("diagnostics.memory.searchClear")}
                onClick={clearSearch}
              >
                <XCircle size={16} />
              </ActionIcon>
            ) : null
          }
          rightSectionPointerEvents="auto"
          value={searchInput}
          onChange={(event) => setSearchInput(event.currentTarget.value)}
          onKeyDown={submitOnEnter}
        />
      </div>
      <div className="diagnostics-count">
        <Text size="sm">
          <b>{t("diagnostics.memory.displayed")}</b>{" "}
          {t("diagnostics.memory.displayedValue", {
            count: events.length,
            limit: MEMORY_EVENT_LIMIT,
          })}
        </Text>
      </div>
      <div className="memory-grid">
        <div className="memory-list">
          {memoryEvents.error ? (
            <Alert color="danger" title={t("diagnostics.memory.loadError")}>
              {memoryEvents.error.message}
            </Alert>
          ) : events.length === 0 ? (
            <div className="empty-row">{t("diagnostics.memory.empty")}</div>
          ) : (
            events.map((event) => (
              <button
                type="button"
                className={
                  memoryEventKey(event) === selectedKey
                    ? "memory-row memory-row-active"
                    : "memory-row"
                }
                key={memoryEventKey(event)}
                onClick={() => setSelectedId(memoryEventKey(event))}
              >
                <div className="memory-row-top">
                  <Badge color={memoryActionColor(event.action)} variant="light">
                    {memoryActionLabel(t, event.action)}
                  </Badge>
                  <Badge variant="outline">{event.scope || "memory"}</Badge>
                  <span className="memory-row-time">{formatDateTime(event.timestamp)}</span>
                </div>
                <Text className="memory-row-title" fw={600} size="sm" lineClamp={1}>
                  {event.title || event.doc_id || memoryActionLabel(t, event.action)}
                </Text>
                <div className="memory-row-meta">
                  <Group gap={4} align="center" style={{ display: "inline-flex" }}>
                    <Avatar
                      src={event.person_id ? memberAvatarUrl(event.person_id) : undefined}
                      size={16}
                      radius="xl"
                    >
                      {event.person_id ? event.person_id.substring(0, 2).toUpperCase() : "—"}
                    </Avatar>
                    <span>{event.person_id || "—"}</span>
                  </Group>
                  <span>
                    {event.doc_id ||
                      (event.result_count !== null
                        ? t("diagnostics.memory.searchHits", { count: event.result_count })
                        : "—")}
                  </span>
                </div>
                {event.summary ? (
                  <Text c="dimmed" size="xs" lineClamp={2}>
                    {event.summary}
                  </Text>
                ) : null}
              </button>
            ))
          )}
        </div>
        <div className="memory-detail">
          {selectedEvent ? <MemoryEventDetail event={selectedEvent} /> : null}
        </div>
      </div>
    </Card>
  );
}

function MemoryEventDetail({ event }: { event: MemoryEvent }) {
  const { t } = useTranslation();
  const sourceText = memorySourceSummary(event.source);
  const rows = (
    [
      [t("diagnostics.memory.fields.person"), event.person_id],
      [t("diagnostics.memory.fields.docId"), event.doc_id],
      [t("diagnostics.memory.fields.scope"), event.scope],
      [t("diagnostics.memory.fields.kind"), event.kind],
      [t("diagnostics.memory.fields.path"), event.path],
      [t("diagnostics.memory.fields.trace"), event.trace_id ?? ""],
      [t("diagnostics.memory.fields.run"), event.run_id],
      [t("diagnostics.memory.fields.taskRun"), event.task_run_id],
      [t("diagnostics.memory.fields.changed"), event.changed_fields.join(", ")],
      [t("diagnostics.memory.fields.queryKeywords"), event.query_keywords.join(", ")],
      [
        t("diagnostics.memory.fields.resultCount"),
        event.result_count === null ? "" : String(event.result_count),
      ],
      [
        t("diagnostics.memory.fields.duration"),
        event.duration_ms === null ? "" : formatDuration(event.duration_ms),
      ],
      [t("diagnostics.memory.fields.source"), sourceText],
    ] as [string, string][]
  ).filter(([, value]) => value);
  return (
    <Stack gap="sm">
      <Group justify="space-between" align="flex-start" style={{ width: "100%" }}>
        <div
          className="memory-detail-head"
          style={{ borderBottom: "none", flex: 1, minWidth: 0, paddingBottom: 0 }}
        >
          <Group gap="xs">
            <Badge color={memoryActionColor(event.action)} variant="light">
              {memoryActionLabel(t, event.action)}
            </Badge>
            <Text c="dimmed" size="xs">
              {formatDateTime(event.timestamp) || "—"}
            </Text>
          </Group>
          <Title order={4}>
            {event.title || event.doc_id || memoryActionLabel(t, event.action)}
          </Title>
          {event.summary ? (
            <Text c="dimmed" size="sm">
              {event.summary}
            </Text>
          ) : null}
        </div>
        {event.person_id && (
          <Avatar
            src={memberAvatarUrl(event.person_id)}
            size="lg"
            radius="md"
            style={{ marginLeft: "16px", flexShrink: 0 }}
          >
            {event.person_id.substring(0, 2).toUpperCase()}
          </Avatar>
        )}
      </Group>
      <Divider />
      {event.body_preview ? (
        <div className="memory-preview">
          <Text fw={600} size="sm">
            {t("diagnostics.memory.bodyPreview")}
          </Text>
          <pre>{event.body_preview}</pre>
        </div>
      ) : null}
      {rows.length > 0 ? (
        <dl className="exec-record-meta memory-meta">
          {rows.map(([label, value]) => (
            <FragmentRow key={label} label={label} value={value} />
          ))}
        </dl>
      ) : null}
      {event.source.length > 0 ? (
        <details className="exec-record-raw">
          <summary>{t("diagnostics.memory.rawSource")}</summary>
          <pre className="command-output">{JSON.stringify(event.source, null, 2)}</pre>
        </details>
      ) : null}
    </Stack>
  );
}

/** The single right-edge panel of the executions view. */
type RightPanel = { kind: "record"; record: TraceRecord } | null;

/** Narrow the assistant's focus to the record the user asked about. */
function recordFocus(record: TraceRecord | null): Partial<TroubleshootingFocus> {
  if (!record) {
    return {};
  }
  return {
    span_id: record.span_id ?? "",
    call_id: record.call_id ?? "",
    record_timestamp: record.timestamp,
    record_type: record.type,
    record_message: record.message,
  };
}

function TraceExplorer({
  members,
}: {
  members: Array<{ person_id: string; name: string; person_type?: string }>;
}) {
  const { t } = useTranslation();
  const runnerLabel = useRunnerLabel();
  const executionPlace = (runner: string) =>
    runner === "hub-runner"
      ? t("diagnostics.executions.hub")
      : t("diagnostics.executions.runner", { name: runnerLabel(runner) });
  const [searchParams, setSearchParams] = useSearchParams();
  const focusedTraceId = searchParams.get("trace_id") ?? "";
  const compositeTraceIds = useMemo(() => traceIdsFromSearch(searchParams), [searchParams]);
  const isComposite = compositeTraceIds.length > 0;
  const [source, setSource] = useState("all");
  const [personId, setPersonId] = useState("all");
  const [searchInput, setSearchInput] = useState("");
  const [query, setQuery] = useState("");
  // The URL owns the selection rather than seeding a copy of it, so a link into
  // this route moves the view — the assistant's citations do exactly that.
  // Without a trace in the URL the pinned Global / system view is shown, so
  // unscoped records (service lifecycle events, global logs such as Slack
  // listener auth failures) are visible the moment the executions tab opens.
  // Global spans every source, so narrowing the filters leaves nothing selected.
  const selectedTraceId = isComposite
    ? null
    : focusedTraceId || (source === "all" && personId === "all" ? GLOBAL_TRACE_ID : null);
  const [recordFilter, setRecordFilter] = useState("all");
  const [recordScopeFilter, setRecordScopeFilter] = useState<RecordScopeFilter | null>(null);
  // Both the record detail and the troubleshooting assistant occupy the right
  // edge, so they are one mutually exclusive panel rather than two drawers
  // fighting over the same strip.
  const [rightPanel, setRightPanel] = useState<RightPanel>(null);
  const drawerRecord = rightPanel?.kind === "record" ? rightPanel.record : null;
  const assistantOpen = searchParams.get("assist") === "1";
  const [attrFilter, setAttrFilter] = useState<AttrFilter | null>(null);
  const isGlobal = !isComposite && selectedTraceId === GLOBAL_TRACE_ID;

  // A record handed to the assistant outlives the drawer it came from, so the
  // question keeps naming the record even after that drawer closes.
  const [assistantRecord, setAssistantRecord] = useState<TraceRecord | null>(null);
  const setAssistantOpen = (open: boolean, record: TraceRecord | null = null) => {
    const next = new URLSearchParams(searchParams);
    if (open) {
      next.set("assist", "1");
      setAssistantRecord(record);
      setRightPanel(null);
    } else {
      next.delete("assist");
      setAssistantRecord(null);
    }
    setSearchParams(next);
  };
  const showRecord = (record: TraceRecord | null) => {
    if (record && assistantOpen) {
      setAssistantOpen(false);
    }
    setRightPanel(record ? { kind: "record", record } : null);
  };

  const selectableMembers = members.filter((member) => member.person_type !== "human");

  const traces = useQuery({
    queryKey: ["diagnostics-traces", source, personId, query, attrFilter?.key, attrFilter?.value],
    queryFn: () =>
      getTraces({
        source: source === "all" ? undefined : source,
        personId: personId === "all" ? undefined : personId,
        query: query.trim() || undefined,
        attrKey: attrFilter?.key,
        attrValue: attrFilter?.value,
        limit: EXECUTION_LIMIT,
      }),
    refetchInterval: 5000,
  });
  const detail = useQuery({
    queryKey: ["diagnostics-trace", selectedTraceId],
    queryFn: () => (isGlobal ? getGlobalRecords() : getTraceDetail(selectedTraceId as string)),
    enabled: Boolean(selectedTraceId) && !isComposite,
    refetchInterval: selectedTraceId ? 5000 : false,
  });
  const compositeDetail = useQuery({
    queryKey: ["diagnostics-trace-composite", compositeTraceIds],
    queryFn: async () => Promise.all(compositeTraceIds.map((traceId) => getTraceDetail(traceId))),
    enabled: isComposite,
    refetchInterval: isComposite ? 5000 : false,
  });
  const traceItems = useMemo(() => traces.data?.traces ?? [], [traces.data]);
  const traceLabel = useCallback(
    (traceId: string) => {
      const trace = traceItems.find((item) => item.trace_id === traceId);
      return trace ? traceTitle(trace) : shortTraceId(traceId);
    },
    [traceItems],
  );
  const compositeSummary = useMemo(
    () => compositeTraceSummary(compositeDetail.data ?? [], compositeTraceIds, t),
    [compositeDetail.data, compositeTraceIds, t],
  );
  const selectedSummary = useMemo(() => {
    if (isComposite) {
      return compositeSummary;
    }
    return (
      traceItems.find((trace) => trace.trace_id === selectedTraceId) ?? detail.data?.summary ?? null
    );
  }, [isComposite, compositeSummary, traceItems, selectedTraceId, detail.data]);
  const selectedRunner = (detail.data?.summary ?? selectedSummary)?.runner;
  const selectedRunners = isComposite
    ? [
        ...new Set(
          (compositeDetail.data ?? []).flatMap(({ summary }) =>
            summary?.runner ? [summary.runner] : [],
          ),
        ),
      ]
    : selectedRunner
      ? [selectedRunner]
      : [];

  const troubleshootingFocus = useMemo<TroubleshootingFocus>(
    () => ({
      view: isGlobal ? "global" : "trace",
      trace_id: isGlobal ? "" : (selectedTraceId ?? ""),
      source: source === "all" ? "" : source,
      person_id: personId === "all" ? "" : personId,
      query: query.trim(),
      ...recordFocus(assistantRecord),
    }),
    [isGlobal, selectedTraceId, source, personId, query, assistantRecord],
  );
  const troubleshootingFocusLabel = assistantRecord
    ? t("diagnostics.troubleshooting.focusRecord", {
        record: tracePresentationLabel(t, assistantRecord.presentation),
      })
    : isGlobal
      ? t("diagnostics.troubleshooting.focusGlobal")
      : t("diagnostics.troubleshooting.focusTrace", {
          command: selectedSummary?.command || traceLabel(selectedTraceId ?? ""),
        });

  // The API returns records oldest-first; show them newest-first so a live
  // (polling) trace surfaces new records at the top without scrolling, matching
  // the descending order used by the rest of the diagnostics UI.
  const timelineRecords = isComposite
    ? compositeTraceRecords(compositeDetail.data ?? [])
    : (detail.data?.records ?? []);
  const hasMemoryRecords =
    !isComposite && timelineRecords.some((record) => record.kind === "memory");
  const records = timelineRecords
    .filter((record) => matchesRecordFilter(record, recordFilter))
    .filter((record) => matchesRecordScopeFilter(record, recordScopeFilter))
    .reverse();

  // Selecting a different execution resets its per-trace UI state (record
  // filter) at the event source rather than in an effect.
  const selectTrace = (traceId: string) => {
    const next = new URLSearchParams(searchParams);
    next.set("tab", "executions");
    next.delete("trace_ids");
    if (traceId === GLOBAL_TRACE_ID) {
      next.delete("trace_id");
    } else {
      next.set("trace_id", traceId);
    }
    setSearchParams(next);
    setRecordFilter("all");
    setRecordScopeFilter(null);
  };

  const changeSource = (value: string) => {
    setSource(value);
  };

  const changePerson = (value: string | null) => {
    setPersonId(value ?? "all");
  };

  const applySearch = () => {
    const parsed = parseTraceSearch(searchInput);
    setQuery(parsed.query);
    setAttrFilter(parsed.attrFilter);
  };
  const clearSearch = () => {
    setSearchInput("");
    setQuery("");
    setAttrFilter(null);
  };
  const applyAttrFilter = (filter: AttrFilter) => {
    setAttrFilter(filter);
  };
  const clearAttrFilter = () => {
    setAttrFilter(null);
  };
  const showGlobalEntry = source === "all" && !attrFilter && personId === "all";

  return (
    <Card className="diagnostics-fill-card executions-fill-card" withBorder radius="md" p="lg">
      <div className="exec-header">
        <Title order={3}>{t("diagnostics.executions.title")}</Title>
        <Text c="dimmed" size="sm">
          {t("diagnostics.executions.description")}
        </Text>
      </div>
      <div className="exec-toolbar">
        <Select
          aria-label={t("diagnostics.executions.person")}
          data={[
            { value: "all", label: t("diagnostics.executions.allPeople") },
            ...selectableMembers.map((member) => ({
              value: member.person_id,
              label: `${member.name} (${member.person_id})`,
            })),
          ]}
          value={personId}
          onChange={changePerson}
        />
        <Select
          aria-label={t("diagnostics.executions.source")}
          data={TRACE_SOURCES.map((value) => ({
            value,
            label: traceSourceLabel(t, value),
          }))}
          value={source}
          onChange={(val) => changeSource(val || "all")}
        />
        <TextInput
          className="exec-search"
          aria-label={t("diagnostics.executions.search")}
          placeholder={t("diagnostics.executions.searchPlaceholder")}
          leftSection={<Search size={15} />}
          rightSection={
            searchInput || query || attrFilter ? (
              <ActionIcon
                size="sm"
                variant="transparent"
                color="neutral"
                aria-label={t("diagnostics.executions.searchClear")}
                onClick={clearSearch}
              >
                <XCircle size={16} />
              </ActionIcon>
            ) : null
          }
          rightSectionPointerEvents="auto"
          value={searchInput}
          onChange={(event) => setSearchInput(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              applySearch();
            }
          }}
        />
        {attrFilter ? (
          <Badge
            className="exec-filter-pill"
            size="lg"
            variant="light"
            color="neutral"
            leftSection={<Ticket size={12} />}
            rightSection={
              <ActionIcon
                size="xs"
                variant="transparent"
                color="neutral"
                aria-label={t("diagnostics.executions.ticket.clear")}
                onClick={clearAttrFilter}
              >
                <XCircle size={14} />
              </ActionIcon>
            }
          >
            {attrFilter.label}
          </Badge>
        ) : null}
      </div>
      <div className="diagnostics-count">
        <Text size="sm">
          <b>{t("diagnostics.executions.displayed")}</b>{" "}
          {t("diagnostics.executions.displayedValue", {
            count: traceItems.length,
            limit: EXECUTION_LIMIT,
          })}
        </Text>
      </div>
      <div className="exec-grid">
        <div className="exec-list">
          {isComposite ? (
            <button
              type="button"
              className="exec-row exec-row-active exec-row-composite"
              onClick={() => {
                setRecordFilter("all");
                setRecordScopeFilter(null);
              }}
            >
              <div className="exec-row-top">
                <Badge size="sm" color="neutral" variant="light">
                  {t("diagnostics.executions.compositeBadge")}
                </Badge>
                <span className="exec-row-time">{compositeTraceIds.length}</span>
              </div>
              <Text className="exec-row-command" fw={600} size="sm">
                {t("diagnostics.executions.compositeTitle")}
              </Text>
              <div className="exec-row-meta">
                <span>
                  {t("diagnostics.executions.compositeSubtitle", {
                    count: compositeTraceIds.length,
                  })}
                </span>
              </div>
            </button>
          ) : null}
          {showGlobalEntry ? (
            <button
              type="button"
              className={
                isGlobal ? "exec-row exec-row-global exec-row-active" : "exec-row exec-row-global"
              }
              onClick={() => selectTrace(GLOBAL_TRACE_ID)}
            >
              <div className="exec-row-top">
                <Badge size="sm" color="neutral" variant="light">
                  {t("diagnostics.executions.global.badge")}
                </Badge>
              </div>
              <Text className="exec-row-command" fw={600} size="sm">
                {t("diagnostics.executions.global.title")}
              </Text>
              <div className="exec-row-meta">
                <span>{t("diagnostics.executions.global.subtitle")}</span>
              </div>
            </button>
          ) : null}
          {traceItems.length === 0 ? (
            <div className="empty-row">{t("diagnostics.executions.empty")}</div>
          ) : (
            traceItems.map((trace) => (
              <button
                type="button"
                key={trace.trace_id}
                className={
                  trace.trace_id === selectedTraceId ? "exec-row exec-row-active" : "exec-row"
                }
                onClick={() => selectTrace(trace.trace_id)}
              >
                <div className="exec-row-top">
                  <Badge size="sm" color={traceStatusColor(trace.status)} variant="light">
                    {t(`diagnostics.executions.status.${trace.status}`, {
                      defaultValue: trace.status,
                    })}
                  </Badge>
                  <Badge size="sm" variant="outline">
                    {traceSourceLabel(t, trace.source || "unknown")}
                  </Badge>
                  {ticketChipInfo(trace.attributes) ? (
                    <Badge size="sm" color="neutral" variant="light">
                      {ticketChipInfo(trace.attributes)?.label}
                    </Badge>
                  ) : null}
                  <span className="exec-row-time">{formatTime(trace.updated_at)}</span>
                </div>
                <Tooltip
                  label={trace.command || trace.trace_id}
                  openDelay={400}
                  withArrow
                  multiline
                >
                  <Text className="exec-row-command" fw={600} size="sm" lineClamp={1}>
                    {traceTitle(trace)}
                  </Text>
                </Tooltip>
                {traceSubtitle(trace) ? (
                  <Text className="exec-row-command" c="dimmed" size="xs" lineClamp={1}>
                    {traceSubtitle(trace)}
                  </Text>
                ) : null}
                <div className="exec-row-meta">
                  <Group gap={4} align="center" style={{ display: "inline-flex" }}>
                    <Avatar
                      src={trace.person_id ? memberAvatarUrl(trace.person_id) : undefined}
                      size={16}
                      radius="xl"
                    >
                      {trace.person_id ? trace.person_id.substring(0, 2).toUpperCase() : "—"}
                    </Avatar>
                    <span className="exec-row-person">{trace.person_id || "—"}</span>
                  </Group>
                  <span className="exec-row-counts">
                    {isTerminalTraceStatus(trace.status)
                      ? t("diagnostics.executions.counts", {
                          events: trace.event_count,
                          logs: trace.log_count,
                        })
                      : null}
                    {trace.error_count > 0 ? (
                      <span className="exec-row-errors">
                        {" · "}
                        {t("diagnostics.executions.errorChip", { count: trace.error_count })}
                      </span>
                    ) : null}
                  </span>
                </div>
                {trace.runner ? (
                  <Text component="span" c="dimmed" size="xs" style={{ overflowWrap: "anywhere" }}>
                    {executionPlace(trace.runner)}
                  </Text>
                ) : null}
              </button>
            ))
          )}
        </div>
        <div className="exec-detail">
          {isGlobal ? (
            <>
              <div className="exec-summary">
                <Text fw={700} size="sm">
                  {t("diagnostics.executions.global.title")}
                </Text>
                <Text c="dimmed" size="xs">
                  {t("diagnostics.executions.global.description")}
                </Text>
              </div>
              <ExecTimeline
                records={records}
                filters={GLOBAL_RECORD_FILTERS}
                filter={recordFilter}
                scopeFilter={recordScopeFilter}
                onFilter={setRecordFilter}
                onClearScopeFilter={() => setRecordScopeFilter(null)}
                onSelect={showRecord}
              />
            </>
          ) : selectedSummary ? (
            <>
              <div
                className="exec-summary"
                style={{
                  display: "flex",
                  flexDirection: "row",
                  justifyContent: "space-between",
                  alignItems: "flex-start",
                }}
              >
                <div
                  style={{
                    flex: 1,
                    minWidth: 0,
                    display: "flex",
                    flexDirection: "column",
                    gap: "6px",
                  }}
                >
                  <div className="exec-summary-head">
                    <Group gap="xs">
                      <Badge color={traceStatusColor(selectedSummary.status)} variant="light">
                        {t(`diagnostics.executions.status.${selectedSummary.status}`, {
                          defaultValue: selectedSummary.status,
                        })}
                      </Badge>
                      {isComposite ? (
                        <Badge color="success" variant="outline">
                          {t("diagnostics.executions.compositeBadge")}
                        </Badge>
                      ) : (
                        <Badge variant="outline">
                          {traceSourceLabel(t, selectedSummary.source || "unknown")}
                        </Badge>
                      )}
                      {(() => {
                        const chip = ticketChipInfo(selectedSummary.attributes);
                        if (!chip) {
                          return null;
                        }
                        return (
                          <Tooltip label={t("diagnostics.executions.ticket.filterTo")} withArrow>
                            <Badge
                              color="info"
                              variant="light"
                              style={{ cursor: "pointer" }}
                              onClick={() =>
                                applyAttrFilter({
                                  key: chip.key,
                                  value: chip.value,
                                  label: chip.label,
                                })
                              }
                              rightSection={
                                chip.url ? (
                                  <ActionIcon
                                    size="xs"
                                    variant="transparent"
                                    color="info"
                                    aria-label={t("diagnostics.executions.ticket.open")}
                                    component="a"
                                    href={chip.url}
                                    target="_blank"
                                    rel="noopener noreferrer"
                                    onClick={(event) => event.stopPropagation()}
                                  >
                                    <ExternalLink size={12} />
                                  </ActionIcon>
                                ) : null
                              }
                            >
                              {chip.label}
                            </Badge>
                          </Tooltip>
                        );
                      })()}
                      {hasMemoryRecords ? (
                        <Badge
                          component={WorkspaceNavLink}
                          color="info"
                          variant="light"
                          style={{ cursor: "pointer", textDecoration: "none" }}
                          to={traceMemoryUrl(searchParams, selectedSummary.trace_id)}
                        >
                          {t("diagnostics.tabs.memory")}
                        </Badge>
                      ) : null}
                      <Button
                        size="compact-xs"
                        variant={selectedSummary.error_count ? "filled" : "light"}
                        leftSection={<Sparkles size={13} />}
                        onClick={() => setAssistantOpen(true)}
                      >
                        {t("diagnostics.troubleshooting.openForTrace")}
                      </Button>
                    </Group>
                  </div>
                  <Tooltip
                    label={selectedSummary.command || selectedSummary.trace_id}
                    openDelay={400}
                    withArrow
                    multiline
                  >
                    <Text fw={700} size="sm" lineClamp={1}>
                      {traceTitle(selectedSummary)}
                    </Text>
                  </Tooltip>
                  {traceSubtitle(selectedSummary) ? (
                    <Text c="dimmed" size="xs" lineClamp={1}>
                      {traceSubtitle(selectedSummary)}
                    </Text>
                  ) : null}
                  <div className="exec-summary-meta">
                    <span className="exec-summary-id">
                      {t("diagnostics.executions.meta.trace")}:{" "}
                      {isComposite ? (
                        <span>{compositeTraceIds.length}</span>
                      ) : (
                        <>
                          <Tooltip label={selectedSummary.trace_id} withArrow>
                            <code>{shortTraceId(selectedSummary.trace_id)}</code>
                          </Tooltip>
                          <CopyButton value={selectedSummary.trace_id} timeout={1500}>
                            {({ copied, copy }) => (
                              <Tooltip
                                label={
                                  copied
                                    ? t("diagnostics.executions.copied")
                                    : t("diagnostics.executions.copy")
                                }
                                withArrow
                              >
                                <ActionIcon
                                  variant="subtle"
                                  size="sm"
                                  color={copied ? "success" : "neutral"}
                                  onClick={copy}
                                >
                                  {copied ? <CheckCircle2 size={14} /> : <Copy size={14} />}
                                </ActionIcon>
                              </Tooltip>
                            )}
                          </CopyButton>
                        </>
                      )}
                    </span>
                    {selectedSummary.person_id ? (
                      <span>
                        {t("diagnostics.executions.meta.member")}: {selectedSummary.person_id}
                      </span>
                    ) : null}
                    <span>
                      {t("diagnostics.executions.meta.started")}:{" "}
                      {formatDateTime(selectedSummary.started_at) || "—"}
                    </span>
                    <span>
                      {t("diagnostics.executions.meta.duration")}: {traceDuration(selectedSummary)}
                    </span>
                    {selectedRunners.map((runner) => (
                      <span key={runner} style={{ overflowWrap: "anywhere" }}>
                        {executionPlace(runner)}
                      </span>
                    ))}
                    {isTerminalTraceStatus(selectedSummary.status) ? (
                      <span>
                        {t("diagnostics.executions.counts", {
                          events: selectedSummary.event_count,
                          logs: selectedSummary.log_count,
                        })}
                      </span>
                    ) : null}
                    {selectedSummary.error_count > 0 ? (
                      <span className="exec-row-errors">
                        {t("diagnostics.executions.errorChip", {
                          count: selectedSummary.error_count,
                        })}
                      </span>
                    ) : null}
                  </div>
                </div>
                {selectedSummary.person_id && (
                  <Avatar
                    src={memberAvatarUrl(selectedSummary.person_id)}
                    size="lg"
                    radius="md"
                    style={{ marginLeft: "16px", flexShrink: 0 }}
                  >
                    {selectedSummary.person_id.substring(0, 2).toUpperCase()}
                  </Avatar>
                )}
              </div>
              <RunFiles
                traceId={selectedSummary.trace_id}
                finished={isTerminalTraceStatus(selectedSummary.status)}
              />
              {detail.data?.transcript_available === false ? (
                <Alert color="neutral" title={t("diagnostics.executions.transcriptDeleted")} />
              ) : null}
              <ExecTimeline
                records={records}
                filter={recordFilter}
                scopeFilter={recordScopeFilter}
                onFilter={setRecordFilter}
                onClearScopeFilter={() => setRecordScopeFilter(null)}
                onSelect={showRecord}
              />
            </>
          ) : (
            <div className="empty-row">{t("diagnostics.executions.selectHint")}</div>
          )}
        </div>
      </div>
      <TraceRecordDrawer
        record={drawerRecord}
        onClose={() => showRecord(null)}
        onScopeFilter={(filter) => {
          setRecordScopeFilter(filter);
          showRecord(null);
        }}
        onAskAssistant={() => setAssistantOpen(true, drawerRecord)}
      />
      <TroubleshootingDrawer
        opened={assistantOpen}
        onClose={() => setAssistantOpen(false)}
        focus={troubleshootingFocus}
        focusLabel={troubleshootingFocusLabel}
        traceLabel={traceLabel}
      />
    </Card>
  );
}

function ExecTimeline({
  records,
  filters = RECORD_FILTERS,
  filter,
  scopeFilter,
  onFilter,
  onClearScopeFilter,
  onSelect,
}: {
  records: TraceRecord[];
  filters?: readonly string[];
  /** Kind filter; omit both this and `onFilter` to hide the filter control. */
  filter?: string;
  scopeFilter: RecordScopeFilter | null;
  onFilter?: (value: string) => void;
  onClearScopeFilter: () => void;
  onSelect: (record: TraceRecord) => void;
}) {
  const { t } = useTranslation();
  return (
    <>
      {onFilter || scopeFilter ? (
        <div className="exec-timeline-toolbar">
          {onFilter ? (
            <SegmentedControl
              className="exec-filter"
              size="xs"
              value={filter}
              onChange={onFilter}
              data={filters.map((value) => ({
                value,
                label: t(`diagnostics.executions.recordFilters.${value}`),
              }))}
            />
          ) : null}
          {scopeFilter ? (
            <Badge
              className="exec-filter-pill exec-record-scope-pill"
              size="lg"
              variant="light"
              color="info"
              rightSection={
                <ActionIcon
                  size="xs"
                  variant="transparent"
                  color="info"
                  aria-label={t("diagnostics.executions.recordScope.clear")}
                  onClick={onClearScopeFilter}
                >
                  <XCircle size={14} />
                </ActionIcon>
              }
            >
              {scopeFilter.label}
            </Badge>
          ) : null}
        </div>
      ) : null}
      <div className="exec-timeline">
        {records.length === 0 ? (
          <div className="empty-row">{t("diagnostics.executions.noRecords")}</div>
        ) : (
          records.map((record, index) => (
            <button
              type="button"
              className="exec-timeline-row"
              key={`${record.timestamp}-${record.kind}-${index}`}
              onClick={() => onSelect(record)}
            >
              <span className="exec-timeline-time">{formatTime(record.timestamp)}</span>
              <Badge color={tracePresentationTone(record.presentation)} variant="light">
                {tracePresentationLabel(t, record.presentation)}
              </Badge>
              {record.presentation.effort ? (
                <Badge color="neutral" variant="outline">
                  {t("diagnostics.executions.effort", {
                    level: record.presentation.effort,
                  })}
                </Badge>
              ) : null}
              <span className="exec-timeline-message">
                {tracePresentationMessage(t, record.presentation)}
              </span>
              <span className="exec-timeline-chevron" aria-hidden>
                ›
              </span>
            </button>
          ))
        )}
      </div>
    </>
  );
}

function TraceRecordDrawer({
  record,
  onClose,
  onScopeFilter,
  onAskAssistant,
}: {
  record: TraceRecord | null;
  onClose: () => void;
  onScopeFilter: (filter: RecordScopeFilter) => void;
  onAskAssistant?: () => void;
}) {
  const { t } = useTranslation();
  return (
    <Drawer
      opened={Boolean(record)}
      onClose={onClose}
      position="right"
      size="lg"
      title={record ? tracePresentationLabel(t, record.presentation) : ""}
    >
      {record ? (
        <TraceRecordDetail
          record={record}
          onScopeFilter={onScopeFilter}
          onAskAssistant={onAskAssistant}
        />
      ) : null}
    </Drawer>
  );
}

function TraceRecordDetail({
  record,
  onScopeFilter,
  onAskAssistant,
}: {
  record: TraceRecord;
  onScopeFilter: (filter: RecordScopeFilter) => void;
  onAskAssistant?: () => void;
}) {
  const { t } = useTranslation();
  const message = tracePresentationMessage(t, record.presentation);
  const payload = record.payload ?? {};
  const metaEntries = (
    [
      [t("diagnostics.executions.developer.traceId"), record.trace_id ?? ""],
      [t("diagnostics.executions.developer.spanId"), record.span_id ?? ""],
      [t("diagnostics.executions.developer.parentId"), record.parent_id ?? ""],
      [t("diagnostics.executions.developer.callId"), record.call_id ?? ""],
      [
        t("diagnostics.executions.developer.source"),
        traceSourceLabel(t, record.source || "unknown"),
      ],
      [t("diagnostics.executions.developer.member"), record.person_id],
      [t("diagnostics.executions.developer.command"), record.command],
      [t("diagnostics.executions.developer.workflow"), record.workflow],
    ] as [string, string][]
  ).filter(([, value]) => value);
  const hasAttributes = Object.keys(record.attributes ?? {}).length > 0;
  const attributeRows = recordAttributeRows(t, record.attributes ?? {});
  const hasPayload = Object.keys(payload).length > 0;
  return (
    <Stack gap="sm">
      <div className="exec-record-head">
        <div className="exec-record-head-top">
          <Group gap="xs">
            <Badge color={tracePresentationTone(record.presentation)} variant="light">
              {tracePresentationLabel(t, record.presentation)}
            </Badge>
            {record.source ? (
              <Badge variant="outline">{traceSourceLabel(t, record.source || "unknown")}</Badge>
            ) : null}
            <Text c="dimmed" size="xs">
              {formatDateTime(record.timestamp) || "—"}
            </Text>
          </Group>
          <CopyButton value={message} timeout={1500}>
            {({ copied, copy }) => (
              <Button
                size="xs"
                variant="subtle"
                leftSection={copied ? <CheckCircle2 size={14} /> : <Copy size={14} />}
                onClick={copy}
              >
                {copied
                  ? t("diagnostics.executions.messageCopied")
                  : t("diagnostics.executions.copyMessage")}
              </Button>
            )}
          </CopyButton>
        </div>
        <Text className="exec-record-message" size="sm">
          {message || "—"}
        </Text>
      </div>
      <Group gap="xs">
        {onAskAssistant ? (
          <Button
            radius="xl"
            size="xs"
            variant="light"
            leftSection={<Sparkles size={14} />}
            onClick={onAskAssistant}
          >
            {t("diagnostics.troubleshooting.openForRecord")}
          </Button>
        ) : null}
        {record.span_id ? (
          <Button
            radius="xl"
            size="xs"
            variant="light"
            onClick={() =>
              onScopeFilter({
                kind: "span",
                value: record.span_id as string,
                label: t("diagnostics.executions.recordScope.span"),
              })
            }
          >
            {t("diagnostics.executions.recordScope.span")}
          </Button>
        ) : null}
        {record.call_id ? (
          <Button
            radius="xl"
            size="xs"
            variant="light"
            onClick={() =>
              onScopeFilter({
                kind: "call",
                value: record.call_id as string,
                label: t("diagnostics.executions.recordScope.call"),
              })
            }
          >
            {t("diagnostics.executions.recordScope.call")}
          </Button>
        ) : null}
        {record.span_id ? (
          <Button
            radius="xl"
            size="xs"
            variant="light"
            onClick={() =>
              onScopeFilter({
                kind: "subtree",
                value: record.span_id as string,
                label: t("diagnostics.executions.recordScope.subtree"),
              })
            }
          >
            {t("diagnostics.executions.recordScope.subtree")}
          </Button>
        ) : null}
      </Group>
      {hasAttributes ? (
        <div className="exec-record-section">
          <Text fw={600} size="sm">
            {t("diagnostics.executions.attributes")}
          </Text>
          {attributeRows.length > 0 ? (
            <dl className="exec-record-meta exec-record-attribute-list">
              {attributeRows.map(([label, value]) => (
                <FragmentRow key={label} label={label} value={value} />
              ))}
            </dl>
          ) : null}
          <details className="exec-record-raw">
            <summary>{t("diagnostics.executions.rawAttributes")}</summary>
            <pre className="command-output">{JSON.stringify(record.attributes, null, 2)}</pre>
          </details>
        </div>
      ) : null}
      {hasPayload ? (
        <div className="exec-record-section">
          <Text fw={600} size="sm">
            {t("diagnostics.executions.payload")}
          </Text>
          <pre className="command-output">{JSON.stringify(payload, null, 2)}</pre>
        </div>
      ) : null}
      {metaEntries.length > 0 ? (
        <details className="exec-record-developer">
          <summary>{t("diagnostics.executions.developer.title")}</summary>
          <dl className="exec-record-meta">
            {metaEntries.map(([label, value]) => (
              <FragmentRow key={label} label={label} value={value} />
            ))}
          </dl>
        </details>
      ) : null}
    </Stack>
  );
}

export function matchesRecordFilter(record: TraceRecord, filter: string): boolean {
  if (filter === "all") {
    return true;
  }
  if (filter === "error") {
    return (
      ["ERROR", "CRITICAL", "WARNING"].includes(record.level.toUpperCase()) ||
      record.type.endsWith(".failed")
    );
  }
  // "AI" groups everything produced during a brain call — the LLM / AI CLI
  // request-response transcripts plus every record tagged with that call's
  // span (agent activity events, streamed responses, logs).
  const agentSpan = record.span === "llm" || record.span === "cli_agent";
  if (filter === "ai") {
    return (
      agentSpan ||
      (record.kind === "io" &&
        (record.type.startsWith("llm") || record.type.startsWith("cli_agent")))
    );
  }
  // Records grouped under "ai" are excluded from the kind filters so "event"
  // and "log" stay the non-AI execution milestones and plain service logs.
  if (filter === "event" || filter === "log") {
    return record.kind === filter && !agentSpan;
  }
  return record.kind === filter;
}

export function matchesRecordScopeFilter(
  record: TraceRecord,
  filter: RecordScopeFilter | null,
): boolean {
  if (!filter) {
    return true;
  }
  if (filter.kind === "span") {
    return record.span_id === filter.value;
  }
  if (filter.kind === "call") {
    return record.call_id === filter.value;
  }
  return record.span_id === filter.value || record.parent_id === filter.value;
}

export function recordAttributeRows(
  t: TFunction,
  attributes: Record<string, unknown>,
): Array<[string, string]> {
  return [
    ["chat.provider", t("diagnostics.executions.attributeLabels.chatProvider")],
    ["target.provider", t("diagnostics.executions.attributeLabels.targetProvider")],
    ["target.label", t("diagnostics.executions.attributeLabels.targetLabel")],
    ["target.kind", t("diagnostics.executions.attributeLabels.targetKind")],
    ["target.title", t("diagnostics.executions.attributeLabels.targetTitle")],
    ["target.url", t("diagnostics.executions.attributeLabels.targetUrl")],
    ["service_run_id", t("diagnostics.executions.attributeLabels.serviceRun")],
    ["chat.channel", t("diagnostics.executions.attributeLabels.chatChannel")],
    ["chat.thread", t("diagnostics.executions.attributeLabels.chatThread")],
    ["chat.message", t("diagnostics.executions.attributeLabels.chatMessage")],
  ].flatMap(([key, label]) => {
    const value = attributes[key];
    return typeof value === "string" && value ? [[label, value]] : [];
  });
}

export function traceSourceLabel(t: TFunction, source: string): string {
  return t(`diagnostics.executions.sources.${source}`, { defaultValue: source });
}

function memoryActionLabel(t: TFunction, action: string): string {
  return t(`diagnostics.memory.actions.${action}`, { defaultValue: action || "memory" });
}

function memoryActionColor(action: string): string {
  if (action === "record") {
    return "success";
  }
  if (action === "recall") {
    return "info";
  }
  if (action === "get") {
    return "info";
  }
  if (action === "update") {
    return "info";
  }
  if (action === "touch") {
    return "success";
  }
  if (action === "archive") {
    return "neutral";
  }
  if (action === "promote") {
    return "info";
  }
  return "neutral";
}

function memoryEventKey(event: MemoryEvent): string {
  return `${event.timestamp}-${event.action}-${event.person_id}-${event.doc_id}`;
}

function clearMemoryFocusSearchParams(searchParams: URLSearchParams): void {
  for (const key of MEMORY_FOCUS_SEARCH_PARAMS) {
    searchParams.delete(key);
  }
}

function traceMemoryUrl(searchParams: URLSearchParams, traceId: string): string {
  const next = new URLSearchParams(searchParams);
  clearMemoryFocusSearchParams(next);
  next.set("tab", "memory");
  next.set("memory_trace_id", traceId);
  return `/diagnostics?${next.toString()}`;
}

function memoryFocusKey(focus: MemoryEventFocus): string {
  return [focus.docId, focus.traceId, focus.timestamp, focus.action, focus.personId].join("\0");
}

function memoryEventMatchesFocus(event: MemoryEvent, focus: MemoryEventFocus): boolean {
  if (!focus.docId && !focus.traceId && !focus.timestamp && !focus.action && !focus.personId) {
    return false;
  }
  if (focus.docId && event.doc_id !== focus.docId) {
    return false;
  }
  if (focus.traceId && event.trace_id !== focus.traceId) {
    return false;
  }
  if (focus.timestamp && event.timestamp !== focus.timestamp) {
    return false;
  }
  if (focus.action && event.action !== focus.action) {
    return false;
  }
  if (focus.personId && event.person_id !== focus.personId) {
    return false;
  }
  return true;
}

function sortMemoryEventsDescending(events: MemoryEvent[]): MemoryEvent[] {
  return [...events].sort(
    (left, right) => memoryEventTimestampValue(right) - memoryEventTimestampValue(left),
  );
}

function memoryEventTimestampValue(event: MemoryEvent): number {
  const value = Date.parse(event.timestamp);
  return Number.isNaN(value) ? Number.NEGATIVE_INFINITY : value;
}

function memorySourceSummary(source: Array<Record<string, unknown>>): string {
  return source
    .map((entry) =>
      [entry.type, entry.url, entry.channel_id, entry.thread_ts]
        .filter((value): value is string => typeof value === "string" && Boolean(value))
        .join(": "),
    )
    .filter(Boolean)
    .join(" / ");
}

export type AttrFilter = { key: string; value: string; label: string };

type TraceSearch = { query: string; attrFilter: AttrFilter | null };

// The backend resolves one title per trace (its work target first); the
// command it ran drops to a subtitle when the title says something else.
export function traceTitle(trace: TraceSummary): string {
  return trace.title || trace.command || trace.trace_id;
}

export function traceSubtitle(trace: TraceSummary): string {
  return trace.title && trace.command && trace.command !== trace.title ? trace.command : "";
}

// Derive the ticket/PR chip from a trace's attributes: the label its service
// shows it by. Prefers the URL (globally unique) for exact filtering; falls
// back to the label.
export function ticketChipInfo(
  attributes: Record<string, unknown>,
): { label: string; key: string; value: string; url: string } | null {
  const reference =
    typeof attributes["target.label"] === "string" ? attributes["target.label"] : "";
  const url = typeof attributes["target.url"] === "string" ? attributes["target.url"] : "";
  if (!reference && !url) {
    return null;
  }
  const prefix = attributes["target.kind"] === "pull_request" ? "PR" : "";
  const label = [prefix, reference].filter(Boolean).join(" ");
  return url
    ? { label, key: "target.url", value: url, url }
    : { label, key: "target.label", value: reference, url: "" };
}

// Turn a target URL or short reference into an exact structured filter.
export function parseTicketQuery(input: string): AttrFilter | null {
  const trimmed = input.trim();
  if (!trimmed) {
    return null;
  }
  const ticketPrefixMatch = trimmed.match(/^ticket:(\d+)$/i);
  if (ticketPrefixMatch) {
    return {
      key: "target.label",
      value: `#${ticketPrefixMatch[1]}`,
      label: `#${ticketPrefixMatch[1]}`,
    };
  }
  if (/^[a-z][a-z\d+.-]*:\/\/\S+$/i.test(trimmed)) {
    return {
      key: "target.url",
      value: trimmed,
      label: trimmed,
    };
  }
  const refMatch = trimmed.match(/^(?:[\w.-]+\/[\w.-]+)?#?(\d+)$/);
  if (refMatch) {
    return { key: "target.label", value: `#${refMatch[1]}`, label: `#${refMatch[1]}` };
  }
  if (/^(?:[A-Za-z][\w]*-\d+|!\d+)$/.test(trimmed)) {
    return { key: "target.label", value: trimmed, label: trimmed };
  }
  return null;
}

export function parseTraceSearch(input: string): TraceSearch {
  const trimmed = input.trim();
  if (!trimmed) {
    return { query: "", attrFilter: null };
  }
  const tokens = trimmed.split(/\s+/);
  const ticketIndex = tokens.findIndex((token) => {
    const parsed = parseTicketQuery(token);
    return parsed && isTicketSearchToken(token, tokens.length === 1);
  });
  if (ticketIndex < 0) {
    return { query: trimmed, attrFilter: null };
  }
  return {
    query: tokens.filter((_, index) => index !== ticketIndex).join(" "),
    attrFilter: parseTicketQuery(tokens[ticketIndex]),
  };
}

function isTicketSearchToken(token: string, singleToken: boolean): boolean {
  return (
    /^https?:\/\//i.test(token) ||
    /^ticket:/i.test(token) ||
    token.includes("#") ||
    (singleToken && /^\d+$/.test(token))
  );
}

export function shortTraceId(id: string): string {
  return id.length > 16 ? `${id.slice(0, 8)}…${id.slice(-6)}` : id;
}

export function traceDuration(summary: { started_at: string; updated_at: string }): string {
  const start = Date.parse(summary.started_at);
  const end = Date.parse(summary.updated_at);
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) {
    return "—";
  }
  const ms = end - start;
  return ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(1)}s`;
}

function formatDuration(ms: number): string {
  return ms < 1000 ? `${Math.max(0, Math.round(ms))}ms` : `${(ms / 1000).toFixed(1)}s`;
}

export { traceStatusColor, isTerminalTraceStatus };

function ChatReceiveResetControl({ disabled }: { disabled: boolean }) {
  const { t } = useTranslation();
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [result, setResult] = useState<ChatReceiveResetResponse | null>(null);
  const resetMutation = useMutation({
    mutationFn: resetChatReceiveState,
    onSuccess: (data) => {
      setResult(data);
      setConfirmOpen(false);
    },
  });

  const tooltipLabel = disabled
    ? `${t("overview.eventsCard.chatReset.description")} (${t("overview.eventsCard.chatReset.stoppedOnlyHint")})`
    : t("overview.eventsCard.chatReset.description");

  return (
    <Stack gap="xs">
      <Group gap="sm" align="center">
        <Tooltip label={tooltipLabel} withArrow multiline w={300}>
          <span style={{ display: "inline-block" }}>
            <Button
              color="danger"
              variant="light"
              disabled={disabled}
              loading={resetMutation.isPending}
              leftSection={<RotateCcw size={14} />}
              onClick={() => {
                setResult(null);
                resetMutation.reset();
                setConfirmOpen(true);
              }}
            >
              {t("overview.eventsCard.chatReset.action")}
            </Button>
          </span>
        </Tooltip>
      </Group>
      {result ? (
        <Text size="sm" c="success">
          {t("overview.eventsCard.chatReset.successBody", {
            members: result.members_reset,
            channels: result.channels_reset,
          })}
        </Text>
      ) : null}
      {resetMutation.error ? (
        <Text size="sm" c="danger">
          {resetMutation.error.message}
        </Text>
      ) : null}
      <Modal
        opened={confirmOpen}
        onClose={() => setConfirmOpen(false)}
        title={t("overview.eventsCard.chatReset.confirmTitle")}
        centered
      >
        <Stack gap="md">
          <Text size="sm">{t("overview.eventsCard.chatReset.confirmBody")}</Text>
          <Group justify="flex-end" gap="sm">
            <Button variant="default" onClick={() => setConfirmOpen(false)}>
              {t("overview.eventsCard.chatReset.cancel")}
            </Button>
            <Button
              color="danger"
              loading={resetMutation.isPending}
              onClick={() => resetMutation.mutate()}
            >
              {t("overview.eventsCard.chatReset.confirm")}
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Stack>
  );
}

function ServiceRuntimeSection({
  title,
  description,
  unit,
  state,
  enabled,
  disabled,
  switchLabel,
  onEnabledChange,
  rows,
  children,
}: {
  title: string;
  description: string;
  unit: RuntimeUnitStatus | undefined;
  state?: RuntimeUnitStatus["state"];
  enabled?: boolean;
  disabled?: boolean;
  switchLabel?: string;
  onEnabledChange?: (enabled: boolean) => void;
  rows: Array<[string, string]>;
  children?: ReactNode;
}) {
  const { t } = useTranslation();
  const status = state ?? unit?.state ?? "stopped";
  return (
    <div className="service-unit-panel">
      <div className="service-unit-heading">
        <Group
          className="service-unit-title-row"
          justify="space-between"
          align="center"
          gap="sm"
          wrap="nowrap"
        >
          <Group className="service-unit-title" gap="xs" wrap="nowrap">
            <Text fw={700}>{title}</Text>
            <RuntimeStateBadge state={isStopTimeoutPending(unit) ? "stopping" : status} />
          </Group>
          {onEnabledChange && switchLabel ? (
            <Switch
              className="service-unit-switch"
              checked={enabled ?? false}
              disabled={disabled}
              label={switchLabel}
              onChange={(event) => onEnabledChange(event.currentTarget.checked)}
            />
          ) : null}
        </Group>
        <Text c="dimmed" size="sm">
          {description}
        </Text>
      </div>
      {children ? <Stack gap="sm">{children}</Stack> : null}
      <dl className="status-list compact">
        {rows.map(([label, value]) => (
          <FragmentRow key={label} label={label} value={value || t("overview.unknown")} />
        ))}
      </dl>
      {(unit?.events_missing_credential_count ?? 0) > 0 ? (
        <Alert color="warning" title={t("overview.eventsCard.missingCredentialTitle")}>
          {t("overview.eventsCard.missingCredentialBody", {
            persons:
              (unit?.events_missing_credential_persons ?? []).join(", ") || t("overview.unknown"),
          })}
        </Alert>
      ) : null}
      {(unit?.events_auth_failed_count ?? 0) > 0 ? (
        <Alert color="danger" title={t("overview.eventsCard.authFailedTitle")}>
          {t("overview.eventsCard.authFailedBody", {
            persons: (unit?.events_auth_failed_persons ?? []).join(", ") || t("overview.unknown"),
          })}
        </Alert>
      ) : null}
      {isStopTimeoutPending(unit) ? (
        <Text c="dimmed" size="sm">
          {t("overview.stopDelayHint")}
        </Text>
      ) : unit?.error ? (
        <Alert color="danger" title={t("overview.runtimeError")}>
          {unit.error}
        </Alert>
      ) : null}
    </div>
  );
}

/** One on/off service setting, saved as soon as it is switched. */
function ServiceSwitchSetting({
  title,
  description,
  serverMachine = false,
  enabled,
  disabled,
  onChange,
}: {
  title: string;
  description: string;
  /** Whether the setting is about "this machine", the one the server runs on. */
  serverMachine?: boolean;
  enabled: boolean;
  disabled: boolean;
  onChange: (enabled: boolean) => void;
}) {
  return (
    <div className="service-unit-panel">
      <Group justify="space-between" align="center" wrap="nowrap">
        <div>
          <Group gap="xs">
            <Text fw={700}>{title}</Text>
            {serverMachine ? <ServerMachineBadge /> : null}
          </Group>
          <Text c="dimmed" size="sm">
            {description}
          </Text>
        </div>
        <Switch
          aria-label={title}
          checked={enabled}
          disabled={disabled}
          onChange={(event) => onChange(event.currentTarget.checked)}
        />
      </Group>
    </div>
  );
}

function RuntimeDebugSettings() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const runtimeDebug = useQuery({
    queryKey: ["runtime-debug"],
    queryFn: getRuntimeDebug,
    refetchInterval: 5000,
  });
  const runtimeDebugMutation = useMutation({
    mutationFn: (enabled: boolean) => updateRuntimeDebug({ enabled }),
    onSuccess: (data) => {
      queryClient.setQueryData(["runtime-debug"], data);
      queryClient.invalidateQueries({ queryKey: ["runtime-debug"] });
    },
  });
  const enabled = Boolean(runtimeDebug.data?.enabled);
  return (
    <div className="service-unit-panel">
      <Group justify="space-between" align="center">
        <div>
          <Text fw={700} size="sm">
            {t("diagnostics.runtimeDebug.title")}
          </Text>
          <Text c="dimmed" size="xs">
            {t("diagnostics.runtimeDebug.status", {
              logLevel: runtimeDebug.data?.log_level ?? "-",
              agnoDebug: runtimeDebug.data?.agno_debug ? "true" : "false",
            })}
          </Text>
        </div>
        <Switch
          checked={enabled}
          disabled={runtimeDebugMutation.isPending || runtimeDebug.isLoading}
          label={
            enabled ? t("diagnostics.runtimeDebug.enabled") : t("diagnostics.runtimeDebug.disabled")
          }
          onChange={(event) => runtimeDebugMutation.mutate(event.currentTarget.checked)}
        />
      </Group>
      {runtimeDebugMutation.error ? (
        <Alert color="danger" title={t("diagnostics.runtimeDebug.saveError")}>
          {runtimeDebugMutation.error.message}
        </Alert>
      ) : null}
    </div>
  );
}

function TranscriptSettingsPanel() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const settings = useQuery({
    queryKey: ["transcript-settings"],
    queryFn: getTranscriptSettings,
    refetchInterval: 5000,
  });
  const [retentionDraft, setRetentionDraft] = useState<number | null>(null);
  const detail = settings.data?.detail ?? "standard";
  const retentionDays = retentionDraft ?? settings.data?.retention_days ?? 30;
  const mutation = useMutation({
    mutationFn: updateTranscriptSettings,
    onSuccess: (data) => {
      queryClient.setQueryData<TranscriptSettingsStatus>(["transcript-settings"], data);
      setRetentionDraft(null);
    },
  });
  const saveRetention = () => {
    mutation.mutate({
      detail,
      retention_days: retentionDays,
    });
  };
  return (
    <div className="service-unit-panel">
      <Stack gap="sm">
        <div>
          <Text fw={700} size="sm">
            {t("diagnostics.transcripts.title")}
          </Text>
          <Text c="dimmed" size="xs">
            {t("diagnostics.transcripts.description")}
          </Text>
        </div>
        <Group align="flex-end" grow>
          <Select
            label={t("diagnostics.transcripts.detail")}
            description={t(
              detail === "full"
                ? "diagnostics.transcripts.fullDescription"
                : "diagnostics.transcripts.standardDescription",
            )}
            data={[
              { value: "standard", label: t("diagnostics.transcripts.standard") },
              { value: "full", label: t("diagnostics.transcripts.full") },
            ]}
            disabled={mutation.isPending || settings.isLoading}
            value={detail}
            onChange={(value) => {
              if (value === "standard" || value === "full") {
                mutation.mutate({
                  detail: value,
                  retention_days: settings.data?.retention_days ?? retentionDays,
                });
              }
            }}
          />
          <NumberInput
            label={t("diagnostics.transcripts.retentionDays")}
            min={1}
            max={3650}
            allowDecimal={false}
            disabled={mutation.isPending || settings.isLoading}
            value={retentionDays}
            onChange={(value) => {
              if (typeof value === "number") {
                setRetentionDraft(value);
              }
            }}
            onBlur={saveRetention}
            onKeyDown={(event) => {
              if (event.key === "Enter") {
                event.currentTarget.blur();
              }
            }}
          />
        </Group>
        <dl className="status-list">
          <dt>{t("diagnostics.transcripts.sessionsTotal")}</dt>
          <dd>{formatBytes(settings.data?.total_size_bytes ?? 0)}</dd>
          <dt>{t("diagnostics.transcripts.indexSize")}</dt>
          <dd>
            {t("diagnostics.transcripts.indexUsage", {
              current: formatBytes(settings.data?.index_size_bytes ?? 0),
              threshold: formatBytes(settings.data?.index_rewrite_threshold_bytes ?? 0),
            })}
          </dd>
          <dt>{t("diagnostics.transcripts.memorySize")}</dt>
          <dd>
            {t("diagnostics.transcripts.memoryUsage", {
              current: formatBytes(settings.data?.memory_size_bytes ?? 0),
              maximum: formatBytes(settings.data?.memory_max_size_bytes ?? 0),
            })}
          </dd>
        </dl>
      </Stack>
      {mutation.error ? (
        <Alert color="danger" title={t("diagnostics.transcripts.saveError")}>
          {mutation.error.message}
        </Alert>
      ) : null}
    </div>
  );
}

function formatBytes(value: number): string {
  if (value < 1024) {
    return `${value} B`;
  }
  if (value < 1024 * 1024) {
    return `${(value / 1024).toFixed(1)} KiB`;
  }
  return `${(value / (1024 * 1024)).toFixed(1)} MiB`;
}
function FragmentRow({ label, value }: { label: string; value: string }) {
  return (
    <>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </>
  );
}

function ActiveWorkNotice({ works }: { works: RuntimeActiveWork[] }) {
  const { t } = useTranslation();
  return (
    <Alert color="info" title={t("overview.activeWork.title")}>
      <Stack gap="xs">
        {works.map((work) => (
          <Group key={work.id} gap="xs" justify="space-between">
            <Text size="sm">
              {t("overview.activeWork.item", {
                person: work.person_id || t("overview.unknown"),
                source: activeWorkSourceLabel(t, work.source),
                command: work.command,
              })}
            </Text>
            <Text c="dimmed" size="xs">
              {formatDateTime(work.started_at)}
            </Text>
          </Group>
        ))}
      </Stack>
    </Alert>
  );
}

function RuntimeStateBadge({ state }: { state: RuntimeUnitStatus["state"] }) {
  const { t } = useTranslation();
  const color =
    state === "running"
      ? "success"
      : state === "failed"
        ? "danger"
        : state === "stopped"
          ? "neutral"
          : "warning";
  return (
    <Badge color={color} variant="light">
      {t(`overview.runtimeStates.${state}`)}
    </Badge>
  );
}

export function isStopTimeoutPending(unit: RuntimeUnitStatus | undefined) {
  return Boolean(
    unit?.running && unit.state === "failed" && unit.error?.includes("did not stop before timeout"),
  );
}

function activeWorkSourceLabel(t: TFunction, source: RuntimeActiveWork["source"]) {
  return t(`overview.activeWork.sources.${source}`);
}

function sourceState(
  unit: RuntimeUnitStatus | undefined,
  sourceEnabled: boolean | null | undefined,
) {
  if (unit?.running && !sourceEnabled) {
    return "stopped";
  }
  return unit?.state ?? "stopped";
}

function eventSourceState(
  worker: RuntimeUnitStatus | undefined,
  events: RuntimeUnitStatus | undefined,
) {
  if (events?.state === "failed" || events?.state === "starting" || events?.state === "stopping") {
    return events.state;
  }
  return sourceState(worker, worker?.event_queue_source_enabled);
}

function workerSourceStatusLabel(
  t: TFunction,
  unit: RuntimeUnitStatus | undefined,
  fallback: { scheduled: boolean; routine: boolean; eventQueue: boolean },
) {
  const enabled: string[] = [];
  if (unit?.scheduled_source_enabled ?? fallback.scheduled) {
    enabled.push(t("overview.workerCard.scheduledSource"));
  }
  if (unit?.routine_source_enabled ?? fallback.routine) {
    enabled.push(t("overview.workerCard.routineSource"));
  }
  if (unit?.event_queue_source_enabled ?? fallback.eventQueue) {
    enabled.push(t("overview.workerCard.eventQueueSource"));
  }
  return enabled.length ? enabled.join(" / ") : t("overview.none");
}

function sourceEnabledLabel(t: TFunction, enabled: boolean | null | undefined) {
  return enabled ? t("overview.enabled") : t("overview.disabled");
}

function formatDateTime(value: string | null | undefined) {
  const date = value ? new Date(value) : null;
  if (!date || Number.isNaN(date.getTime())) {
    return "-";
  }
  return new Intl.DateTimeFormat(undefined, {
    dateStyle: "short",
    timeStyle: "medium",
  }).format(date);
}

function formatTime(value: string | null | undefined) {
  // Guard invalid/empty values: Intl.DateTimeFormat.format(new Date("")) throws
  // "Invalid time value", which would crash the whole React tree.
  const date = value ? new Date(value) : null;
  if (!date || Number.isNaN(date.getTime())) {
    return "";
  }
  return new Intl.DateTimeFormat(undefined, {
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).format(date);
}

// What a command run printed, and how it failed, read from its trace: every
// screen sees the same run, also after it ended while no screen was open.
export function commandOutputText(summary: TraceSummary, records: TraceRecord[]): string {
  const output = records
    .filter((item) => item.kind === "io" && item.type === "command.output")
    .map((item) => String(item.payload.output ?? ""))
    .join("");
  if (summary.status !== "failed") {
    return output;
  }
  const failed = records.find((item) => item.type === "command.failed");
  const detail = commandFailureDetail(failed ?? { trace_id: summary.trace_id });
  return output.trim() ? `${detail}\n---\n${output}` : detail;
}

export function CommandRunDetails({
  summary,
  records,
  loading,
  transcriptAvailable,
  activeTab,
  onTabChange,
}: {
  summary: TraceSummary;
  records: TraceRecord[];
  loading: boolean;
  transcriptAvailable?: boolean;
  activeTab: string | null;
  onTabChange: (value: string | null) => void;
}) {
  const { t } = useTranslation();
  // A single command run is already scoped to one command, so the kind filter
  // that the diagnostics timeline needs is redundant here.
  const [recordScopeFilter, setRecordScopeFilter] = useState<RecordScopeFilter | null>(null);
  const [drawerRecord, setDrawerRecord] = useState<TraceRecord | null>(null);
  const filteredRecords = records.filter((item) =>
    matchesRecordScopeFilter(item, recordScopeFilter),
  );
  return (
    <>
      <Stack className="command-run-details">
        <div className="command-run-meta">
          <Badge color={traceStatusColor(summary.status)} variant="light">
            {t(`diagnostics.executions.status.${summary.status}`, {
              defaultValue: summary.status,
            })}
          </Badge>
          <span>{summary.command}</span>
          <span>{summary.person_id || t("commands.defaultPerson")}</span>
        </div>
        <RunFiles traceId={summary.trace_id} finished={isTerminalTraceStatus(summary.status)} />
        <Tabs className="command-run-tabs" value={activeTab} onChange={onTabChange}>
          <Tabs.List>
            <Tabs.Tab value="events">{t("commands.events")}</Tabs.Tab>
            <Tabs.Tab value="output">{t("commands.output")}</Tabs.Tab>
          </Tabs.List>
          <Tabs.Panel value="events" pt="md">
            {transcriptAvailable === false ? (
              <Alert
                color="neutral"
                mb="sm"
                title={t("diagnostics.executions.transcriptDeleted")}
              />
            ) : null}
            {loading ? (
              <div className="empty-row">
                <Loader size="sm" />
              </div>
            ) : (
              <ExecTimeline
                records={filteredRecords}
                scopeFilter={recordScopeFilter}
                onClearScopeFilter={() => setRecordScopeFilter(null)}
                onSelect={setDrawerRecord}
              />
            )}
          </Tabs.Panel>
          <Tabs.Panel value="output" pt="md">
            <pre className="command-output">
              {commandOutputText(summary, records) || t("commands.noOutput")}
            </pre>
          </Tabs.Panel>
        </Tabs>
      </Stack>
      <TraceRecordDrawer
        record={drawerRecord}
        onClose={() => setDrawerRecord(null)}
        onScopeFilter={(filter) => {
          setRecordScopeFilter(filter);
          setDrawerRecord(null);
        }}
      />
    </>
  );
}

export function commandTraceRefetchInterval(status: string | undefined): number | false {
  return status === "running" ? 1000 : false;
}

export function commandFailureDetail(
  record: Partial<Pick<TraceRecord, "type" | "payload">> & { trace_id: string | null },
): string {
  return JSON.stringify(
    {
      trace_id: record.trace_id,
      type: record.type,
      payload: record.payload,
    },
    null,
    2,
  );
}

import i18n, { loadOwnerLanguage, setAppLanguage } from "./i18n";
import { useHubStatus, HubStatusBand, HubUpdateNotice } from "./HubStatus";
import { RunFiles } from "./commands/RunFiles";
import { usePageTitle } from "./usePageTitle";
import {
  ErrorMessage,
  errorText,
  Loading,
  Person,
  Notice,
  Refusal,
  ReferenceBadge,
  shownName,
  StateBadge,
  Time,
} from "./repository/components/common";
import { Header, Heading } from "./ui/Header";
import { InfoCallout } from "./ui/formParts";
import { AppShell, useSidebarCompact } from "./ui/AppShell";
import {
  ActionIcon,
  Box,
  Button,
  Card,
  CopyButton,
  Drawer,
  Group,
  Modal,
  NumberInput,
  SegmentedControl,
  Select,
  SimpleGrid,
  Stack,
  Switch,
  Tabs,
  Text,
  TextInput,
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
  BookMarked,
  ListChecks,
  Users,
  Play,
  RotateCcw,
  Search,
  Server,
  ArrowLeft,
  Settings,
  Sparkles,
  Square,
  Terminal,
  TriangleAlert,
  Workflow,
  XCircle,
} from "lucide-react";
import {
  useCallback,
  useContext,
  useEffect,
  useId,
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

import { MachineStatusPage } from "./machineStatus/MachineStatus";
import { MemberStatusPage } from "./memberStatus/MemberStatus";
import { TicketTimelinePage } from "./timeline/TicketTimeline";
import { CommandsPage } from "./commands/CommandsPage";
import { TroubleshootingDrawer } from "./diagnostics/TroubleshootingDrawer";
import { requestNavigation } from "./navigationGuard";
import {
  getConfigStatus,
  getGlobalRecords,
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
  type TeamSummary,
  type TraceDetailResponse,
  type TraceRecord,
  type TroubleshootingFocus,
  type TraceSummary,
  type TranscriptSettingsStatus,
  workspacePath,
} from "./api/client";
import { useServiceProviders } from "./setup/providers";
import { RepositoryPage } from "./repository/App";
import { RepositoryAlertBands } from "./repository/components/RepositoryAlertBands";
import { AlertBand } from "./ui/AlertBand";
import { WorkspaceSelect } from "./repository/components/Sidebar";
import { href, parseRoute, routeOfUrl } from "./repository/router/routes";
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
import { ActivityIndicator, type ActivityState } from "./ui/ActivityIndicator";
const EXECUTION_LIMIT = 200;
const MEMORY_EVENT_LIMIT = 500;
const MEMORY_FILTER_ALL = "__all__";
const WORKSPACE_PAGES = new Set([
  "/members",
  "/machines",
  "/timeline",
  "/service",
  "/commands",
  "/diagnostics",
  "/setup",
]);
type DiagnosticsTab = "executions" | "memory" | "settings";
const DIAGNOSTICS_TABS = new Set<DiagnosticsTab>(["executions", "memory", "settings"]);
type NavRuntimeState = ActivityState | "stopped";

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
  useEffect(() => {
    if (!hosted) return;
    let active = true;
    const cancel = () => {
      active = false;
    };
    i18n.on("languageChanged", cancel);
    void loadOwnerLanguage().then(
      (language) => {
        if (active && language) void setAppLanguage(language);
      },
      () => {
        // Keep the browser preference when the Hub is unavailable.
      },
    );
    return () => {
      cancel();
      i18n.off("languageChanged", cancel);
    };
  }, [hosted]);
  const current = useCurrentWorkspace(workspace, config.data?.workspace_name, hosted);
  const page =
    (workspace ? pathname.replace(/^\/workspaces\/[^/]+/, "") : pathname).replace(/\/+$/, "") ||
    "/";
  const labels = {
    "/members": t("app.nav.members"),
    "/machines": t("app.nav.machines"),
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
    ci: repositoryT("nav.ci"),
    releases: labels.releases,
    settings: labels["/setup"],
    not_found: repositoryT("notFound.title"),
  }[route.name];
  const settings = page === "/setup" || Boolean(repositorySettings);
  const [menu, setMenu] = useState<HTMLDivElement | null>(null);
  usePageTitle(
    settings
      ? undefined
      : page === "/overview"
        ? labels["/service"]
        : Object.hasOwn(labels, page) && page.startsWith("/")
          ? labels[page as keyof typeof labels]
          : repositoryLabel,
  );
  // A selected folder without a Hub workspace is configured on the local setup route.
  const localSetup =
    page === "/setup" &&
    !workspace &&
    Boolean(config.data?.workspace) &&
    !config.data?.workspace_name;
  const selectsWorkspace =
    !localSetup &&
    !workspace &&
    (route.name === "home" ||
      Boolean(repositorySettings) ||
      page === "/overview" ||
      WORKSPACE_PAGES.has(page));
  // A failed list cannot tell us whether the remembered workspace still exists.
  const workspaceUnresolved =
    current.query.isError &&
    ((Boolean(current.rememberedName) && current.rememberedName !== config.data?.workspace_name) ||
      (Boolean(repositorySettings) && !current.name));
  const waitingForWorkspace =
    selectsWorkspace &&
    (config.isPending || (hosted && (current.query.isPending || workspaceUnresolved)));
  const visibleWorkspace = waitingForWorkspace || localSetup ? null : current.name;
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
    if (route.name === "releases" || route.name === "ci") destination = href[route.name](name);
    else if (route.name === "pulls" || route.name === "repo") destination = href.pulls(name);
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
  const [previous, setPrevious] = useState({ workspace, url: "" });
  const url = pathname + search + hash;
  if (!settings && page !== "/" && !workspaceRedirect && previous.url !== url)
    setPrevious({ workspace, url });
  const back = (previous.workspace === visibleWorkspace && previous.url) || scope + "/service";
  return (
    <AppShell
      collapseLabel={repositoryT("nav.collapse")}
      expandLabel={repositoryT("nav.expand")}
      sidebar={
        <>
          {settings && (
            <GuardedNavLink
              to={back}
              icon={<ArrowLeft size={18} />}
              label={t("setup.status.back")}
            />
          )}
          <WorkspaceSelect
            current={{ ...current, name: visibleWorkspace }}
            available={hosted}
            onWorkspaceChange={switchWorkspace}
            hubVersion={hub.data?.current}
          >
            {settings ? (
              <div className="settings-menu" ref={setMenu} />
            ) : (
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
                      to={scope + "/machines"}
                      icon={<Server size={18} />}
                      label={labels["/machines"]}
                    />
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
                      active={[
                        "repo",
                        "pull",
                        "commit",
                        "job",
                        "test_failures",
                        "ci",
                        "releases",
                      ].includes(route.name)}
                      icon={<BookMarked size={18} />}
                      label={repositoryT("nav.repositories")}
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
                  icon={<ListChecks size={18} />}
                  label={labels["/diagnostics"]}
                />
                <GuardedNavLink
                  to={scope + "/setup"}
                  icon={<Settings size={18} />}
                  label={labels["/setup"]}
                />
              </nav>
            )}
          </WorkspaceSelect>
        </>
      }
    >
      {config.data?.workspace_problem ? (
        <AlertBand tone="danger" title={t("systemAlerts.workspaceProblemTitle")}>
          {t("systemAlerts.workspaceProblem")}
        </AlertBand>
      ) : null}
      {config.data?.input_store_problem &&
      config.data.input_store_problem !== config.data.workspace_problem ? (
        <AlertBand tone="danger" title={t("systemAlerts.inputStoreProblemTitle")}>
          {t("systemAlerts.inputStoreProblem")}
        </AlertBand>
      ) : null}
      {streamLost ? (
        <AlertBand tone="warning" title={repositoryT("alert.streamLostTitle")}>
          {repositoryT("alert.streamLost")}
        </AlertBand>
      ) : null}
      <HubStatusBand status={hub.data} t={t} />
      {hub.data?.update && <HubUpdateNotice key={hub.data.update.sha} update={hub.data.update} />}
      {hosted ? <RepositoryAlertBands hubOperating={Boolean(hub.data?.operation)} /> : null}
      {configured && !waitingForWorkspace ? <SystemAlertBand key={visibleWorkspace} /> : null}
      {waitingForWorkspace ? null : workspaceRedirect ? (
        <Navigate replace to={workspaceRedirect + search + hash} />
      ) : settings ? (
        <SetupPage
          menu={menu}
          workspace={visibleWorkspace}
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
      <Route path="machines" element={<MachineStatusPage workspace={workspaceFromPath(scope)} />} />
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
  const team = useQuery({
    queryKey: ["team"],
    queryFn: getTeam,
    retry: false,
    enabled: activeAlerts.some((alert) => Boolean(alert.person_id)),
  });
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
      {activeAlerts.map((alert) => {
        const member = team.data?.members.find((member) => member.person_id === alert.person_id);
        const { title, detail } = systemAlertCopy(t, alert, machine, providers, member?.name);
        const actions = alert.actions.filter((action) => action !== "trace" || alert.trace_id);
        const dismissFailed = dismiss.isError && dismiss.variables === alert.id;
        return (
          <AlertBand
            key={alert.id}
            tone={alert.severity === "critical" ? "danger" : "warning"}
            title={title}
            onClose={alert.dismissible ? () => dismiss.mutate(alert.id) : undefined}
            closeDisabled={dismiss.isPending}
          >
            {(detail || actions.length > 0 || dismissFailed) && (
              <Stack gap="xs">
                {detail && <Text size="sm">{detail}</Text>}
                {actions.length > 0 && (
                  <Group gap="xs" align="flex-start">
                    {actions.includes("diagnostics") && (
                      <Button
                        size="compact-sm"
                        variant="default"
                        disabled={diagnostics.isPending}
                        onClick={() => diagnostics.mutate(alert.id)}
                      >
                        {t("systemAlerts.actions.diagnostics")}
                      </Button>
                    )}
                    {actions.includes("setup") && (
                      <Button
                        variant="default"
                        size="compact-sm"
                        component={WorkspaceNavLink}
                        to={systemAlertSetupTarget(alert)}
                      >
                        {t("systemAlerts.actions.setup")}
                      </Button>
                    )}
                    {actions.includes("service") && (
                      <Button
                        variant="default"
                        size="compact-sm"
                        component={WorkspaceNavLink}
                        to="/service"
                      >
                        {t("systemAlerts.actions.service")}
                      </Button>
                    )}
                    {actions.includes("trace") && (
                      <Button
                        variant="default"
                        size="compact-sm"
                        component={WorkspaceNavLink}
                        to={`/diagnostics?tab=executions&trace_id=${encodeURIComponent(alert.trace_id)}`}
                      >
                        {t("systemAlerts.actions.execution")}
                      </Button>
                    )}
                  </Group>
                )}
                {actions.includes("diagnostics") &&
                  diagnostics.variables === alert.id &&
                  diagnosticsResult}
                {dismissFailed && <Refusal>{t("systemAlerts.actions.dismissFailed")}</Refusal>}
              </Stack>
            )}
          </AlertBand>
        );
      })}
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
const SYSTEM_ALERT_DETAILS: Partial<Record<SystemAlert["code"], string>> = {
  credential_missing: "systemAlerts.details.credential_missing",
  agent_environment_tool_unavailable: "systemAlerts.details.agent_environment_tool_unavailable",
  agent_environment_slot_blocked: "systemAlerts.details.agent_environment_slot_blocked",
};
// A workspace key the provider refused says why, which decides what to do.
const KEY_ALERTS = new Set<SystemAlert["code"]>(["credential_llm", "credential_jev"]);
const KEY_REFUSALS = ["authentication", "credit"] as const;

export function systemAlertCopy(
  t: TFunction,
  alert: SystemAlert,
  machine: string,
  providers: ProviderOption[] = [],
  displayName?: string,
) {
  const title = t(`systemAlerts.codes.${alert.code}`, {
    person: displayName?.trim() || alert.person_id || t("systemAlerts.unknownMember"),
    command: alert.command || t("systemAlerts.unknownCommand"),
    provider:
      providers.find((provider) => provider.name === alert.provider)?.title || alert.provider,
    count: alert.occurrence_count,
    machine,
  });
  const refusal = KEY_REFUSALS.find((reason) => reason === alert.reason);
  if (KEY_ALERTS.has(alert.code) && refusal) {
    return { title, detail: t(`systemAlerts.keyRefusals.${refusal}`) };
  }
  const fix = DEVICE_FIXES.find((part) => part === alert.setting);
  if (alert.code === "agent_environment_unavailable" && fix) {
    return { title, detail: t(`systemAlerts.environmentFix.${fix}`, { machine }) };
  }
  const detail = SYSTEM_ALERT_DETAILS[alert.code];
  return { title, detail: detail ? t(detail) : undefined };
}

export function systemAlertSetupTarget(alert: SystemAlert): string {
  if (
    (alert.code === "agent_environment_unavailable" ||
      alert.code === "agent_environment_slot_blocked") &&
    alert.setting === "declaration"
  ) {
    const search = new URLSearchParams({
      section: "environment",
      focus: "agent-environment-declaration",
    });
    return `/setup?${search.toString()}`;
  }
  if (
    alert.code === "agent_environment_slot_blocked" ||
    alert.code === "agent_environment_unavailable" ||
    alert.code === "agent_environment_image_differs" ||
    alert.code === "agent_environment_tool_unavailable"
  ) {
    // The device's environment card, at the row that is the problem: the
    // runtime, the base image, or the snapshot for the device, the tool's
    // own row for a tool.
    let focus = "agent-environment-snapshot";
    if (alert.code === "agent_environment_tool_unavailable" && alert.command) {
      focus = `agent-environment-tool-${alert.command}`;
    } else if (alert.code === "agent_environment_image_differs" || alert.setting === "image") {
      focus = "agent-environment-image-status";
    } else if (alert.setting === "runtime") {
      focus = "agent-environment-runtime";
    }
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
        className="nav-item"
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
  const { t } = useTranslation();
  if (state === "stopped") {
    return null;
  }
  return (
    <span className="nav-status-indicator" role="status" aria-label={label}>
      <ActivityIndicator
        state={state}
        label={state === "running" ? label : t(`overview.runtimeStates.${state}`)}
        compact="decorative"
      />
    </span>
  );
}

function serviceRuntimeNavState(status: RuntimeStatus | undefined): NavRuntimeState {
  if (!status) {
    return "stopped";
  }
  if (runtimeUnitsStopping(status)) {
    return "stopping";
  }
  if (status.scheduler.state === "starting" || status.events.state === "starting") {
    return "starting";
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
  // Keep the last result for each field, including changes from a previous visit.
  const changes = useMutationState({
    filters: { mutationKey: SERVICE_SETTINGS_QUERY_KEY },
    select: (change) => change.state,
  });
  const saveErrors = new Map<keyof ServiceSettings, Error>();
  for (const change of changes) {
    for (const key of Object.keys(change.variables ?? {}) as Array<keyof ServiceSettings>) {
      if (change.status === "error" && change.error) {
        saveErrors.set(key, change.error);
      } else {
        saveErrors.delete(key);
      }
    }
  }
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
    saveErrors,
  };
}

function ServicePage() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const { settings, loadError, save, saving, saveErrors } = useServiceSettings();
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
  const members = new Map(team.data?.members.map((member) => [member.person_id, member]));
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

  const stopError = forceStopMutation.error ?? stopMutation.error;
  const editMemberSettings = (
    <Button component={WorkspaceNavLink} to="/setup?section=members&tab=patrol" variant="default">
      {t("overview.openMemberPatrolSettings")}
    </Button>
  );

  return (
    <Stack gap="lg">
      <Stack gap="xs">
        <Header
          title={t("app.nav.service")}
          action={
            showStopAction ? (
              <Group gap="xs" justify="flex-end">
                <Button
                  leftSection={<Square size={16} />}
                  loading={stopMutation.isPending}
                  variant="default"
                  disabled={stopDisabled || stopMutation.isPending}
                  onClick={() => {
                    if (!startMutation.isPending) startMutation.reset();
                    if (!forceStopMutation.isPending) forceStopMutation.reset();
                    stopMutation.mutate();
                  }}
                >
                  {t("overview.stop")}
                </Button>
                {runtimeStopping && (
                  <Button
                    color="danger"
                    leftSection={<TriangleAlert size={16} />}
                    loading={forceStopMutation.isPending}
                    disabled={stopDisabled || forceStopMutation.isPending}
                    onClick={() => {
                      if (!startMutation.isPending) startMutation.reset();
                      if (!stopMutation.isPending) stopMutation.reset();
                      forceStopMutation.mutate();
                    }}
                  >
                    {t("overview.forceStop")}
                  </Button>
                )}
              </Group>
            ) : (
              <Button
                variant="filled"
                leftSection={<Play size={16} />}
                loading={runtimeStarting}
                disabled={startDisabled}
                onClick={() => {
                  stopMutation.reset();
                  forceStopMutation.reset();
                  startMutation.mutate();
                }}
              >
                {t("overview.start")}
              </Button>
            )
          }
        />
        <ServiceError title={t("overview.startError")} error={startMutation.error} />
        <ServiceError title={t("overview.stopError")} error={stopError} />
      </Stack>
      {!hasProjectConfig && (
        <InfoCallout title={t("overview.setupRequiredTitle")}>
          <Group justify="space-between" align="center">
            <Text size="sm">{t("overview.setupRequiredBody")}</Text>
            <Button component={WorkspaceNavLink} to="/setup" variant="default">
              {t("overview.openSetup")}
            </Button>
          </Group>
        </InfoCallout>
      )}
      <ServiceError title={t("service.loadError")} error={loadError} />
      {!settings && !loadError && <Loading />}
      {activeWorks.length > 0 && <ActiveWorkNotice works={activeWorks} members={members} />}
      {runtimeActive && (
        <Text c="dimmed" size="sm">
          {t("service.settingsApplyAtNextStart")}
        </Text>
      )}
      <SimpleGrid cols={{ base: 1, md: 2 }} spacing="lg">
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
          switchError={saveErrors.get("routine")}
          footer={editMemberSettings}
        >
          <Stack gap="xs">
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
            <ServiceSaveError error={saveErrors.get("routine_interval_minutes")} />
          </Stack>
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
          switchError={saveErrors.get("scheduled")}
          footer={editMemberSettings}
        />
        <ServiceRuntimeSection
          title={t("overview.eventsCard.title")}
          description={t("overview.eventsCard.description")}
          unit={scheduler.data?.events}
          state={eventSourceState(scheduler.data?.scheduler, scheduler.data?.events)}
          enabled={Boolean(settings?.event_queue)}
          disabled={sourceSwitchDisabled(settings?.event_queue)}
          switchLabel={t("service.sourceTarget")}
          onEnabledChange={(event_queue) => save({ event_queue })}
          switchError={saveErrors.get("event_queue")}
          footer={<ChatReceiveResetControl disabled={runtimeActive} />}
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
          {(scheduler.data?.events.events_missing_credential_count ?? 0) > 0 && (
            <InfoCallout title={t("overview.eventsCard.missingCredentialTitle")}>
              <Text size="sm">{t("overview.eventsCard.missingCredentialBody")}</Text>
              <ServiceMembers
                ids={scheduler.data?.events.events_missing_credential_persons}
                members={members}
              />
            </InfoCallout>
          )}
          {(scheduler.data?.events.events_auth_failed_count ?? 0) > 0 && (
            <Refusal>
              <Heading order={5}>{t("overview.eventsCard.authFailedTitle")}</Heading>
              <Text size="sm">{t("overview.eventsCard.authFailedBody")}</Text>
              <ServiceMembers
                ids={scheduler.data?.events.events_auth_failed_persons}
                members={members}
              />
            </Refusal>
          )}
        </ServiceRuntimeSection>
        <ServiceRuntimeSection
          title={t("overview.workerCard.title")}
          description={t("overview.workerCard.description")}
          unit={scheduler.data?.scheduler}
          rows={[
            [
              t("overview.workerCard.workers"),
              t("overview.workerCard.workerValue", {
                workers: scheduler.data?.scheduler.worker_count ?? 0,
                members: scheduler.data?.scheduler.active_member_count ?? activeMembers.length,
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
          <ServiceSaveError error={saveErrors.get("max_consecutive_errors")} />
          <NumberInput
            label={t("service.inProgressTicketLimit")}
            description={t("service.inProgressTicketLimitDescription")}
            min={1}
            max={20}
            allowDecimal={false}
            clampBehavior="strict"
            disabled={!settings}
            value={settings?.max_in_progress_tickets ?? ""}
            onChange={(value) => {
              if (typeof value === "number") save({ max_in_progress_tickets: value });
            }}
          />
          <ServiceSaveError error={saveErrors.get("max_in_progress_tickets")} />
        </ServiceRuntimeSection>
      </SimpleGrid>
      <Stack gap="sm" px="lg">
        <ServiceSwitchSetting
          title={t("service.startWithServer.title")}
          description={t("service.startWithServer.description")}
          enabled={Boolean(settings?.start_with_server)}
          disabled={!settings}
          onChange={(start_with_server) => save({ start_with_server })}
          error={saveErrors.get("start_with_server")}
        />
        <ServiceSwitchSetting
          title={t("service.keepAwake.title")}
          description={t("service.keepAwake.description")}
          serverMachine
          enabled={Boolean(settings?.keep_awake)}
          disabled={!settings}
          onChange={(keep_awake) => save({ keep_awake })}
          error={saveErrors.get("keep_awake")}
        />
      </Stack>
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
      next.delete("assist");
    }
    setSearchParams(next);
  };
  return (
    <Stack className="diagnostics-page" gap="lg">
      <Header
        title={t("diagnostics.title")}
        action={
          <AskAssistantButton
            onClick={() => {
              const next = new URLSearchParams(searchParams);
              next.set("tab", "executions");
              next.set("assist", "global");
              setSearchParams(next);
            }}
          />
        }
      />
      <Tabs className="diagnostics-tabs" value={activeTab} onChange={changeDiagnosticsTab}>
        <Tabs.List>
          <Tabs.Tab value="executions">{t("diagnostics.tabs.executions")}</Tabs.Tab>
          <Tabs.Tab value="memory">{t("diagnostics.tabs.memory")}</Tabs.Tab>
          <Tabs.Tab value="settings">{t("diagnostics.tabs.settings")}</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel value="executions" pt="md">
          <TraceExplorer members={team.data?.members ?? []} />
        </Tabs.Panel>
        <Tabs.Panel value="memory" pt="md">
          <MemoryEventsPanel
            key={memoryFocusKey(memoryFocus)}
            members={team.data?.members ?? []}
            focus={memoryFocus}
          />
        </Tabs.Panel>
        <Tabs.Panel value="settings" pt="md">
          <Card p="lg">
            <Stack gap="lg">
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

function AskAssistantButton({ onClick, label }: { onClick: () => void; label?: string }) {
  const { t } = useTranslation();
  return (
    <Button
      size="compact-xs"
      variant="default"
      leftSection={<Sparkles size={14} aria-hidden />}
      aria-label={label}
      onClick={onClick}
    >
      {t("diagnostics.troubleshooting.open")}
    </Button>
  );
}

function DeveloperDetails({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  return (
    <details className="exec-record-disclosure">
      <summary>{t("diagnostics.executions.developer.title")}</summary>
      {children}
    </details>
  );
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

type DiagnosticsMember = { person_id: string; name: string; person_type?: string };

function DiagnosticsPerson({
  id,
  members,
  iconOnly,
}: {
  id: string;
  members: DiagnosticsMember[];
  iconOnly?: boolean;
}) {
  if (!id) return null;
  const member = members.find((candidate) => candidate.person_id === id);
  return (
    <Person
      name={id}
      displayName={member?.name}
      kind={member?.person_type === "agent" ? "agent" : undefined}
      avatarUrl={member ? memberAvatarUrl(id) : null}
      iconOnly={iconOnly}
    />
  );
}

function MemoryEventsPanel({
  members,
  focus,
}: {
  members: DiagnosticsMember[];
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
    <Card p="lg">
      <Header
        order={3}
        title={t("diagnostics.memory.history")}
        meta={
          memoryEvents.data &&
          t("diagnostics.memory.displayedValue", {
            count: events.length,
            limit: MEMORY_EVENT_LIMIT,
          })
        }
        description={t("diagnostics.memory.description")}
      />
      <div
        className="diagnostics-toolbar"
        role="search"
        aria-label={t("diagnostics.memory.history")}
      >
        <Select
          aria-label={t("diagnostics.memory.person")}
          data={[
            { value: MEMORY_FILTER_ALL, label: t("diagnostics.memory.allPeople") },
            ...selectableMembers.map((member) => ({
              value: member.person_id,
              label: shownName(member.name),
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
      <div className="diagnostics-grid">
        <div className="list diagnostics-list">
          <div className="list-header">{t("diagnostics.memory.entry")}</div>
          {memoryEvents.error ? (
            <div className="empty-row">
              <ErrorMessage error={memoryEvents.error} />
            </div>
          ) : memoryEvents.isPending ? (
            <div className="empty-row">
              <Loading />
            </div>
          ) : events.length === 0 ? (
            <div className="empty-row">{t("diagnostics.memory.empty")}</div>
          ) : (
            events.map((event) => (
              <button
                type="button"
                className="list-row diagnostics-item"
                aria-pressed={memoryEventKey(event) === selectedKey}
                key={memoryEventKey(event)}
                onClick={() => setSelectedId(memoryEventKey(event))}
              >
                <span className="diagnostics-memory-badges">
                  <span>
                    <StateBadge>{memoryActionLabel(t, event.action)}</StateBadge>
                  </span>
                  <span>
                    {event.scope && <StateBadge>{memoryScopeLabel(t, event.scope)}</StateBadge>}
                  </span>
                  <Text span className="list-line" c="dimmed" size="xs">
                    <Time value={event.timestamp} />
                  </Text>
                </span>
                <span className="list-line" title={memoryEventTitle(t, event)}>
                  {memoryEventTitle(t, event)}
                </span>
                <Text span className="list-line" c="dimmed" size="xs" title={event.summary}>
                  {event.summary}
                </Text>
                <DiagnosticsPerson id={event.person_id} members={members} iconOnly />
              </button>
            ))
          )}
        </div>
        <div className="diagnostics-detail">
          {selectedEvent ? (
            <MemoryEventDetail key={selectedKey} event={selectedEvent} members={members} />
          ) : null}
        </div>
      </div>
    </Card>
  );
}

function MemoryEventDetail({
  event,
  members,
}: {
  event: MemoryEvent;
  members: DiagnosticsMember[];
}) {
  const { t } = useTranslation();
  const rows = (
    [
      [t("diagnostics.memory.fields.scope"), memoryScopeLabel(t, event.scope)],
      [
        t("diagnostics.memory.fields.kind"),
        event.kind && t(`diagnostics.memory.kinds.${event.kind}`, { defaultValue: event.kind }),
      ],
      [t("diagnostics.memory.fields.changed"), event.changed_fields.join(", ")],
      [t("diagnostics.memory.fields.queryKeywords"), event.query_keywords.join(", ")],
      [
        t("diagnostics.memory.fields.resultCount"),
        event.result_count === null ? "" : String(event.result_count),
      ],
      [
        t("diagnostics.memory.fields.duration"),
        event.duration_ms === null ? "" : formatDuration(t, event.duration_ms),
      ],
    ] as [string, string][]
  ).filter(([, value]) => value);
  const developerRows = [
    [t("diagnostics.memory.fields.docId"), event.doc_id],
    [t("diagnostics.memory.fields.path"), event.path],
    [t("diagnostics.memory.fields.trace"), event.trace_id ?? ""],
    [t("diagnostics.memory.fields.run"), event.run_id],
    [t("diagnostics.memory.fields.taskRun"), event.task_run_id],
  ].filter(([, value]) => value);
  return (
    <Stack gap="sm">
      <Header
        order={4}
        grow
        title={memoryEventTitle(t, event)}
        badge={<StateBadge>{memoryActionLabel(t, event.action)}</StateBadge>}
        description={event.summary}
        meta={
          <Stack gap="xs">
            <Group gap="sm">
              <DiagnosticsPerson id={event.person_id} members={members} />
              <Time value={event.timestamp} />
            </Group>
            <MemorySourceReferences source={event.source} />
          </Stack>
        }
      />
      {event.body_preview ? (
        <div className="memory-preview">
          <Heading order={5}>{t("diagnostics.memory.bodyPreview")}</Heading>
          <pre>{event.body_preview}</pre>
        </div>
      ) : null}
      {rows.length > 0 ? (
        <dl className="exec-record-meta">
          {rows.map(([label, value]) => (
            <FragmentRow key={label} label={label} value={value} />
          ))}
        </dl>
      ) : null}
      {developerRows.length > 0 || event.source.length > 0 ? (
        <DeveloperDetails>
          <dl className="exec-record-meta">
            {developerRows.map(([label, value]) => (
              <FragmentRow key={label} label={label} value={value} />
            ))}
          </dl>
          {event.source.length > 0 ? (
            <details className="exec-record-disclosure">
              <summary>{t("diagnostics.memory.rawSource")}</summary>
              <pre className="command-output">{JSON.stringify(event.source, null, 2)}</pre>
            </details>
          ) : null}
        </DeveloperDetails>
      ) : null}
    </Stack>
  );
}

function MemorySourceReferences({ source }: { source: unknown }) {
  const { t } = useTranslation();
  if (!Array.isArray(source)) return null;
  const references = new Map<string, string>();
  const uses = new Map<string, number>();
  for (const entry of source) {
    if (!entry || typeof entry !== "object") continue;
    const { url, type } = entry as Record<string, unknown>;
    if (typeof url !== "string" || !url.trim() || references.has(url)) continue;
    const reference = memorySourceLabel(t, url, type);
    const number = (uses.get(reference) ?? 0) + 1;
    uses.set(reference, number);
    references.set(
      url,
      number > 1 ? t("diagnostics.memory.repeatedSource", { reference, number }) : reference,
    );
  }
  if (references.size === 0) return null;

  const label = t("diagnostics.memory.fields.source");
  return (
    <Group gap="xxs" role="group" aria-label={label}>
      <Text span c="dimmed" size="xs">
        {label}
      </Text>
      {Array.from(references, ([url, reference]) => (
        <ReferenceBadge key={url} url={url} reference={reference} />
      ))}
    </Group>
  );
}

function memorySourceLabel(t: TFunction, url: string, type: unknown): string {
  const route = routeOfUrl(url);
  if (route?.name === "ticket") return `${route.repo} #${route.key}`;
  if (route?.name === "pull") return `${route.repo} !${route.number}`;
  if (type === "channel") return t("diagnostics.memory.sourceChannel");
  if (type === "thread") return t("diagnostics.memory.sourceThread");

  const pull = type === "pr" || type === "pull_request";
  if (!pull && type !== "ticket" && type !== "issue") {
    return t("diagnostics.memory.fields.source");
  }

  const kind = t(pull ? "diagnostics.executions.pullRequest" : "diagnostics.executions.ticket");
  // URLs may include comment fragments or query parameters. Keep the full
  // destination in the link and show only the repository and item path.
  try {
    const target = new URL(url);
    return target.host ? `${kind} ${target.host}${target.pathname}` : kind;
  } catch {
    return kind;
  }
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

function TraceExplorer({ members }: { members: DiagnosticsMember[] }) {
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
  const [attrFilter, setAttrFilter] = useState<AttrFilter | null>(null);
  const showGlobalEntry = source === "all" && !attrFilter && personId === "all";
  // The URL owns the selection rather than seeding a copy of it, so a link into
  // this route moves the view — the assistant's citations do exactly that.
  // Without a trace in the URL the pinned Global / system view is shown, so
  // unscoped records (service lifecycle events, global logs such as Slack
  // listener auth failures) are visible the moment the executions tab opens.
  // Global spans every source, so narrowing the filters leaves nothing selected.
  const selectedTraceId = isComposite
    ? null
    : focusedTraceId || (showGlobalEntry ? GLOBAL_TRACE_ID : null);
  const [recordFilter, setRecordFilter] = useState("all");
  const [recordScopeFilter, setRecordScopeFilter] = useState<RecordScopeFilter | null>(null);
  // Both the record detail and the troubleshooting assistant occupy the right
  // edge, so they are one mutually exclusive panel rather than two drawers
  // fighting over the same strip.
  const [rightPanel, setRightPanel] = useState<RightPanel>(null);
  const drawerRecord = rightPanel?.kind === "record" ? rightPanel.record : null;
  const assistantScope = searchParams.get("assist");
  const assistantOpen =
    (assistantScope === "1" || assistantScope === "global" || assistantScope === "record") &&
    diagnosticsTabFromSearch(searchParams.get("tab")) === "executions";
  const isGlobal = !isComposite && selectedTraceId === GLOBAL_TRACE_ID;

  // A record handed to the assistant outlives the drawer it came from, so the
  // question keeps naming the record even after that drawer closes.
  const [assistantRecord, setAssistantRecord] = useState<TraceRecord | null>(null);
  const setAssistantOpen = (open: boolean, record: TraceRecord | null = null) => {
    const next = new URLSearchParams(searchParams);
    if (open) {
      next.set("assist", record ? "record" : "1");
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
  const traceLabel = useCallback(
    (traceId: string) => {
      const trace =
        selectedSummary?.trace_id === traceId
          ? selectedSummary
          : traceItems.find((item) => item.trace_id === traceId);
      return trace ? traceTitle(trace) : "";
    },
    [selectedSummary, traceItems],
  );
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

  const focusedRecord = assistantScope === "record" ? assistantRecord : null;
  const assistantTraceId =
    assistantScope === "global"
      ? ""
      : (focusedRecord?.trace_id ?? (isGlobal ? "" : (selectedTraceId ?? "")));
  const troubleshootingFocus: TroubleshootingFocus = {
    view: assistantTraceId ? "trace" : "global",
    trace_id: assistantTraceId,
    source: source === "all" ? "" : source,
    person_id: personId === "all" ? "" : personId,
    query: query.trim(),
    ...recordFocus(focusedRecord),
  };
  const troubleshootingFocusLabel = focusedRecord
    ? t("diagnostics.troubleshooting.focusRecord", {
        record: diagnosticsRecordLabel(t, focusedRecord),
      })
    : assistantTraceId
      ? t("diagnostics.troubleshooting.focusTrace", {
          command: traceLabel(assistantTraceId) || t("diagnostics.executions.untitled"),
        })
      : t("diagnostics.troubleshooting.focusGlobal");

  // The API returns records oldest-first; show them newest-first so a live
  // (polling) trace surfaces new records at the top without scrolling, matching
  // the descending order used by the rest of the diagnostics UI.
  const timelineRecords = isComposite
    ? compositeTraceRecords(compositeDetail.data ?? [])
    : (detail.data?.records ?? []);
  const hasMemoryRecords =
    !isComposite && timelineRecords.some((record) => record.kind === "memory");
  const detailQuery = isComposite ? compositeDetail : detail;

  // Selecting a different execution resets its per-trace UI state (record
  // filter) at the event source rather than in an effect.
  const selectTrace = (traceId: string) => {
    const next = new URLSearchParams(searchParams);
    next.set("tab", "executions");
    next.delete("trace_ids");
    if (assistantOpen) next.set("assist", "1");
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

  return (
    <Card p="lg">
      <Header
        order={3}
        title={t("diagnostics.executions.history")}
        meta={
          traces.data &&
          t("diagnostics.executions.displayedValue", {
            count: traceItems.length,
            limit: EXECUTION_LIMIT,
          })
        }
        description={t("diagnostics.executions.description")}
      />
      <div
        className="diagnostics-toolbar"
        role="search"
        aria-label={t("diagnostics.executions.history")}
      >
        <Select
          aria-label={t("diagnostics.executions.person")}
          data={[
            { value: "all", label: t("diagnostics.executions.allPeople") },
            ...selectableMembers.map((member) => ({
              value: member.person_id,
              label: shownName(member.name),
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
          <Button
            className="diagnostics-clear-target"
            size="xs"
            variant="default"
            color="neutral"
            rightSection={<XCircle size={14} />}
            aria-label={t("diagnostics.executions.clearTarget", { target: attrFilter.label })}
            onClick={() => {
              setSearchInput(query);
              setAttrFilter(null);
            }}
          >
            {attrFilter.label}
          </Button>
        ) : null}
      </div>
      <div className="diagnostics-grid">
        <div className="list diagnostics-list">
          <div className="list-header">{t("diagnostics.executions.entry")}</div>
          {isComposite ? (
            <button
              type="button"
              className="list-row diagnostics-item"
              aria-pressed
              onClick={() => {
                setRecordFilter("all");
                setRecordScopeFilter(null);
              }}
            >
              <span className="diagnostics-execution-badges">
                <span />
                <span>
                  <StateBadge>{t("diagnostics.executions.compositeBadge")}</StateBadge>
                </span>
              </span>
              <span className="list-line">{t("diagnostics.executions.compositeTitle")}</span>
              <Text span className="list-line" c="dimmed" size="xs">
                {t("diagnostics.executions.compositeSubtitle", { count: compositeTraceIds.length })}
              </Text>
            </button>
          ) : null}
          {showGlobalEntry ? (
            <button
              type="button"
              className="list-row diagnostics-item"
              aria-pressed={isGlobal}
              onClick={() => selectTrace(GLOBAL_TRACE_ID)}
            >
              <span className="diagnostics-execution-badges">
                <span />
                <span>
                  <StateBadge>{t("diagnostics.executions.global.badge")}</StateBadge>
                </span>
              </span>
              <span className="list-line">{t("diagnostics.executions.global.title")}</span>
              <Text span className="list-line" c="dimmed" size="xs">
                {t("diagnostics.executions.global.subtitle")}
              </Text>
            </button>
          ) : null}
          {traces.error ? (
            <div className="empty-row">
              <ErrorMessage error={traces.error} />
            </div>
          ) : traces.isPending ? (
            <div className="empty-row">
              <Loading />
            </div>
          ) : traceItems.length === 0 ? (
            <div className="empty-row">{t("diagnostics.executions.empty")}</div>
          ) : (
            traceItems.map((trace) => {
              const title = traceTitle(trace) || t("diagnostics.executions.untitled");
              const subtitle = traceSubtitle(trace);
              return (
                <div
                  key={trace.trace_id}
                  className="list-row diagnostics-item diagnostics-execution-row"
                >
                  <span className="diagnostics-execution-badges">
                    <span>
                      <TraceStatusIndicator status={trace.status} />
                    </span>
                    <span>
                      <StateBadge>{traceSourceLabel(t, trace.source || "unknown")}</StateBadge>
                    </span>
                    <span>
                      <TraceTargetReference attributes={trace.attributes} />
                    </span>
                    <Text span className="list-line" c="dimmed" size="xs">
                      <Time value={trace.updated_at} timeOnly />
                    </Text>
                  </span>
                  <button
                    type="button"
                    className="list-line diagnostics-execution-select"
                    title={title}
                    aria-pressed={trace.trace_id === selectedTraceId}
                    onClick={() => selectTrace(trace.trace_id)}
                  >
                    {title}
                  </button>
                  <Text span className="list-line" c="dimmed" size="xs" title={subtitle}>
                    {subtitle}
                  </Text>
                  <span className="diagnostics-execution-member">
                    <DiagnosticsPerson id={trace.person_id} members={members} iconOnly />
                    <Text span className="list-line" c="dimmed" size="xs">
                      {trace.runner ? executionPlace(trace.runner) : null}
                    </Text>
                  </span>
                </div>
              );
            })
          )}
        </div>
        <div className="diagnostics-detail">
          {detailQuery.error ? <ErrorMessage error={detailQuery.error} /> : null}
          {isGlobal ? (
            <>
              <div className="exec-summary">
                <Header
                  order={4}
                  grow
                  title={t("diagnostics.executions.global.title")}
                  description={t("diagnostics.executions.global.description")}
                />
              </div>
              {detail.isPending ? (
                <Loading />
              ) : (
                !detail.error && (
                  <ExecTimeline
                    records={timelineRecords}
                    newestFirst
                    filters={GLOBAL_RECORD_FILTERS}
                    filter={recordFilter}
                    scopeFilter={recordScopeFilter}
                    onFilter={setRecordFilter}
                    onScopeFilter={setRecordScopeFilter}
                    onSelect={showRecord}
                  />
                )
              )}
            </>
          ) : selectedSummary ? (
            <>
              <div className="exec-summary">
                <Header
                  order={4}
                  grow
                  title={traceTitle(selectedSummary) || t("diagnostics.executions.untitled")}
                  description={traceSubtitle(selectedSummary)}
                  action={
                    isComposite ? null : (
                      <AskAssistantButton
                        label={t("diagnostics.troubleshooting.openForTrace")}
                        onClick={() => setAssistantOpen(true)}
                      />
                    )
                  }
                />
                <Group gap="xs">
                  <TraceStatusIndicator status={selectedSummary.status} />
                  <StateBadge>
                    {isComposite
                      ? t("diagnostics.executions.compositeBadge")
                      : traceSourceLabel(t, selectedSummary.source || "unknown")}
                  </StateBadge>
                  <TraceTargetReference attributes={selectedSummary.attributes} />
                  {hasMemoryRecords ? (
                    <Button
                      component={WorkspaceNavLink}
                      size="compact-xs"
                      variant="default"
                      to={traceMemoryUrl(searchParams, selectedSummary.trace_id)}
                    >
                      {t("diagnostics.tabs.memory")}
                    </Button>
                  ) : null}
                </Group>
                <Group className="exec-summary-meta" gap="xs">
                  <DiagnosticsPerson id={selectedSummary.person_id} members={members} />
                  <span>
                    {t("diagnostics.executions.meta.started")}{" "}
                    <Time value={selectedSummary.started_at} />
                  </span>
                  <span>
                    {t("diagnostics.executions.meta.duration")} {traceDuration(t, selectedSummary)}
                  </span>
                  {selectedRunners.map((runner) => (
                    <span key={runner}>{executionPlace(runner)}</span>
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
                    <Text span size="xs" c="var(--color-danger-text)">
                      {t("diagnostics.executions.errorChip", {
                        count: selectedSummary.error_count,
                      })}
                    </Text>
                  ) : null}
                </Group>
                {!isComposite ? (
                  <DeveloperDetails key={selectedSummary.trace_id}>
                    <dl className="exec-record-meta">
                      <FragmentRow
                        label={t("diagnostics.executions.developer.traceId")}
                        value={
                          <span className="exec-summary-id">
                            <code>{selectedSummary.trace_id}</code>
                            <CopyButton value={selectedSummary.trace_id} timeout={1500}>
                              {({ copied, copy }) => {
                                const label = t(
                                  copied
                                    ? "diagnostics.executions.copied"
                                    : "diagnostics.executions.copy",
                                );
                                return (
                                  <Tooltip label={label} withArrow>
                                    <ActionIcon
                                      aria-label={label}
                                      size="sm"
                                      color={copied ? "success" : "neutral"}
                                      onClick={copy}
                                    >
                                      {copied ? <CheckCircle2 size={14} /> : <Copy size={14} />}
                                    </ActionIcon>
                                  </Tooltip>
                                );
                              }}
                            </CopyButton>
                          </span>
                        }
                      />
                    </dl>
                  </DeveloperDetails>
                ) : null}
              </div>
              <RunFiles
                traceId={selectedSummary.trace_id}
                finished={isTerminalTraceStatus(selectedSummary.status)}
              />
              {detail.data?.transcript_available === false ? (
                <Text size="sm" c="dimmed">
                  {t("diagnostics.executions.transcriptDeleted")}
                </Text>
              ) : null}
              {detailQuery.isPending ? (
                <Loading />
              ) : (
                !detailQuery.error && (
                  <ExecTimeline
                    records={timelineRecords}
                    newestFirst
                    filter={recordFilter}
                    scopeFilter={recordScopeFilter}
                    onFilter={setRecordFilter}
                    onScopeFilter={setRecordScopeFilter}
                    onSelect={showRecord}
                  />
                )
              )}
            </>
          ) : selectedTraceId && detail.isPending ? (
            <Loading />
          ) : !detailQuery.error ? (
            <div className="empty-row">{t("diagnostics.executions.selectHint")}</div>
          ) : null}
        </div>
      </div>
      <TraceRecordDrawer
        record={drawerRecord}
        members={members}
        onClose={() => showRecord(null)}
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
  newestFirst = false,
  filters = RECORD_FILTERS,
  filter,
  scopeFilter,
  onFilter,
  onScopeFilter,
  onSelect,
}: {
  records: TraceRecord[];
  newestFirst?: boolean;
  filters?: readonly string[];
  filter?: string;
  scopeFilter: RecordScopeFilter | null;
  onFilter?: (value: string) => void;
  onScopeFilter: (filter: RecordScopeFilter | null) => void;
  onSelect: (record: TraceRecord) => void;
}) {
  const { t } = useTranslation();
  const scopes = new Map<string, { scope: RecordScopeFilter; record: TraceRecord }>();
  // Keep the first record in API order even when the visible timeline is reversed.
  for (const record of records) {
    for (const [kind, value] of [
      ["span", record.span_id],
      ["call", record.call_id],
      ["subtree", record.span_id],
    ] as const) {
      if (!value) continue;
      const key = `${kind}:${value}`;
      if (!scopes.has(key)) {
        scopes.set(key, { scope: { kind, value }, record });
      }
    }
  }
  const visible = records
    .filter((record) => !filter || matchesRecordFilter(record, filter))
    .filter((record) => matchesRecordScopeFilter(record, scopeFilter));
  if (newestFirst) visible.reverse();
  return (
    <>
      {onFilter || scopes.size > 0 ? (
        <Group gap="xs">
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
          {scopes.size > 0 ? (
            <Select
              searchable
              clearable
              aria-label={t("diagnostics.executions.recordScope.label")}
              placeholder={t("diagnostics.executions.recordScope.label")}
              clearButtonProps={{
                "aria-label": t("diagnostics.executions.recordScope.clear"),
                "aria-hidden": false,
                tabIndex: 0,
              }}
              w={{ base: "100%", xs: 330 }}
              maw="100%"
              data={Array.from(scopes, ([value, { scope, record }]) => {
                const message = diagnosticsRecordMessage(t, record).trimStart();
                const preview = message.match(/^.{1,96}/u)?.[0].trimEnd();
                const kind = t(`diagnostics.executions.recordScope.${scope.kind}`);
                return {
                  value,
                  label: [kind, diagnosticsRecordLabel(t, record), preview]
                    .filter(Boolean)
                    .join(" · "),
                };
              })}
              filter={({ options, search, limit }) => {
                const query = search.trim().toLowerCase();
                return options
                  .filter(
                    (option) =>
                      "value" in option &&
                      (option.label.toLowerCase().includes(query) ||
                        scopes.get(option.value)?.scope.value.toLowerCase().includes(query)),
                  )
                  .slice(0, limit);
              }}
              renderOption={({ option }) => {
                const item = scopes.get(option.value);
                return (
                  <Stack gap={0} miw={0}>
                    <Text size="xs" lineClamp={2} title={option.label}>
                      {option.label}
                    </Text>
                    {item && (
                      <Text size="xs" c="dimmed" truncate title={item.scope.value}>
                        <Time value={item.record.timestamp} timeOnly /> {item.scope.value}
                      </Text>
                    )}
                  </Stack>
                );
              }}
              value={scopeFilter ? `${scopeFilter.kind}:${scopeFilter.value}` : null}
              onChange={(value) => onScopeFilter(value ? (scopes.get(value)?.scope ?? null) : null)}
            />
          ) : null}
        </Group>
      ) : null}
      <div className="list exec-timeline">
        <div className="list-header exec-timeline-cols">
          <span>{t("diagnostics.executions.recordColumns.time")}</span>
          <span>{t("diagnostics.executions.recordColumns.type")}</span>
          <span>{t("diagnostics.executions.recordColumns.effort")}</span>
          <span>{t("diagnostics.executions.recordColumns.message")}</span>
        </div>
        {visible.length === 0 ? (
          <div className="empty-row">{t("diagnostics.executions.noRecords")}</div>
        ) : (
          visible.map((record, index) => (
            <button
              type="button"
              className="list-row exec-timeline-cols"
              key={`${record.timestamp}-${record.kind}-${index}`}
              onClick={() => onSelect(record)}
            >
              <Text span c="dimmed" size="xs">
                <Time value={record.timestamp} timeOnly />
              </Text>
              <span>
                <RecordBadge record={record} />
              </span>
              <span>
                {record.presentation.effort ? (
                  <StateBadge>
                    {t(`diagnostics.executions.effortLevels.${record.presentation.effort}`, {
                      defaultValue: record.presentation.effort,
                    })}
                  </StateBadge>
                ) : null}
              </span>
              <span className="list-line">{diagnosticsRecordMessage(t, record)}</span>
              <span aria-hidden>›</span>
            </button>
          ))
        )}
      </div>
    </>
  );
}

function diagnosticsRecordLabel(t: TFunction, record: TraceRecord) {
  if (record.kind === "log" && record.level) {
    return t(`diagnostics.logLevels.${record.level.toLowerCase()}`, { defaultValue: record.level });
  }
  if (record.kind === "memory" && !record.presentation.label_key) {
    return t("diagnostics.tabs.memory");
  }
  return tracePresentationLabel(t, record.presentation);
}

function diagnosticsRecordMessage(t: TFunction, record: TraceRecord) {
  // The lifecycle label describes the event; its session ID or path is raw metadata.
  if (["system.started", "system.finished", "session.pointer"].includes(record.type)) return "";
  return tracePresentationMessage(t, record.presentation);
}

function RecordBadge({ record }: { record: TraceRecord }) {
  const { t } = useTranslation();
  const tone = tracePresentationTone(record.presentation);
  const attention = tone === "warning" || tone === "danger";
  return (
    <StateBadge tone={attention ? tone : "neutral"}>{diagnosticsRecordLabel(t, record)}</StateBadge>
  );
}

function TraceRecordDrawer({
  record,
  onClose,
  members,
  onAskAssistant,
}: {
  record: TraceRecord | null;
  onClose: () => void;
  members?: DiagnosticsMember[];
  onAskAssistant?: () => void;
}) {
  const { t } = useTranslation();
  return (
    <Drawer
      opened={Boolean(record)}
      onClose={onClose}
      position="right"
      size="lg"
      title={record ? diagnosticsRecordLabel(t, record) : ""}
    >
      {record ? (
        <TraceRecordDetail record={record} members={members} onAskAssistant={onAskAssistant} />
      ) : null}
    </Drawer>
  );
}

function TraceRecordDetail({
  record,
  members,
  onAskAssistant,
}: {
  record: TraceRecord;
  members?: DiagnosticsMember[];
  onAskAssistant?: () => void;
}) {
  const { t } = useTranslation();
  const message = diagnosticsRecordMessage(t, record);
  const payload = record.payload ?? {};
  const attributes = record.attributes ?? {};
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
      [
        t("diagnostics.executions.developer.member"),
        record.person_id &&
          (members ? (
            <DiagnosticsPerson id={record.person_id} members={members} />
          ) : (
            record.person_id
          )),
      ],
      [t("diagnostics.executions.developer.command"), record.command],
      [t("diagnostics.executions.developer.workflow"), record.workflow],
      ...recordAttributeRows(t, attributes),
    ] as [string, ReactNode][]
  ).filter(([, value]) => value);
  const hasAttributes = Object.keys(attributes).length > 0;
  const hasPayload = Object.keys(payload).length > 0;
  return (
    <Stack gap="sm">
      <div className="exec-record-head">
        <div className="exec-record-head-top">
          <Group gap="xs">
            <RecordBadge record={record} />
            {record.source ? <StateBadge>{traceSourceLabel(t, record.source)}</StateBadge> : null}
            <TraceTargetReference attributes={attributes} />
            <Text span c="dimmed" size="xs">
              <Time value={record.timestamp} />
            </Text>
          </Group>
          {message ? (
            <CopyButton value={message} timeout={1500}>
              {({ copied, copy }) => (
                <Button
                  size="xs"
                  variant="default"
                  leftSection={copied ? <CheckCircle2 size={14} /> : <Copy size={14} />}
                  onClick={copy}
                >
                  {copied
                    ? t("diagnostics.executions.messageCopied")
                    : t("diagnostics.executions.copyMessage")}
                </Button>
              )}
            </CopyButton>
          ) : null}
        </div>
        {message ? (
          <Text className="exec-record-message" size="sm">
            {message}
          </Text>
        ) : null}
      </div>
      {record.kind === "memory" ? <MemorySourceReferences source={payload.source} /> : null}
      {onAskAssistant ? (
        <Group>
          <AskAssistantButton
            label={t("diagnostics.troubleshooting.openForRecord")}
            onClick={onAskAssistant}
          />
        </Group>
      ) : null}
      {metaEntries.length > 0 || hasAttributes || hasPayload ? (
        <DeveloperDetails>
          <Stack gap="sm">
            <dl className="exec-record-meta">
              {metaEntries.map(([label, value]) => (
                <FragmentRow key={label} label={label} value={value} />
              ))}
            </dl>
            {hasAttributes ? (
              <details className="exec-record-disclosure">
                <summary>{t("diagnostics.executions.rawAttributes")}</summary>
                <pre className="command-output">{JSON.stringify(attributes, null, 2)}</pre>
              </details>
            ) : null}
            {hasPayload ? (
              <details className="exec-record-disclosure">
                <summary>{t("diagnostics.executions.payload")}</summary>
                <pre className="command-output">{JSON.stringify(payload, null, 2)}</pre>
              </details>
            ) : null}
          </Stack>
        </DeveloperDetails>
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
  return t(`diagnostics.memory.actions.${action}`, { defaultValue: t("diagnostics.tabs.memory") });
}

function memoryScopeLabel(t: TFunction, scope: string): string {
  return scope ? t(`diagnostics.memory.scopes.${scope}`, { defaultValue: scope }) : "";
}

function memoryEventTitle(t: TFunction, event: MemoryEvent): string {
  return event.title || memoryActionLabel(t, event.action);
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
  next.delete("assist");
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

export type AttrFilter = { key: string; value: string; label: string };

type TraceSearch = { query: string; attrFilter: AttrFilter | null };

// The backend resolves one title per trace (its work target first); the
// command it ran drops to a subtitle when the title says something else.
export function traceTitle(trace: TraceSummary): string {
  return trace.title || trace.command;
}

export function traceSubtitle(trace: TraceSummary): string {
  return trace.title && trace.command && trace.command !== trace.title ? trace.command : "";
}

function TraceTargetReference({ attributes }: { attributes: Record<string, unknown> }) {
  const { t } = useTranslation();
  const reference =
    typeof attributes["target.label"] === "string" ? attributes["target.label"] : "";
  const url = typeof attributes["target.url"] === "string" ? attributes["target.url"] : "";
  if (!reference && !url) return null;
  const pull = attributes["target.kind"] === "pull_request";
  const label = reference
    ? pull && !reference.startsWith("!")
      ? `PR ${reference}`
      : reference
    : t(pull ? "diagnostics.executions.pullRequest" : "diagnostics.executions.ticket");
  return <ReferenceBadge url={url} reference={label} />;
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
    /^!\d+$/.test(token) ||
    (singleToken && /^\d+$/.test(token))
  );
}

export function traceDuration(
  t: TFunction,
  summary: { started_at: string; updated_at: string },
): string {
  const start = Date.parse(summary.started_at);
  const end = Date.parse(summary.updated_at);
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) {
    return "—";
  }
  return formatDuration(t, end - start);
}

function formatDuration(t: TFunction, ms: number): string {
  return ms < 1000
    ? t("diagnostics.units.milliseconds", { value: Math.max(0, Math.round(ms)) })
    : t("diagnostics.units.seconds", { value: (ms / 1000).toFixed(1) });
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

  const descriptionId = useId();

  return (
    <Stack gap="xs">
      <Group gap="xs" align="flex-end">
        <Stack id={descriptionId} flex="1 1 12rem" gap={0}>
          <Text c="dimmed" size="xs">
            {t("overview.eventsCard.chatReset.description")}
          </Text>
          {disabled && (
            <Text c="dimmed" size="xs">
              {t("overview.eventsCard.chatReset.stoppedOnlyHint")}
            </Text>
          )}
        </Stack>
        <Button
          aria-describedby={descriptionId}
          color="danger"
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
      </Group>
      {result ? (
        <Notice>
          {t("overview.eventsCard.chatReset.successBody", {
            members: result.members_reset,
            channels: result.channels_reset,
          })}
        </Notice>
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
          {resetMutation.error && <ErrorMessage error={resetMutation.error} />}
        </Stack>
      </Modal>
    </Stack>
  );
}

function ServiceError({ title, error }: { title: string; error?: Error | string | null }) {
  const { t } = useTranslation();
  if (!error) return null;
  return (
    <Refusal>
      <Heading order={5}>{title}</Heading>
      <Text size="sm" style={{ overflowWrap: "anywhere" }}>
        {errorText(error, t)}
      </Text>
    </Refusal>
  );
}

function ServiceSaveError({ error }: { error?: Error }) {
  const { t } = useTranslation();
  return <ServiceError title={t("service.saveError")} error={error} />;
}

const serviceSwitchStyles = {
  track: { border: "1px solid var(--color-control-border)" },
  thumb: { backgroundColor: "var(--color-control-border)" },
};

function ServiceRuntimeSection({
  title,
  description,
  unit,
  state,
  enabled,
  disabled,
  switchLabel,
  switchError,
  onEnabledChange,
  rows = [],
  children,
  footer,
}: {
  title: string;
  description: string;
  unit?: RuntimeUnitStatus;
  state?: RuntimeUnitStatus["state"];
  enabled?: boolean;
  disabled?: boolean;
  switchLabel?: string;
  switchError?: Error;
  onEnabledChange?: (enabled: boolean) => void;
  rows?: Array<[string, string]>;
  children?: ReactNode;
  footer?: ReactNode;
}) {
  const { t } = useTranslation();
  const stopPending = isStopTimeoutPending(unit);
  const status = stopPending ? "stopping" : (state ?? unit?.state ?? "stopped");
  return (
    <Card component="section" aria-label={title} p="lg">
      <Stack gap="sm" flex={1}>
        <Header
          order={4}
          grow
          title={title}
          badge={!onEnabledChange && <RuntimeStateBadge state={status} />}
          action={
            onEnabledChange && (
              <Switch
                checked={enabled ?? false}
                disabled={disabled}
                label={switchLabel}
                labelPosition="left"
                styles={{
                  ...(!disabled && !enabled ? serviceSwitchStyles : undefined),
                  label: { fontSize: "var(--mantine-font-size-xs)" },
                  labelWrapper: { paddingInlineEnd: "var(--mantine-spacing-xs)" },
                }}
                onChange={(event) => onEnabledChange(event.currentTarget.checked)}
              />
            )
          }
        />
        <ServiceSaveError error={switchError} />
        <Text c="dimmed" size="sm">
          {description}
        </Text>
        {onEnabledChange && status !== "stopped" && (
          <Group gap="xs">
            <RuntimeStateBadge state={status} />
          </Group>
        )}
        {rows.length > 0 && (
          <Text component="dl" size="sm" className="status-list" m={0}>
            {rows.map(([label, value]) => (
              <FragmentRow key={label} label={label} value={value || t("overview.unknown")} />
            ))}
          </Text>
        )}
        {stopPending ? (
          <Text c="dimmed" size="xs">
            {t("overview.stopDelayHint")}
          </Text>
        ) : (
          <ServiceError title={t("overview.runtimeError")} error={unit?.error} />
        )}
        {children}
        {footer && <Box mt="auto">{footer}</Box>}
      </Stack>
    </Card>
  );
}

function ServiceSwitchSetting({
  title,
  description,
  serverMachine = false,
  enabled,
  disabled,
  onChange,
  error,
}: {
  title: string;
  description: string;
  serverMachine?: boolean;
  enabled: boolean;
  disabled: boolean;
  onChange: (enabled: boolean) => void;
  error?: Error;
}) {
  return (
    <Stack component="section" aria-label={title} gap="xs">
      <Box className="setting-row">
        <Box className="setting-row-name">
          <Header
            order={4}
            grow
            title={title}
            badge={serverMachine ? <ServerMachineBadge /> : null}
            description={description}
          />
        </Box>
        <Switch
          aria-label={title}
          checked={enabled}
          disabled={disabled}
          styles={!disabled && !enabled ? serviceSwitchStyles : undefined}
          onChange={(event) => onChange(event.currentTarget.checked)}
        />
      </Box>
      <ServiceSaveError error={error} />
    </Stack>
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
  const describeStatus =
    runtimeDebug.data &&
    t("diagnostics.runtimeDebug.status", {
      logLevel: t(`diagnostics.logLevels.${runtimeDebug.data.log_level.toLowerCase()}`, {
        defaultValue: runtimeDebug.data.log_level,
      }),
      agnoDebug: t(
        runtimeDebug.data.agno_debug
          ? "diagnostics.runtimeDebug.on"
          : "diagnostics.runtimeDebug.off",
      ),
    });
  return (
    <section>
      <Header
        order={4}
        grow
        title={t("diagnostics.runtimeDebug.title")}
        description={describeStatus}
        action={
          <Switch
            checked={enabled}
            disabled={runtimeDebugMutation.isPending || !runtimeDebug.data}
            aria-label={t("diagnostics.runtimeDebug.title")}
            onChange={(event) => runtimeDebugMutation.mutate(event.currentTarget.checked)}
          />
        }
      />
      {runtimeDebug.isPending && <Loading />}
      {runtimeDebug.error && <ErrorMessage error={runtimeDebug.error} />}
      {runtimeDebugMutation.error && <ErrorMessage error={runtimeDebugMutation.error} />}
      {runtimeDebugMutation.isSuccess && <Notice>{t("diagnostics.saved")}</Notice>}
    </section>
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
  const [detailDraft, setDetailDraft] = useState<TranscriptSettingsStatus["detail"] | null>(null);
  const [retentionDraft, setRetentionDraft] = useState<number | string | null>(null);
  const detail = detailDraft ?? settings.data?.detail ?? "standard";
  const retentionDays = retentionDraft ?? settings.data?.retention_days ?? 30;
  const dirty = detail !== settings.data?.detail || retentionDays !== settings.data?.retention_days;
  const mutation = useMutation({
    mutationFn: updateTranscriptSettings,
    onSuccess: (data) => {
      queryClient.setQueryData<TranscriptSettingsStatus>(["transcript-settings"], data);
      setDetailDraft(null);
      setRetentionDraft(null);
    },
  });
  return (
    <Stack component="section" gap="sm">
      <Header
        order={4}
        grow
        title={t("diagnostics.transcripts.title")}
        description={t("diagnostics.transcripts.description")}
        action={
          settings.data && (
            <Button
              variant="filled"
              loading={mutation.isPending}
              disabled={
                !dirty ||
                typeof retentionDays !== "number" ||
                retentionDays < 1 ||
                retentionDays > 3650
              }
              onClick={() => {
                if (typeof retentionDays === "number")
                  mutation.mutate({ detail, retention_days: retentionDays });
              }}
            >
              {t("diagnostics.transcripts.save")}
            </Button>
          )
        }
      />
      {settings.isPending ? <Loading /> : null}
      {settings.error ? <ErrorMessage error={settings.error} /> : null}
      {mutation.error ? <ErrorMessage error={mutation.error} /> : null}
      {mutation.isSuccess && !dirty ? <Notice>{t("diagnostics.saved")}</Notice> : null}
      {settings.data ? (
        <>
          <Group align="flex-end">
            <Select
              label={t("diagnostics.transcripts.detail")}
              data={[
                { value: "standard", label: t("diagnostics.transcripts.standard") },
                { value: "full", label: t("diagnostics.transcripts.full") },
              ]}
              disabled={mutation.isPending}
              allowDeselect={false}
              value={detail}
              onChange={(value) => {
                if (value === "standard" || value === "full") setDetailDraft(value);
              }}
            />
            <NumberInput
              label={t("diagnostics.transcripts.retentionDays")}
              min={1}
              max={3650}
              allowDecimal={false}
              disabled={mutation.isPending}
              value={retentionDays}
              onChange={setRetentionDraft}
            />
          </Group>
          <Text size="xs" c="dimmed">
            {t(
              detail === "full"
                ? "diagnostics.transcripts.fullDescription"
                : "diagnostics.transcripts.standardDescription",
            )}
          </Text>
          <dl className="status-list">
            <dt>{t("diagnostics.transcripts.sessionsTotal")}</dt>
            <dd>{formatBytes(t, settings.data?.total_size_bytes ?? 0)}</dd>
            <dt>{t("diagnostics.transcripts.indexSize")}</dt>
            <dd>
              {t("diagnostics.transcripts.indexUsage", {
                current: formatBytes(t, settings.data?.index_size_bytes ?? 0),
                threshold: formatBytes(t, settings.data?.index_rewrite_threshold_bytes ?? 0),
              })}
            </dd>
            <dt>{t("diagnostics.transcripts.memorySize")}</dt>
            <dd>
              {t("diagnostics.transcripts.memoryUsage", {
                current: formatBytes(t, settings.data?.memory_size_bytes ?? 0),
                maximum: formatBytes(t, settings.data?.memory_max_size_bytes ?? 0),
              })}
            </dd>
          </dl>
        </>
      ) : null}
    </Stack>
  );
}

function formatBytes(t: TFunction, value: number): string {
  if (value < 1024) {
    return t("diagnostics.units.bytes", { value });
  }
  if (value < 1024 * 1024) {
    return t("diagnostics.units.kibibytes", { value: (value / 1024).toFixed(1) });
  }
  return t("diagnostics.units.mebibytes", { value: (value / (1024 * 1024)).toFixed(1) });
}
function FragmentRow({ label, value }: { label: string; value: ReactNode }) {
  return (
    <>
      <dt>{label}</dt>
      <dd>{value}</dd>
    </>
  );
}

type ServiceMemberDetails = TeamSummary["members"][number];
type ServiceMembersById = ReadonlyMap<string, ServiceMemberDetails>;

function ServiceMember({ id, members }: { id?: string; members: ServiceMembersById }) {
  const { t } = useTranslation();
  const member = id ? members.get(id) : undefined;
  return (
    <Person
      name={id || t("overview.unknown")}
      displayName={member?.name}
      kind={member?.person_type === "agent" ? "agent" : undefined}
      avatarUrl={member ? memberAvatarUrl(member.person_id) : null}
    />
  );
}

function ServiceMembers({ ids, members }: { ids?: string[]; members: ServiceMembersById }) {
  return (
    <Stack gap="xs" mt="xs" mah="7rem" style={{ contain: "inline-size", overflowY: "auto" }}>
      {ids?.length ? (
        ids.map((id) => <ServiceMember key={id} id={id} members={members} />)
      ) : (
        <ServiceMember members={members} />
      )}
    </Stack>
  );
}

function ActiveWorkNotice({
  works,
  members,
}: {
  works: RuntimeActiveWork[];
  members: ServiceMembersById;
}) {
  const { t } = useTranslation();
  return (
    <Stack component="section" gap="xs">
      <Header order={4} grow title={t("overview.activeWork.title")} />
      {works.map((work) => (
        <Group key={work.id} gap="xs">
          <ServiceMember id={work.person_id} members={members} />
          <Text size="sm" style={{ overflowWrap: "anywhere" }}>
            {t("overview.activeWork.item", {
              source: t(`overview.activeWork.sources.${work.source}`),
              command: work.command,
            })}
          </Text>
          <Text c="dimmed" size="xs">
            <Time value={work.started_at} />
          </Text>
        </Group>
      ))}
    </Stack>
  );
}

function RuntimeStateBadge({ state }: { state: RuntimeUnitStatus["state"] }) {
  const { t } = useTranslation();
  const label = t(`overview.runtimeStates.${state}`);
  if (state === "stopped" || state === "failed") {
    return <StateBadge tone={state === "failed" ? "danger" : "neutral"}>{label}</StateBadge>;
  }
  return <ActivityIndicator state={state} label={label} />;
}

function TraceStatusIndicator({ status }: { status: string }) {
  const { t } = useTranslation();
  const label = t(`diagnostics.executions.status.${status}`, { defaultValue: status });
  return status === "running" ? (
    <ActivityIndicator state={status} label={label} />
  ) : (
    <StateBadge tone={traceStatusColor(status)}>{label}</StateBadge>
  );
}

export function isStopTimeoutPending(unit: RuntimeUnitStatus | undefined) {
  return Boolean(
    unit?.running && unit.state === "failed" && unit.error?.includes("did not stop before timeout"),
  );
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

// What the command printed, separate from the failure recorded by its trace.
export function commandOutputText(records: TraceRecord[]): string {
  return records
    .filter((item) => item.kind === "io" && item.type === "command.output")
    .map((item) => String(item.payload.output ?? ""))
    .join("");
}

export function CommandRunDetails({
  summary,
  member,
  records,
  loading,
  transcriptAvailable,
  activeTab,
  onTabChange,
}: {
  summary: TraceSummary;
  member: ServiceMemberDetails | undefined;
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
  const failed = summary.status === "failed";
  const failure = failed ? records.find((item) => item.type === "command.failed") : undefined;
  const failureMessage = failure ? tracePresentationMessage(t, failure.presentation) : "";
  const output = commandOutputText(records);
  return (
    <>
      <Stack className="command-run-details" gap="sm">
        <div className="command-run-meta">
          <TraceStatusIndicator status={summary.status} />
          <Person
            name={summary.person_id || t("commands.defaultPerson")}
            displayName={member?.name}
            kind={member?.person_type === "agent" ? "agent" : undefined}
            avatarUrl={summary.person_id ? memberAvatarUrl(summary.person_id) : null}
          />
        </div>
        <RunFiles traceId={summary.trace_id} finished={isTerminalTraceStatus(summary.status)} />
        <Tabs className="command-run-tabs" value={activeTab} onChange={onTabChange}>
          <Tabs.List>
            <Tabs.Tab value="events">{t("commands.events")}</Tabs.Tab>
            <Tabs.Tab value="output">{t("commands.output")}</Tabs.Tab>
          </Tabs.List>
          <Tabs.Panel value="events" pt="sm">
            {transcriptAvailable === false ? (
              <Text size="sm" c="dimmed">
                {t("diagnostics.executions.transcriptDeleted")}
              </Text>
            ) : null}
            {loading ? (
              <Loading />
            ) : (
              <ExecTimeline
                records={records}
                scopeFilter={recordScopeFilter}
                onScopeFilter={setRecordScopeFilter}
                onSelect={setDrawerRecord}
              />
            )}
          </Tabs.Panel>
          <Tabs.Panel value="output" pt="sm">
            <Stack gap="sm">
              {failed ? <Refusal>{failureMessage || t("commands.runFailed")}</Refusal> : null}
              {output ? (
                <pre className="command-output">{output}</pre>
              ) : (
                <Text size="sm" c="dimmed">
                  {t("commands.noOutput")}
                </Text>
              )}
              {failed ? (
                <details className="exec-record-raw">
                  <summary>{t("commands.runFailureDetails")}</summary>
                  <pre className="command-output">
                    {commandFailureDetail(failure ?? { trace_id: summary.trace_id })}
                  </pre>
                </details>
              ) : null}
            </Stack>
          </Tabs.Panel>
        </Tabs>
      </Stack>
      <TraceRecordDrawer record={drawerRecord} onClose={() => setDrawerRecord(null)} />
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

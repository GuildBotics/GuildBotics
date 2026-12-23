import { useState } from "react";
import {
  TrendingUp,
  TrendingDown,
  ArrowUpDown,
  ArrowDown,
  ArrowUp,
  ChevronDown,
  ChevronRight,
} from "lucide-react";
import type { JobSummary, JobPeak } from "../api/types";
import { jobs } from "../api/endpoints";

import { DiskWait } from "../components/DiskWarnings";
import { Card, Stack, Text, UnstyledButton } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { formatBinarySize } from "../../ui/binarySize";
import { useDuration, ErrorMessage, Loading, StateBadge, Time } from "../components/common";
import type { SpaceLevel, SpacePoint } from "../api/types";
import { useT } from "../i18n";
import { spaceQuery, useRunnerLabel } from "../query/hooks";
import { Link } from "../router/Router";
import { href } from "../router/routes";

function Level({ level }: { level: SpaceLevel }) {
  const t = useT();
  return (
    <StateBadge tone={level === "warning" ? "danger" : level === "caution" ? "warning" : "neutral"}>
      {t(`space.${level}`)}
    </StateBadge>
  );
}

function Reading({
  repo,
  p,
  onOpen,
}: {
  repo: string;
  p: SpacePoint;
  onOpen?: (id: string) => void;
}) {
  const runner = useRunnerLabel();
  return (
    <div>
      <Link to={href.job(repo, p.id)} go={onOpen && (() => onOpen(p.id))}>
        {formatBinarySize(p.peak)} / {formatBinarySize(p.limit)} · {p.percent.toFixed(2)}%
      </Link>
      <Text size="xs" c="dimmed" component="div">
        {p.runner && runner(p.runner, true)} · <Time value={p.at} />
      </Text>
    </div>
  );
}

export function useSpaceCounts(repo: string) {
  const t = useT();
  const { data, error } = useQuery(spaceQuery(repo));
  if (!data || error) return null;
  return (["warning", "caution"] as const).map((level) => {
    const count = data.filter((j) => j.areas[0]?.state === level).length;
    const description = t(`space.${level}Count`, { count });
    return count ? (
      <span
        style={{ marginInlineStart: "var(--mantine-spacing-xxs)" }}
        key={level}
        role="img"
        aria-label={description}
        title={description}
      >
        <StateBadge tone={level === "warning" ? "danger" : "warning"}>
          {t(`space.${level}`)} {count}
        </StateBadge>
      </span>
    ) : null;
  });
}

const columns = ["job", "time", "rate", "memory", "area"] as const;
type Column = (typeof columns)[number];
function compare(a: JobSummary, b: JobSummary, key: Column, dir: number) {
  if (key === "job") return dir * a.job.localeCompare(b.job);
  const value = (j: JobSummary) =>
    ({
      time: j.median,
      rate: j.failed / j.runs,
      memory: j.memory?.value,
      area: j.areas[0]?.latest.percent,
    })[key];
  const x = value(a);
  const y = value(b);
  if (x == null || y == null) return Number(x == null) - Number(y == null);
  const severity = (j: JobSummary) => ["normal", "caution", "warning"].indexOf(j.areas[0]!.state);
  return dir * ((key === "area" && severity(a) - severity(b)) || x - y);
}
const percent = (n: number) => Number(n.toFixed(2)) + "%";
const size = (peak: number, limit: number) =>
  formatBinarySize(peak) + " / " + formatBinarySize(limit);
type Props = { repo: string; onOpen: (id: string) => void };

function Trends({ j, repo, onOpen }: Props & { j: JobSummary }) {
  const t = useT();
  const duration = useDuration();
  const dates = Array.from({ length: 30 }, (_, i) =>
    new Date(Date.parse(j.since) + 86400000 * i).toISOString().slice(0, 10),
  );
  function series(
    name: string,
    values: (number | null)[],
    format: (n: number) => string,
    peak: JobPeak | null | "dailyMax",
  ) {
    const max = Math.max(peak === "dailyMax" ? 0 : 1, ...values.map((v) => v ?? 0));
    return (
      <div className="ci-series">
        <span>{name}</span>
        <div className="ci-bars">
          {values.map((v, i) => {
            const label = dates[i] + " · " + (v == null ? t("space.unknown") : format(v));
            return (
              <span key={i} title={label} role="img" aria-label={label}>
                <span
                  style={{
                    height: v == null ? "0" : v === 0 ? "1px" : Math.max(5, (v / max) * 100) + "%",
                  }}
                />
              </span>
            );
          })}
        </div>
        <span>
          {peak === "dailyMax"
            ? t("space.max", { value: format(max) })
            : peak && (
                <Link to={href.job(repo, peak.id)} go={() => onOpen(peak.id)}>
                  {t(peak === j.longest ? "space.longest" : "space.max", {
                    value: format(peak.value),
                  })}
                </Link>
              )}
        </span>
      </div>
    );
  }
  return (
    <div>
      <strong>{t("space.daily")}</strong>
      {series(t("space.time"), j.times, duration, j.longest)}
      {series(t("space.rate"), j.failure_rates, percent, "dailyMax")}
      {series(t("space.memory"), j.memories, percent, j.memory)}
      {series(t("space.area"), j.spaces, percent, j.space)}
      <div className="ci-series">
        <span />
        <div className="ci-dates">
          <span>{dates[0]!.slice(5)}</span>
          <span>{dates[29]!.slice(5)}</span>
        </div>
      </div>
    </div>
  );
}
function JobDetails({ j, ...props }: Props & { j: JobSummary }) {
  const t = useT();
  return (
    <div className="ci-details">
      <Trends j={j} {...props} />
      <div>
        <strong>{t("space.latest")}</strong>
        {!j.areas.length && <div>{t("space.unknown")}</div>}
        {j.areas.map((r) => (
          <div key={r.area} className="ci-reading">
            <span>{r.area}</span>
            <div>
              <Reading {...props} p={r.latest} />
              {r.alert && r.latest.level !== r.state && (
                <>
                  <span>{t("space.trigger")}</span>
                  <Reading {...props} p={r.alert} />
                </>
              )}
            </div>
          </div>
        ))}
      </div>
      {j.failed > 0 && (
        <div>
          <strong>{t("space.recent")}</strong>
          {(j.startup > 0 || j.timeout > 0) && (
            <div>
              {t("space.breakdown", {
                failure: j.failed - j.startup - j.timeout,
                startup: j.startup,
                timeout: j.timeout,
              })}
            </div>
          )}
          {j.recent.map((f) => (
            <div key={f.id}>
              <Link to={href.job(props.repo, f.id)} go={() => props.onOpen(f.id)}>
                <Time value={f.at} />
              </Link>{" "}
              {f.kind !== "failure" && t(`ci.conclusion.${f.kind}`)}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
function RateTrend({ previous_rate, recent_rate }: JobSummary) {
  const t = useT();
  if (previous_rate == null || recent_rate == null || previous_rate === recent_rate) return null;
  const rising = recent_rate > previous_rate;
  const Icon = rising ? TrendingUp : TrendingDown;
  const label = t(rising ? "space.rising" : "space.falling", {
    previous: percent(previous_rate),
    recent: percent(recent_rate),
  });
  return (
    <span role="img" aria-label={label} title={label} style={{ position: "relative" }}>
      <Icon size={14} aria-hidden style={{ verticalAlign: "middle" }} />
    </span>
  );
}

function JobRow({ j, ...props }: Props & { j: JobSummary }) {
  const t = useT();
  const duration = useDuration();
  const [open, setOpen] = useState(false);
  const unknown = t("space.unknown");
  const area = j.areas[0];
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <>
      <div role="row" className="list-row ci-summary" data-open={open}>
        <div role="cell">
          <UnstyledButton aria-expanded={open} onClick={() => setOpen(!open)}>
            <Chevron size={14} aria-hidden />
            {j.job}
          </UnstyledButton>
        </div>
        <div role="cell">
          {j.median == null ? unknown : duration(j.median)}
          {j.longest && (
            <Text size="xs" c="dimmed">
              {t("space.longest", { value: duration(j.longest.value) })}
            </Text>
          )}
        </div>
        <div role="cell">
          <RateTrend {...j} /> {percent((j.failed * 100) / j.runs)}
          <Text size="xs" c="dimmed">
            {j.failed} / {j.runs}
          </Text>
        </div>
        <div role="cell">
          {j.memory ? (
            <>
              {percent(j.memory.value)}
              <Text size="xs" c="dimmed">
                {size(j.memory.peak * 2 ** 20, j.memory.limit * 2 ** 20)}
              </Text>
            </>
          ) : (
            unknown
          )}
        </div>
        <div role="cell">
          {area ? (
            <>
              {area.state !== "normal" && <Level level={area.state} />}{" "}
              {percent(area.latest.percent)}
              <Text size="xs" c="dimmed">
                {area.area} · {size(area.latest.peak, area.latest.limit)}
              </Text>
            </>
          ) : (
            unknown
          )}
        </div>
      </div>
      {open && (
        <div role="row" className="ci-expanded">
          <div role="cell" aria-colspan={5}>
            <JobDetails j={j} {...props} />
          </div>
        </div>
      )}
    </>
  );
}

export function SpacesView(props: Props) {
  const t = useT();
  const { data, error } = useQuery(spaceQuery(props.repo));
  const [sort, setSort] = useState<{ key: Column; dir: number }>({ key: "area", dir: -1 });
  return (
    <Card p="lg">
      <Stack gap="sm">
        <DiskWait repo={props.repo} />
        <Text size="sm">{t("space.intro")}</Text>
        <Text size="xs" c="dimmed">
          {t("space.info")}
        </Text>
        {error && <ErrorMessage message={t("space.loadError")} />}
        {data ? (
          data.length ? (
            <div className="list space-list" role="table" aria-label={t("space.title")}>
              <div className="list-header" role="row">
                {columns.map((key) => {
                  const active = sort.key === key;
                  const Icon = !active ? ArrowUpDown : sort.dir === 1 ? ArrowUp : ArrowDown;
                  return (
                    <div
                      key={key}
                      role="columnheader"
                      aria-sort={active ? (sort.dir === 1 ? "ascending" : "descending") : "none"}
                    >
                      <UnstyledButton
                        onClick={() =>
                          setSort({ key, dir: active ? -sort.dir : key === "job" ? 1 : -1 })
                        }
                      >
                        <Icon size={14} aria-hidden />
                        {t(`space.${key}`)}
                      </UnstyledButton>
                    </div>
                  );
                })}
              </div>
              {data
                .toSorted((a, b) => compare(a, b, sort.key, sort.dir))
                .map((j) => (
                  <JobRow key={j.job} j={j} {...props} />
                ))}
            </div>
          ) : (
            <div className="empty-row">{t("space.empty")}</div>
          )
        ) : (
          !error && <Loading />
        )}
      </Stack>
    </Card>
  );
}
export function AttemptSpaces({ repo, id }: { repo: string; id: string }) {
  const t = useT();
  const { data, error } = useQuery({
    queryKey: ["repo", repo, "spaces", id],
    queryFn: () => jobs.attemptSpaces(repo, id),
  });
  return (
    <>
      <dt>{t("space.title")}</dt>
      <dd>
        {error ? (
          <ErrorMessage error={error} />
        ) : !data ? (
          <Loading />
        ) : (
          ["/tmp", "/work", "RAM"].map((area) => {
            const row = data.find((r) => r.area === area);
            return (
              <div key={area}>
                {area} ·{" "}
                {row ? (
                  <>
                    <Level level={row.latest.level} />
                    <Reading repo={repo} p={row.latest} />
                    {row.previous && (
                      <details>
                        <summary>
                          {t("space.previous", {
                            delta: (row.latest.percent - row.previous.percent).toLocaleString(
                              undefined,
                              { signDisplay: "always", maximumFractionDigits: 2 },
                            ),
                          })}
                        </summary>
                        <Reading repo={repo} p={row.previous} />
                      </details>
                    )}
                  </>
                ) : (
                  t("space.unknown")
                )}
              </div>
            );
          })
        )}
      </dd>
    </>
  );
}

import { DiskWait } from "../components/DiskWarnings";
import { Card, Stack, Text } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { formatBinarySize } from "../../ui/binarySize";
import { ErrorMessage, Loading, StateBadge, Time } from "../components/common";
import type { SpaceLevel, SpacePoint } from "../api/types";
import { useT } from "../i18n";
import { spaceQuery, useRunnerLabel } from "../query/hooks";
import { Link } from "../router/Router";
import { href } from "../router/routes";

export function useSpaceCounts(repo: string) {
  const t = useT();
  const { data } = useQuery(spaceQuery(repo));
  return data
    ? t("space.counts", {
        caution: data.filter((r) => r.state === "caution").length,
        warning: data.filter((r) => r.state === "warning").length,
      })
    : "";
}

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

export function SpacesView({ repo, onOpen }: { repo: string; onOpen: (id: string) => void }) {
  const t = useT();
  const { data, error } = useQuery(spaceQuery(repo));
  if (error) return <ErrorMessage error={error} />;
  if (!data) return <Loading />;
  return (
    <Card p="lg">
      <Stack gap="sm">
        <DiskWait repo={repo} />
        <Text size="sm">{t("space.info")}</Text>
        {!data.length ? (
          <div className="empty-row">{t("space.empty")}</div>
        ) : (
          <div className="list space-list" role="table" aria-label={t("space.title")}>
            <div className="list-header" role="row">
              <span role="columnheader">{t("space.area")}</span>
              <span role="columnheader">{t("space.latest")}</span>
              <span role="columnheader">{t("space.daily")}</span>
            </div>
            {data.map((r) => (
              <div role="row" className="list-row" key={JSON.stringify([r.job, r.area])}>
                <div role="cell">
                  {r.job} · {r.area}
                  <div>
                    <Level level={r.state} />
                  </div>
                </div>
                <div role="cell">
                  <Reading repo={repo} p={r.latest} onOpen={onOpen} />
                  {r.alert && r.alert.id !== r.latest.id && (
                    <>
                      <Text size="xs">{t("space.trigger")}</Text>
                      <Reading repo={repo} p={r.alert} onOpen={onOpen} />
                    </>
                  )}
                </div>
                <div role="cell" className="space-days">
                  {Object.entries(r.daily)
                    .sort(([a], [b]) => b.localeCompare(a))
                    .map(([date, p]) => (
                      <div key={date}>
                        <Link to={href.job(repo, p.id)} title={date} go={() => onOpen(p.id)}>
                          <span className="space-bar" aria-hidden>
                            <span style={{ width: Math.min(100, p.percent) + "%" }} />
                          </span>
                          {date.slice(5)} · {p.percent.toFixed(2)}%
                        </Link>
                      </div>
                    ))}
                </div>
              </div>
            ))}
          </div>
        )}
      </Stack>
    </Card>
  );
}

export function AttemptSpaces({ repo, id }: { repo: string; id: string }) {
  const t = useT();
  const { data, error } = useQuery(spaceQuery(repo, id));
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

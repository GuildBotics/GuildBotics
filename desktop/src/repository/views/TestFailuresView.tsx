import { Button, Card, Group, Stack, Text, TextInput } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useSearchParams } from "react-router";
import { Header } from "../../ui/Header";
import { jobs } from "../api/endpoints";
import { ErrorMessage, Loading, Sha, Time } from "../components/common";
import { useT } from "../i18n";
import { useRunnerLabel } from "../query/hooks";
import { keys } from "../query/keys";
import { Link, ServiceLink } from "../router/Router";
import { href } from "../router/routes";

export function TestFailuresView({ repo }: { repo: string }) {
  const t = useT();
  const runnerLabel = useRunnerLabel();
  const [searchParams, setSearchParams] = useSearchParams();
  const name = searchParams.get("name") ?? "";
  const [draft, setDraft] = useState({ name, value: name });
  if (draft.name !== name) setDraft({ name, value: name });
  const input = draft.value;
  const history = useQuery({
    queryKey: keys.testFailures(repo, name),
    queryFn: () => jobs.testFailures(repo, name),
    enabled: name !== "",
  });
  return (
    <Stack gap="lg">
      <Header title={t("ci.testFailures")} meta={<Link to={href.repo(repo)}>{repo}</Link>} />
      <Card p="lg">
        <Stack gap="sm">
          <form
            onSubmit={(event) => {
              event.preventDefault();
              if (!input.trim()) return;
              if (input === name) void history.refetch();
              else {
                const next = new URLSearchParams(searchParams);
                next.set("name", input);
                setSearchParams(next);
              }
            }}
          >
            <Group align="end" gap="sm">
              <TextInput
                label={t("ci.testName")}
                description={t("ci.testNameHint")}
                value={input}
                onChange={(event) => setDraft({ name, value: event.currentTarget.value })}
                style={{ flex: "1 1 260px", maxWidth: 640 }}
              />
              <Button variant="filled" type="submit" disabled={!input.trim()}>
                {t("ci.searchFailures")}
              </Button>
            </Group>
          </form>
          {name && history.isPending && <Loading />}
          {history.isError && <ErrorMessage error={history.error} />}
          {history.data && (
            <div className="list test-failure-list" role="table" aria-label={name}>
              <div className="list-header" role="row">
                <span role="columnheader">{t("ci.failedAttempt")}</span>
                <span role="columnheader">{t("ci.runner")}</span>
                <span role="columnheader">{t("ci.commit")}</span>
                <span role="columnheader">{t("ci.finished")}</span>
              </div>
              {history.data.length === 0 && (
                <div role="row">
                  <div className="empty-row" role="cell" aria-colspan={4}>
                    {t("ci.noTestFailures")}
                  </div>
                </div>
              )}
              {history.data.map((attempt) => {
                const runner = runnerLabel(attempt.runner, true);
                return (
                  <div key={attempt.attempt_id} className="list-row" role="row">
                    <span className="list-line" role="cell" title={attempt.job}>
                      <ServiceLink url={attempt.url} className="test-failure-link">
                        {attempt.job}
                      </ServiceLink>
                    </span>
                    <Text
                      span
                      size="sm"
                      c="dimmed"
                      className="list-line"
                      role="cell"
                      title={runner}
                    >
                      {runner}
                    </Text>
                    <span role="cell">
                      <Sha value={attempt.sha} />
                    </span>
                    <Text span size="xs" c="dimmed" role="cell">
                      <Time value={attempt.finished_at} />
                    </Text>
                  </div>
                );
              })}
            </div>
          )}
        </Stack>
      </Card>
    </Stack>
  );
}

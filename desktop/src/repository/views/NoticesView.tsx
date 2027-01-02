import { Button, Card, Stack, Text } from "@mantine/core";
import { useDocumentVisibility } from "@mantine/hooks";
import { useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { AttentionDot } from "../../ui/AttentionDot";
import { DisclosureButton, DisclosureRow } from "../../ui/Disclosure";
import { Header } from "../../ui/Header";
import * as api from "../api/endpoints";
import type { Notice } from "../api/types";
import { ErrorMessage, Loading, StateBadge, Time } from "../components/common";
import { useT } from "../i18n";
import { useUnseenNotices } from "../query/hooks";
import { keys } from "../query/keys";
import { ServiceLink } from "../router/Router";

/** What the owner was told of: the notices of the workspace and of the Hub, newest first. */
export function NoticesView({ workspace }: { workspace: string }) {
  const t = useT();
  const client = useQueryClient();
  const list = useInfiniteQuery({
    queryKey: [...keys.notices(workspace), "list"],
    initialPageParam: null as string | null,
    queryFn: ({ pageParam }) => api.workspaces.notices(workspace, pageParam),
    getNextPageParam: (last) => last.next_cursor,
  });
  const unseen = useUnseenNotices(workspace);
  // The dots tell what was unseen on opening the screen, and stay until it is left.
  const [opened, setOpened] = useState<typeof unseen.data>();
  if (!opened && unseen.data && !unseen.isFetching) setOpened(unseen.data);
  const notices = list.data?.pages.flatMap((page) => page.items) ?? [];

  const { mutate: markSeen } = useMutation({
    mutationFn: (through: number) => api.workspaces.markNoticesSeen(workspace, through),
    onSuccess: () => client.invalidateQueries({ queryKey: keys.unseenNotices(workspace) }),
  });
  // Only a list displayed on the screen in front counts as seen. A failed write is not repeated
  // until a newer notice is displayed.
  const inFront = useDocumentVisibility() === "visible";
  const through = inFront && opened && unseen.data?.count ? notices[0]?.id : undefined;
  useEffect(() => {
    if (through) markSeen(through);
  }, [through, markSeen]);

  return (
    <Stack gap="lg">
      <Header title={t("nav.notifications")} />
      <Card p="lg">
        {list.isLoadingError ? (
          <ErrorMessage error={list.error} retry={() => void list.refetch()} />
        ) : list.isPending || unseen.isPending ? (
          <Loading />
        ) : (
          <div className="list notice-list" role="table" aria-label={t("nav.notifications")}>
            <div className="list-header" role="row">
              <span role="columnheader" />
              <span className="list-line-group" role="columnheader">
                <span className="attention-slot" />
                {t("notices.kind")}
              </span>
              <span role="columnheader">{t("notices.title")}</span>
              <span role="columnheader">{t("notices.at")}</span>
            </div>
            {notices.length === 0 ? (
              <div className="empty-row">{t("notices.none")}</div>
            ) : (
              notices.map((notice) => (
                <NoticeRow
                  key={notice.id}
                  notice={notice}
                  unseen={Boolean(
                    opened && notice.id > (notice.hub ? opened.hub_seen : opened.seen),
                  )}
                />
              ))
            )}
          </div>
        )}
        {list.data && list.error && <ErrorMessage error={list.error} />}
        {unseen.error && <ErrorMessage error={unseen.error} />}
        {list.hasNextPage && (
          <Button
            variant="default"
            mt="sm"
            loading={list.isFetching}
            onClick={() => void list.fetchNextPage()}
          >
            {t("notices.loadMore")}
          </Button>
        )}
      </Card>
    </Stack>
  );
}

/** The row opens the whole text under it, which links what the notice is about. */
function NoticeRow({ notice, unseen }: { notice: Notice; unseen: boolean }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  return (
    <>
      <DisclosureRow className="list-row" role="row">
        <div role="cell">
          <DisclosureButton
            label={t("notices.whole", { title: notice.title })}
            open={open}
            onToggle={() => setOpen(!open)}
          />
        </div>
        <div className="list-line-group" role="cell">
          <span className="attention-slot">
            {unseen && <AttentionDot label={t("relations.unseen")} />}
          </span>
          {notice.kind && <StateBadge>{t(`notices.kind.${notice.kind}`)}</StateBadge>}
        </div>
        <div className="list-line" role="cell" title={notice.title}>
          {notice.title}
        </div>
        <Text span size="xs" c="dimmed" role="cell">
          <Time value={notice.created_at} brief />
        </Text>
      </DisclosureRow>
      {open && (
        <div role="row">
          <div role="cell" aria-colspan={4} className="notice-text">
            <Text size="xs" c="dimmed">
              <Time value={notice.created_at} />
            </Text>
            <div>{linked([notice.title, notice.url, notice.body].filter(Boolean).join("\n"))}</div>
          </div>
        </div>
      )}
    </>
  );
}

/** A URL ends before whitespace, quotes and brackets of either script, and punctuation after it. */
const URLS = /(https?:\/\/[^\s<>"、。，．（）「」]*[^\s<>"、。，．（）「」.,;:!?)\]'*])/;

/** The plain text with its URLs as links. */
function linked(text: string) {
  return text.split(URLS).map((part, i) =>
    i % 2 ? (
      <ServiceLink key={i} url={part}>
        {part}
      </ServiceLink>
    ) : (
      part
    ),
  );
}

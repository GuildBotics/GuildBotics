import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { usePageTitle } from "../usePageTitle";
import { useCallback, useEffect, useState, type ReactNode } from "react";

import { onConnectionLost, type ConnectionLoss } from "../api/client";
import { ChangeStreamLost, useChangeStream } from "../repository/query/events";
import { AuthorizeView } from "./AuthorizeView";
import { EnterView } from "./EnterView";
import { AUTHORIZE_PATH, ENTER_PATH, SESSION_QUERY } from "./entryPages";
import { Connecting, NoSessionGuide, UnreachableNotice } from "./Guidance";

/**
 * A page the server serves: the entry and consent pages by their path, and
 * otherwise `children` (the App) once this browser's session is taken up.
 */
type Props = { children: ReactNode; contentClient?: QueryClient };

export function EntryPage({ children, contentClient }: Props) {
  const [page] = useState(() => window.location.pathname);
  if (page === ENTER_PATH) {
    return (
      <EntryTitle>
        <EnterView />
      </EntryTitle>
    );
  }
  if (page === AUTHORIZE_PATH) {
    return (
      <EntryTitle authorize>
        <AuthorizeView />
      </EntryTitle>
    );
  }
  return <AppSession contentClient={contentClient}>{children}</AppSession>;
}

function EntryTitle({ children, authorize }: { children: ReactNode; authorize?: boolean }) {
  const { t } = useTranslation();
  usePageTitle(t(authorize ? "session.authorize.pageTitle" : "session.pageTitle"));
  return children;
}

/**
 * Show `children` while the session holds. A request that finds it gone shows
 * how to enter again. A request that finds the server unreachable keeps the
 * screen under a notice until a retry reaches it, and then reloads what it
 * shows.
 */
function AppSession({ children, contentClient }: Props) {
  const queryClient = useQueryClient();
  const session = useQuery(SESSION_QUERY);
  const [lost, setLost] = useState<ConnectionLoss | null>(null);
  const clearUnreachable = useCallback(() => {
    setLost((previous) => (previous === "unreachable" ? null : previous));
  }, []);
  const streamLost = useChangeStream(
    contentClient ?? queryClient,
    session.data === true && lost !== "signed_out",
    clearUnreachable,
  );
  // A session found gone stays gone: a later failure to reach the server
  // does not bring the screen back.
  useEffect(
    () =>
      onConnectionLost((loss) =>
        setLost((previous) => (previous === "signed_out" ? previous : loss)),
      ),
    [],
  );

  if (lost === "signed_out" || session.data === false) {
    return (
      <EntryTitle>
        <NoSessionGuide />
      </EntryTitle>
    );
  }
  const retry = async () => {
    if ((await session.refetch()).data) {
      setLost(null);
      void (contentClient ?? queryClient).invalidateQueries();
    }
  };
  const notice =
    lost === "unreachable" || session.isError ? (
      <UnreachableNotice retrying={session.isFetching} onRetry={() => void retry()} />
    ) : null;
  if (!session.data) {
    return <EntryTitle>{notice ?? <Connecting />}</EntryTitle>;
  }
  return (
    <ChangeStreamLost.Provider value={streamLost}>
      {children}
      {notice}
    </ChangeStreamLost.Provider>
  );
}

import { useInfiniteQuery } from "@tanstack/react-query";
import * as api from "../api/endpoints";
import { keys } from "./keys";

export function usePullList(repo: string, state: "open" | "closed" | "all") {
  return useInfiniteQuery({
    queryKey: keys.pullList(repo, state),
    initialPageParam: null as string | null,
    queryFn: ({ pageParam }) =>
      api.repos.pulls(repo, state, pageParam, state === "open" ? "active" : undefined),
    getNextPageParam: (last) => last.next_cursor,
  });
}

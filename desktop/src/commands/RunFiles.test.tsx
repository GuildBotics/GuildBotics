import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { expect, it } from "vitest";
import { fakeApi, json } from "../test/http";
import { TestMantineProvider } from "../test/TestMantineProvider";
import "../i18n";
import { RunFiles } from "./RunFiles";

it("offers a download only after the run finishes", async () => {
  const path = "/-/guildbotics/api/diagnostics/traces/run-id/files";
  const api = fakeApi({ [`GET ${path}`]: json(200, { files: ["nested/report.pdf"] }) });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (finished: boolean) => (
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <RunFiles traceId="run-id" finished={finished} records={[]} />
      </TestMantineProvider>
    </QueryClientProvider>
  );
  const { rerender } = render(view(false));
  expect(api.calls("GET", path)).toHaveLength(0);
  rerender(view(true));
  const link = await screen.findByRole("link", { name: "nested/report.pdf" });
  expect(link).toHaveAttribute(
    "href",
    "/-/guildbotics/api/diagnostics/traces/run-id/file?path=nested%2Freport.pdf",
  );
  expect(link).toHaveAttribute("download", "report.pdf");
});

it("shows oversized outputs without a download link", async () => {
  fakeApi({
    "GET /-/guildbotics/api/diagnostics/traces/large/files": json(200, {
      files: [],
      oversized: ["large.bin"],
    }),
  });
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <TestMantineProvider>
        <RunFiles traceId="large" finished records={[]} />
      </TestMantineProvider>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/large.bin/)).toBeInTheDocument();
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
});

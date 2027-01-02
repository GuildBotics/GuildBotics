import { vi } from "vitest";

/** A single tab's EventSource, with its browser lock already available. */
export class TestChangeSource extends EventTarget {
  static current: TestChangeSource | undefined;
  static CLOSED = 2;
  readyState = 0;
  onopen?: () => void;
  onerror?: () => void;

  constructor(readonly url: string) {
    super();
    TestChangeSource.current = this;
  }

  open() {
    this.readyState = 1;
    this.onopen?.();
  }

  disconnect() {
    this.readyState = 0;
    this.onerror?.();
  }

  change(data: unknown) {
    this.dispatchEvent(new MessageEvent("change", { data: JSON.stringify(data) }));
  }

  close() {
    this.readyState = TestChangeSource.CLOSED;
  }
}

export function installChangeSource() {
  TestChangeSource.current = undefined;
  vi.stubGlobal("EventSource", TestChangeSource);
  const locks = {
    request: async (_name: string, _options: unknown, granted: () => Promise<void>) => granted(),
  };
  // Navigator getters require the original instance as their receiver.
  vi.stubGlobal(
    "navigator",
    new Proxy(navigator, {
      get: (target, key) => (key === "locks" ? locks : Reflect.get(target, key)),
    }),
  );
}

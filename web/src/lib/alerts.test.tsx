import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";

import { AlertsProvider, useOpenAlerts, useOptionalOpenAlerts } from "./alerts";
import type { ListState } from "./realtime";
import type { Alert } from "./types";

const list: ListState<Alert> = {
  items: [],
  total: 0,
  loading: false,
  error: null,
  reload: () => {},
};

function withProvider({ children }: { children: ReactNode }) {
  return <AlertsProvider value={list}>{children}</AlertsProvider>;
}

describe("the Layout's open alerts", () => {
  it("are what the provider gives", () => {
    expect(renderHook(() => useOpenAlerts(), { wrapper: withProvider }).result.current).toBe(list);
    expect(
      renderHook(() => useOptionalOpenAlerts(), { wrapper: withProvider }).result.current,
    ).toBe(list);
  });

  it("are none outside a provider, for what renders without one", () => {
    expect(renderHook(() => useOptionalOpenAlerts()).result.current).toBeNull();
  });
});

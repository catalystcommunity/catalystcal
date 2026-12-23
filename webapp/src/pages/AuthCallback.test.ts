import { beforeEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor } from "@testing-library/dom";

const complete = vi.fn();
vi.mock("~/data/clients", () => ({
  authClient: { complete: (...a: unknown[]) => complete(...a), me: vi.fn(), resumeSession: vi.fn(), endSession: vi.fn() },
  calendarClient: { listCalendars: vi.fn(async () => ({ calendars: [] })) },
}));

import { AuthCallback } from "./AuthCallback";
import { mount } from "~/test/render";

describe("AuthCallback", () => {
  beforeEach(() => {
    sessionStorage.clear();
    complete.mockReset();
  });

  it("uses the token from the API's callback page one time", async () => {
    sessionStorage.setItem("catalystcal.auth.token", "sealed");
    complete.mockRejectedValue(new Error("refused by the server"));
    await mount(new AuthCallback());
    await waitFor(() => expect(screen.getByRole("alert")).toBeTruthy());
    expect(complete).toHaveBeenCalledTimes(1);
    expect(complete.mock.calls[0]?.[0]).toMatchObject({ encryptedToken: "sealed" });
    expect(sessionStorage.getItem("catalystcal.auth.token")).toBeNull();
  });

  it("shows an error when there is no token", async () => {
    await mount(new AuthCallback());
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("did not send a sign-in token"));
    expect(complete).not.toHaveBeenCalled();
  });
});

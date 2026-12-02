import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import SecuritySection from "./SecuritySection";

type Settings = { required: "disabled_for_local" | "enabled"; username: string; password_set: boolean };
type Call = { url: string; method?: string; body?: string };

function mockApi(initial: Settings) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, method: init?.method, body: init?.body as string | undefined });
      if (init?.method === "PUT") {
        const b = JSON.parse(init.body as string);
        return new Response(JSON.stringify({ required: b.required, username: b.username, password_set: true }), { status: 200 });
      }
      return new Response(JSON.stringify(initial), { status: 200 });
    }),
  );
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

const putBody = (calls: Call[]) => JSON.parse(calls.find((c) => c.method === "PUT")!.body!);

describe("SecuritySection", () => {
  it("defaults to requiring a login when one is set up for the first time", async () => {
    const calls = mockApi({ required: "disabled_for_local", username: "", password_set: false });
    render(<SecuritySection />);
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getByLabelText("Username")).toBeEnabled());

    await user.type(screen.getByLabelText("Username"), "me");
    await user.type(screen.getByLabelText("Password"), "long enough pw");
    expect(screen.getByLabelText("Authentication required")).toHaveValue("enabled");
    expect(screen.queryByLabelText("Current password")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(putBody(calls)).toEqual({ required: "enabled", username: "me", password: "long enough pw" });
  });

  it("keeps an explicit choice of the local bypass", async () => {
    const calls = mockApi({ required: "disabled_for_local", username: "", password_set: false });
    render(<SecuritySection />);
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getByLabelText("Username")).toBeEnabled());

    await user.selectOptions(screen.getByLabelText("Authentication required"), "disabled_for_local");
    await user.type(screen.getByLabelText("Username"), "me");
    await user.type(screen.getByLabelText("Password"), "long enough pw");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(putBody(calls).required).toBe("disabled_for_local");
  });

  it("sends the current password once a login exists", async () => {
    const calls = mockApi({ required: "enabled", username: "me", password_set: true });
    render(<SecuritySection />);
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getByLabelText("Current password")).toBeInTheDocument());

    await user.type(screen.getByLabelText("New password"), "a new password");
    await user.type(screen.getByLabelText("Current password"), "long enough pw");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(putBody(calls)).toEqual({
      required: "enabled",
      username: "me",
      password: "a new password",
      current_password: "long enough pw",
    });
  });
});

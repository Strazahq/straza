import { afterEach, describe, expect, it } from "vitest";
import { act, render, screen } from "@testing-library/react";
import { BASE, navigate, pathFor, requestOf, resolve, useRequestID, useSelfRoute } from "./router";

function Shown() {
  return <span data-testid="tab">{useSelfRoute()}</span>;
}

function Named() {
  return <span data-testid="request">{useRequestID()}</span>;
}

afterEach(() => window.history.replaceState(null, "", "/"));

describe("the self-service router", () => {
  it.each([
    ["/self-service/", "home"],
    ["/self-service", "home"],
    ["/self-service/approvals", "approvals"],
    ["/self-service/servers", "servers"],
    ["/self-service/devices/", "devices"],
    ["/self-service/browser", "devices"],
    ["/self-service/requests", "approvals"],
    ["/self-service/credentials", "servers"],
    ["/self-service/nope", "home"],
    ["/console/approvals", "home"],
    ["/self-service/toString", "home"],
  ])("reads %s as the page %s", (path, tab) => {
    expect(resolve(path)).toBe(tab);
  });

  it("addresses every page under the base, Home at the page's own address", () => {
    expect(BASE).toBe("/self-service/");
    expect(pathFor("home")).toBe("/self-service/");
    expect(pathFor("approvals")).toBe("/self-service/approvals");
    expect(pathFor("servers")).toBe("/self-service/servers");
    expect(pathFor("devices")).toBe("/self-service/devices");
  });

  // Phones, mails and Slack hold the old addresses, and the server's own
  // sign-in callback sends the provider's answer behind the # of one.
  it.each([
    ["/self-service/browser?from=signin", "devices", "", "/self-service/devices?from=signin"],
    ["/self-service/requests", "approvals", "", "/self-service/approvals"],
    ["/self-service/requests/apr_push", "approvals", "apr_push", "/self-service/approvals/apr_push"],
    ["/self-service/requests/apr%2Fx/?a=1", "approvals", "apr/x", "/self-service/approvals/apr%2Fx?a=1"],
    ["/self-service/requests/%E0%A4%A", "approvals", "", "/self-service/approvals"],
    ["/self-service/credentials#connect&code=c0de&state=st4te", "servers", "", "/self-service/servers#connect&code=c0de&state=st4te"],
  ])("takes the old address %s to %s and puts the new one in the address bar", (old, tab, id, now) => {
    window.history.replaceState(null, "", old);
    render(<><Shown /><Named /></>);
    expect(screen.getByTestId("tab").textContent).toBe(tab);
    expect(screen.getByTestId("request").textContent).toBe(id);
    expect(window.location.pathname + window.location.search + window.location.hash).toBe(now);
  });

  it("takes an old address that Back restores to the new one too", () => {
    render(<><Shown /><Named /></>);
    act(() => {
      window.history.replaceState(null, "", "/self-service/requests/apr_push");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    expect(window.location.pathname).toBe("/self-service/approvals/apr_push");
    expect([screen.getByTestId("tab").textContent, screen.getByTestId("request").textContent]).toEqual(["approvals", "apr_push"]);
  });

  it("leaves an unknown address as it is and shows Home", () => {
    window.history.replaceState(null, "", "/self-service/nope");
    render(<Shown />);
    expect(screen.getByTestId("tab").textContent).toBe("home");
    expect(window.location.pathname).toBe("/self-service/nope");
  });

  it.each([
    ["/self-service/requests/apr_push", "approvals", "apr_push"],
    ["/self-service/approvals/apr_push", "approvals", "apr_push"],
    ["/self-service/approvals/apr_push/", "approvals", "apr_push"],
    ["/self-service/approvals/apr%2Fx", "approvals", "apr/x"],
    ["/self-service/approvals/%E0%A4%A", "approvals", ""],
    ["/self-service/approvals", "approvals", ""],
    ["/self-service/devices/apr_push", "devices", ""],
    ["/self-service/apr_push", "home", ""],
  ])("reads %s as the page %s naming the request %j", (path, tab, id) => {
    expect(resolve(path)).toBe(tab);
    expect(requestOf(path)).toBe(id);
  });

  it("addresses one request under Approvals and no other", () => {
    expect(pathFor("approvals", "apr_push")).toBe("/self-service/approvals/apr_push");
    expect(pathFor("approvals", "apr/x")).toBe("/self-service/approvals/apr%2Fx");
    expect(pathFor("devices", "apr_push")).toBe("/self-service/devices");
    expect(pathFor("home", "apr_push")).toBe("/self-service/");
  });

  it("follows the request in the address through navigate, a reload and Back", () => {
    window.history.replaceState(null, "", "/self-service/approvals/apr_push");
    const reload = render(<><Shown /><Named /></>);
    expect(screen.getByTestId("tab").textContent).toBe("approvals");
    expect(screen.getByTestId("request").textContent).toBe("apr_push");
    reload.unmount();

    render(<><Shown /><Named /></>);
    act(() => navigate("approvals"));
    expect(window.location.pathname).toBe("/self-service/approvals");
    expect(screen.getByTestId("request").textContent).toBe("");
    act(() => navigate("approvals", false, "apr_sum"));
    expect(window.location.pathname).toBe("/self-service/approvals/apr_sum");
    expect(screen.getByTestId("request").textContent).toBe("apr_sum");
    act(() => {
      window.history.replaceState(null, "", "/self-service/approvals/apr_env");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    expect(screen.getByTestId("request").textContent).toBe("apr_env");
    act(() => navigate("home"));
    expect(screen.getByTestId("tab").textContent).toBe("home");
    expect(screen.getByTestId("request").textContent).toBe("");
  });
});

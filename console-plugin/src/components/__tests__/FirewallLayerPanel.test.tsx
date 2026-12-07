import React from "react";
import { render, screen } from "@testing-library/react";
import "@testing-library/jest-dom";
import { Drawer, DrawerContent } from "@patternfly/react-core";
import FirewallLayerPanel from "../FirewallLayerPanel";

jest.mock("react-router-dom-v5-compat", () => ({
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));

const panel = (objectKinds?: Record<string, string>) => ({
  title: "p / r",
  layers: [{ layer: "OVN", state: "Enforced", objects: ["fw-a", "fw-b"] }],
  objectKinds,
});

describe("FirewallLayerPanel object kinds", () => {
  it("names NetworkPolicy for a primary-network object and MultiNetworkPolicy otherwise", () => {
    render(
      <Drawer isExpanded>
        <DrawerContent
          panelContent={
            <FirewallLayerPanel
              panel={panel({ "fw-a": "NetworkPolicy" })}
              onClose={() => {}}
            />
          }
        >
          body
        </DrawerContent>
      </Drawer>,
    );
    const text = screen.getByTestId("layer-panel").textContent;
    expect(text).toContain("fw-a (NetworkPolicy)");
    expect(text).toContain("fw-b (MultiNetworkPolicy)");
  });

  it("links a NetworkPolicy to the NetworkPolicy page and a MultiNetworkPolicy to the OVN policies page", () => {
    render(
      <Drawer isExpanded>
        <DrawerContent
          panelContent={
            <FirewallLayerPanel
              panel={panel({ "fw-a": "NetworkPolicy" })}
              onClose={() => {}}
            />
          }
        >
          body
        </DrawerContent>
      </Drawer>,
    );
    expect(screen.getByText("fw-a").closest("a")).toHaveAttribute(
      "href",
      "/k8s/all-namespaces/networking.k8s.io~v1~NetworkPolicy?name=fw-a",
    );
    expect(screen.getByText("fw-b").closest("a")).toHaveAttribute(
      "href",
      "/vpc-networking/ovn-policies",
    );
  });
});

// Alpenglow: the shared address control and the cells of a server row.
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { gameAddress, isWildcardIp, ServerAddress } from "@/features/servers/server-address";
import { ServerUptimeCell, ServerUsageCell } from "@/features/servers/server-row-cells";
import { renderWithProviders } from "@/test/render";

describe("game address", () => {
  it("never takes a wildcard bind address for an address to connect to", () => {
    for (const ip of ["0.0.0.0", "::", "::0", "0:0:0:0:0:0:0:0", "::ffff:0.0.0.0"]) {
      expect(isWildcardIp(ip), ip).toBe(true);
      expect(gameAddress({ ip, port: 25565 })).toEqual({ kind: "wildcard" });
    }
    for (const ip of ["10.0.0.0", "203.0.113.5", "::1", "2001:db8::", "::ffff:10.0.0.0"]) {
      expect(isWildcardIp(ip), ip).toBe(false);
    }
  });

  it("puts IPv6 in brackets before the port and honours show_port", () => {
    const text = (allocation: Parameters<typeof gameAddress>[0]) => {
      const address = gameAddress(allocation);
      return address.kind === "address" ? address.text : address.kind;
    };
    expect(text({ ip: "203.0.113.5", port: 25565 })).toBe("203.0.113.5:25565");
    expect(text({ ip: "2001:db8::5", port: 25565 })).toBe("[2001:db8::5]:25565");
    expect(text({ ip: "2001:db8::5", port: 25565, show_port: true })).toBe("[2001:db8::5]:25565");
    expect(text({ ip: "203.0.113.5", port: 25565, show_port: false })).toBe("203.0.113.5");
    expect(text({ ip: "2001:db8::5", port: 25565, show_port: false })).toBe("2001:db8::5");
    expect(text(null)).toBe("none");
    expect(text(undefined)).toBe("none");
  });
});

describe("ServerAddress", () => {
  it("copies exactly the shown address and says so; the alias is only a label", async () => {
    const user = userEvent.setup();
    const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
    renderWithProviders(
      <ServerAddress
        serverName="Lobby"
        allocation={{ ip: "2001:db8::5", port: 25565, alias: "play.example.com" }}
      />,
    );
    const button = screen.getByRole("button", {
      name: "Copy the address of Lobby: [2001:db8::5]:25565",
    });
    expect(button).not.toHaveTextContent("play.example.com");
    expect(screen.getByText("play.example.com")).toBeInTheDocument();
    await user.click(button);
    expect(write).toHaveBeenCalledWith("[2001:db8::5]:25565");
    expect(await screen.findByRole("status")).toHaveTextContent("Copied");
  });

  it("says why there is nothing to copy", () => {
    const first = renderWithProviders(
      <ServerAddress allocation={{ ip: "0.0.0.0", port: 25565, alias: null }} />,
    );
    expect(screen.getByText("No public address set")).toBeInTheDocument();
    expect(screen.queryByText(/0\.0\.0\.0/)).toBeNull();
    expect(screen.queryByRole("button")).toBeNull();
    first.unmount();
    renderWithProviders(<ServerAddress allocation={null} />);
    expect(screen.getByText("No address assigned")).toBeInTheDocument();
    expect(screen.queryByRole("button")).toBeNull();
  });
});

describe("ServerUsageCell", () => {
  const usage = { value: "1.8 GiB", limit: "/ 2 GiB", share: 90 };
  const cell = () => document.querySelector("[data-usage=memory]") as HTMLElement;

  it("shows the value, the limit and a warning in words", () => {
    renderWithProviders(<ServerUsageCell metric="memory" usage={usage} />);
    expect(cell()).toHaveTextContent("near the limit1.8 GiB / 2 GiB");
    expect(cell().querySelector("svg.lucide-triangle-alert")).not.toBeNull();
    expect(cell().querySelector("[data-meter]")).toHaveAttribute("data-metric", "memory");
  });

  it("never turns a missing value into a zero, and names the reason", () => {
    const first = renderWithProviders(
      <ServerUsageCell metric="memory" usage={undefined} limit="/ 2 GiB" />,
    );
    expect(cell()).toHaveTextContent("—No live values / 2 GiB");
    first.unmount();
    renderWithProviders(
      <ServerUsageCell metric="memory" usage={undefined} reading={{ kind: "offline" }} />,
    );
    expect(cell()).toHaveTextContent("—Offline");
    expect(cell()).not.toHaveTextContent("0");
    // No track either: an empty one would read as zero.
    expect(cell().querySelector("[data-meter]")).toBeNull();
  });

  it("says how old a stale value is", () => {
    renderWithProviders(
      <ServerUsageCell metric="memory" usage={usage} reading={{ kind: "stale", age: "3 min" }} />,
    );
    expect(within(cell()).getByText("3 min old")).toBeInTheDocument();
  });

  it("draws no scale for a value without a limit", () => {
    renderWithProviders(
      <ServerUsageCell
        metric="memory"
        usage={{ value: "3 GiB", limit: "no limit", share: undefined }}
      />,
    );
    expect(cell()).toHaveTextContent("3 GiB no limit");
    expect(cell().querySelector("[data-meter]")).toBeNull();
  });
});

describe("ServerUptimeCell", () => {
  it("shows the duration, or a dash with the reason", () => {
    const first = renderWithProviders(
      <ServerUptimeCell since="2026-11-23T09:31:00Z" text="29 min" />,
    );
    expect(screen.getByText("29 min")).toHaveAttribute("datetime", "2026-11-23T09:31:00Z");
    first.unmount();
    renderWithProviders(<ServerUptimeCell offline />);
    expect(screen.getByText("Offline")).toHaveClass("sr-only");
  });
});

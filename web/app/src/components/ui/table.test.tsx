import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  Table,
  TableBody,
  TableCell,
  TableFrame,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";

function Frame(props: { label?: string }) {
  return (
    <TableFrame aria-label={props.label} data-testid="frame">
      <Table>
        <TableBody>
          <TableRow>
            <TableCell>Lobby</TableCell>
          </TableRow>
        </TableBody>
      </Table>
    </TableFrame>
  );
}

describe("TableFrame (MWG responsive-table)", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Task: TASK-0282 AC-03
  it("is a named region when given a name, and no tab stop while the table fits", () => {
    render(<Frame label="Servers" />);
    const frame = screen.getByRole("region", { name: "Servers" });
    expect(frame.hasAttribute("tabindex")).toBe(false);
  });

  // Task: TASK-0282 AC-03
  it("becomes a keyboard stop while it scrolls sideways", () => {
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        disconnect() {}
      },
    );
    vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(900);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(390);
    render(<Frame label="Servers" />);
    expect(screen.getByRole("region", { name: "Servers" })).toHaveAttribute("tabindex", "0");
  });

  // Task: TASK-0282 AC-03
  it("has no region role without a name", () => {
    render(<Frame />);
    expect(screen.queryByRole("region")).toBeNull();
    expect(screen.getByTestId("frame")).toBeInTheDocument();
  });

  // Task: TASK-0338 AC-01
  it("contains absolutely positioned cell content, so an sr-only head cannot widen the page", () => {
    render(<Frame label="Servers" />);
    expect(screen.getByRole("region", { name: "Servers" })).toHaveClass("relative");
  });
});

function StickyTable() {
  return (
    <TableFrame aria-label="Servers">
      <Table>
        <TableHeader sticky data-testid="head">
          <TableRow>
            <TableHead>Name</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          <TableRow>
            <TableCell>Lobby</TableCell>
          </TableRow>
        </TableBody>
      </Table>
    </TableFrame>
  );
}

function stubOverflow(scrollWidth: number) {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
  vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(scrollWidth);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(390);
}

describe("TableHeader sticky (density rule 4)", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Task: TASK-0311 AC-03
  it("sticks to the page while the frame fits", () => {
    stubOverflow(390);
    render(<StickyTable />);
    const head = screen.getByTestId("head");
    expect(head).toHaveAttribute("data-sticky");
    expect(head.className).toContain("[&_th]:sticky");
  });

  // Task: TASK-0311 AC-03
  it("stays in place while the frame scrolls sideways, so it cannot cover the first rows", () => {
    stubOverflow(900);
    render(<StickyTable />);
    expect(screen.getByRole("region", { name: "Servers" })).toHaveAttribute("data-overflowing");
    const head = screen.getByTestId("head");
    expect(head).not.toHaveAttribute("data-sticky");
    expect(head.className).not.toContain("sticky");
  });

  // Task: TASK-0311 AC-03
  it("keeps focused body controls clear of a sticky head (WCAG 2.4.11)", () => {
    stubOverflow(390);
    render(<StickyTable />);
    expect(screen.getByRole("region", { name: "Servers" }).className).toContain(
      "[&_tbody_:is(a,button,input,select,textarea,[tabindex])]:scroll-mt-12",
    );
  });

  // Task: TASK-0311 AC-03
  it("sticks outside a frame as before", () => {
    render(
      <table>
        <TableHeader sticky data-testid="head" />
      </table>,
    );
    expect(screen.getByTestId("head")).toHaveAttribute("data-sticky");
  });
});

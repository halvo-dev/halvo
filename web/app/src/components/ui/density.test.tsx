import { readFileSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { PageHeader } from "@/components/layout/page-header";
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import {
  SideSheet,
  SideSheetBody,
  SideSheetContent,
  SideSheetHeader,
  SideSheetTitle,
  SideSheetTrigger,
} from "@/components/ui/side-sheet";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { renderWithProviders } from "@/test/render";

// The shared density pieces of docs/design/density-and-layout.md (TASK-0302).

describe("Dialog sizes (density rule 7)", () => {
  // Task: TASK-0302 AC-01
  it.each([
    [undefined, "md", "sm:max-w-[35rem]"],
    ["sm", "sm", "sm:max-w-[25rem]"],
    ["lg", "lg", "sm:max-w-[45rem]"],
  ] as const)("size %s renders the %s width", async (size, expected, width) => {
    const user = userEvent.setup();
    renderWithProviders(
      <Dialog>
        <DialogTrigger render={<Button />}>Open</DialogTrigger>
        <DialogContent {...(size !== undefined ? { size } : {})}>
          <DialogTitle>Create a database</DialogTitle>
          <DialogFooter>
            <Button>Save</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>,
    );
    await user.click(screen.getByRole("button", { name: "Open" }));
    const dialog = await screen.findByRole("dialog", { name: "Create a database" });
    expect(dialog).toHaveAttribute("data-size", expected);
    expect(dialog.className).toContain(width);
    // Content-fit height, capped; only the content between title and footer scrolls.
    expect(dialog.className).toContain("max-h-[min(85dvh,720px)]");
    expect(screen.getByText("Create a database").className).toContain("sticky");
    expect(screen.getByRole("button", { name: "Save" }).parentElement?.className).toContain(
      "sticky",
    );
  });

  // Task: TASK-0302 AC-03
  it("returns focus to the trigger after Escape", async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <Dialog>
        <DialogTrigger render={<Button />}>Open</DialogTrigger>
        <DialogContent size="sm">
          <DialogTitle>Rename</DialogTitle>
          <input aria-label="Name" />
        </DialogContent>
      </Dialog>,
    );
    const trigger = screen.getByRole("button", { name: "Open" });
    await user.click(trigger);
    await screen.findByRole("dialog", { name: "Rename" });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(trigger).toHaveFocus();
  });

  // Task: TASK-0302 AC-01
  it("makes a confirmation small by default", async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <AlertDialog>
        <AlertDialogTrigger render={<Button />}>Delete</AlertDialogTrigger>
        <AlertDialogContent>
          <AlertDialogTitle>Delete Lobby?</AlertDialogTitle>
        </AlertDialogContent>
      </AlertDialog>,
    );
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Delete Lobby?" });
    expect(dialog).toHaveAttribute("data-size", "sm");
  });
});

describe("SideSheet", () => {
  // Task: TASK-0302 AC-03
  it("traps focus, closes with Escape and with its close button, and returns focus", async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <SideSheet>
        <SideSheetTrigger render={<Button />}>Show details</SideSheetTrigger>
        <SideSheetContent size="lg">
          <SideSheetHeader>
            <SideSheetTitle>Entry details</SideSheetTitle>
          </SideSheetHeader>
          <SideSheetBody>
            <input aria-label="Filter" />
          </SideSheetBody>
        </SideSheetContent>
      </SideSheet>,
    );
    const trigger = screen.getByRole("button", { name: "Show details" });
    await user.click(trigger);
    const sheet = await screen.findByRole("dialog", { name: "Entry details" });
    expect(sheet).toHaveAttribute("data-size", "lg");
    // Base UI moves the initial focus in a requestAnimationFrame
    // (FloatingFocusManager -> enqueueFocus), so the dialog can be in the DOM
    // a frame before focus is inside it; under load that frame is late
    // (TASK-0309: the 1-in-27 flake). Wait for it instead of asserting at once.
    await waitFor(() => expect(sheet.contains(document.activeElement)).toBe(true));
    // Tabbing stays inside the sheet: Base UI's focus guards hand focus back,
    // possibly a tick later, so wait for it to settle.
    for (let i = 0; i < 4; i++) {
      await user.tab();
      await waitFor(() => expect(sheet.contains(document.activeElement)).toBe(true));
    }
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(trigger).toHaveFocus();

    await user.click(trigger);
    await screen.findByRole("dialog", { name: "Entry details" });
    await user.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(trigger).toHaveFocus();
  });
});

describe("PageHeader (density rule 2)", () => {
  // Task: TASK-0302 AC-02
  it("puts title, meta and actions in one header and long help behind an info button", async () => {
    const user = userEvent.setup();
    renderWithProviders(
      <PageHeader
        title="Backups"
        meta="12 of 20"
        description="Backups of Lobby."
        info="Backups run on the node and are copied to the backup target."
        infoLabel="About backups"
        action={<Button>Create backup</Button>}
      />,
    );
    expect(screen.getByRole("heading", { level: 1, name: "Backups" })).toBeInTheDocument();
    expect(screen.getByText("12 of 20")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create backup" })).toBeInTheDocument();
    expect(screen.queryByText(/copied to the backup target/)).toBeNull();
    await user.click(screen.getByRole("button", { name: "About backups" }));
    expect(await screen.findByText(/copied to the backup target/)).toBeVisible();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByText(/copied to the backup target/)).toBeNull());
    expect(screen.getByRole("button", { name: "About backups" })).toHaveFocus();
  });

  // Task: TASK-0302 AC-02
  it("names the info button in German", () => {
    renderWithProviders(<PageHeader title="Knoten" info="Hilfe" />, { locale: "de" });
    expect(screen.getByRole("button", { name: "Weitere Informationen" })).toBeInTheDocument();
  });
});

describe("Table density (density rule 4)", () => {
  // Task: TASK-0302 AC-01
  it("uses 40 px rows, 44 px on a coarse pointer, and an opt-in sticky header", () => {
    renderWithProviders(
      <Table>
        <TableHeader sticky>
          <TableRow>
            <TableHead>Name</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          <TableRow>
            <TableCell>Lobby</TableCell>
          </TableRow>
        </TableBody>
      </Table>,
    );
    const cell = screen.getByRole("cell", { name: "Lobby" });
    // The padding is in styles.css, where a page's own padding wins over it.
    expect(cell).toHaveAttribute("data-slot", "table-cell");
    expect(cell.className).not.toMatch(/\bpy-/);
    const css = readFileSync(join(import.meta.dirname, "../../styles.css"), "utf8");
    expect(css.replaceAll(/\s+/g, " ")).toContain(
      '@layer components { [data-slot="table-cell"] { padding-block: 0.625rem; @media (pointer: coarse) { padding-block: 0.75rem; } } }',
    );
    const head = screen.getByRole("columnheader", { name: "Name" });
    expect(head.closest("thead")).toHaveAttribute("data-sticky");
  });
});

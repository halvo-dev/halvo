// Escape in the shared search clears what it shows and what it applied.
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { SearchField } from "@/components/ui/search-field";
import { renderWithProviders } from "@/test/render";

function Search({ onSearch, start = "" }: { onSearch: (text: string) => void; start?: string }) {
  const [value, setValue] = useState(start);
  return (
    <SearchField
      label="Search servers"
      value={value}
      onSearch={(text) => {
        onSearch(text);
        setValue(text);
        return undefined;
      }}
    />
  );
}

describe("SearchField", () => {
  it("clears the text and the applied search with Escape", async () => {
    const user = userEvent.setup();
    const onSearch = vi.fn();
    renderWithProviders(<Search onSearch={onSearch} start="lobby" />);
    const field = screen.getByRole("searchbox", { name: "Search servers" });
    await user.click(field);
    await user.keyboard("{Escape}");
    expect(field).toHaveValue("");
    expect(field).toHaveFocus();
    expect(onSearch.mock.calls).toEqual([[""]]);
  });

  it("only drops a draft that was never applied", async () => {
    const user = userEvent.setup();
    const onSearch = vi.fn();
    renderWithProviders(<Search onSearch={onSearch} />);
    const field = screen.getByRole("searchbox", { name: "Search servers" });
    await user.type(field, "lob");
    await user.keyboard("{Escape}");
    expect(field).toHaveValue("");
    expect(onSearch).not.toHaveBeenCalled();
  });
});

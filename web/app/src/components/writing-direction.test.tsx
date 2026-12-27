// Task: TASK-0602 AC-02
import { useDirection } from "@base-ui/react/direction-provider";
import { I18nProvider } from "@lingui/react";
import { act, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { WritingDirection } from "@/components/writing-direction";
import { activateLocale, i18n } from "@/lib/i18n";

afterEach(() => act(() => activateLocale("en")));

function Shown() {
  return <output>{useDirection()}</output>;
}

it("follows a language switch at once", async () => {
  await activateLocale("en");
  render(
    <I18nProvider i18n={i18n}>
      <WritingDirection>
        <Shown />
      </WritingDirection>
    </I18nProvider>,
  );
  expect(screen.getByRole("status")).toHaveTextContent("ltr");
  await act(() => activateLocale("ar"));
  expect(screen.getByRole("status")).toHaveTextContent("rtl");
  await act(() => activateLocale("en"));
  expect(screen.getByRole("status")).toHaveTextContent("ltr");
});

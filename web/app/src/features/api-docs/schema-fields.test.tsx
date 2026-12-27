// TASK-0591 (AC-02): what the page says about a field beyond its type.
import { i18n } from "@lingui/core";
import { I18nProvider } from "@lingui/react";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it } from "vitest";
import { SchemaFields } from "@/features/api-docs/schema-fields";
import type { ApiDocument, Schema } from "@/features/api-docs/spec";
import { activateLocale } from "@/lib/i18n";

const own: ApiDocument = {
  openapi: "3.1.0",
  paths: {},
  components: {
    parameters: {},
    schemas: {
      Color: { type: "string", enum: ["red", "blue"], description: "A color." },
      Patch: { type: "object", properties: { keep: { type: "boolean" } } },
    },
  },
};

beforeEach(() => activateLocale("en"));

function show(properties: Record<string, Schema>) {
  render(
    <I18nProvider i18n={i18n}>
      <SchemaFields document={own} schema={{ type: "object", properties }} direction="request" />
    </I18nProvider>,
  );
  return (name: string) => document.querySelector(`[data-field="${name}"]`);
}

// Task: TASK-0591 AC-02
it("shows the format and the pattern of a value", () => {
  const field = show({
    at: { type: "string", format: "date-time" },
    name: { type: "string", pattern: "^[a-z]+$", maxLength: 8 },
  });
  expect(field("at")).toHaveTextContent("Format: date-time");
  expect(field("name")).toHaveTextContent("At most 8 characters");
  expect(field("name")).toHaveTextContent("Pattern: ^[a-z]+$");
});

// Task: TASK-0591 AC-02
it("shows what the entries of a list are", () => {
  const field = show({
    colors: { type: "array", maxItems: 3, items: { $ref: "#/components/schemas/Color" } },
    patches: { type: "array", items: { $ref: "#/components/schemas/Patch" } },
  });
  expect(field("colors")).toHaveTextContent(
    /At most 3 entries.*Each entry: string.*A color\..*One of red, blue/,
  );
  // Objects have the disclosure of their fields instead.
  expect(field("patches")).not.toHaveTextContent("Each entry");
  expect(field("patches")).toHaveTextContent("Fields of patches");
});

// Task: TASK-0591 AC-02
it("shows what the values of a map are", async () => {
  const field = show({
    labels: { type: "object", additionalProperties: { type: "string", maxLength: 5 } },
    headers: {
      type: "object",
      additionalProperties: { $ref: "#/components/schemas/Patch" },
    },
    open: { type: "object", additionalProperties: true },
  });
  expect(field("labels")).toHaveTextContent(/Each value: string.*At most 5 characters/);
  expect(field("open")).not.toHaveTextContent("Each value");
  expect(field("keep")).toBeNull();
  await userEvent.click(screen.getByText("Fields of each value"));
  expect(field("headers")).toContainElement(field("keep") as HTMLElement);
});

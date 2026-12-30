import { I18nProvider } from "@lingui/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactElement } from "react";
import { activateLocale, i18n, type Locale } from "@/lib/i18n";
import { keepFailures } from "@/lib/query-client";

/** Renders with the providers the app uses, in the given locale. */
export function renderWithProviders(
  ui: ReactElement,
  { locale = "en" }: { locale?: Locale } = {},
): RenderResult {
  activateLocale(locale);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  keepFailures(queryClient);
  return render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>
    </I18nProvider>,
  );
}

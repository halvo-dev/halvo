// The searchable IANA time zone field of `/account/preferences` (SPEC-0009
// D25): a Base UI combobox over `Intl.supportedValuesOf("timeZone")`, so only
// listed zones can be chosen. The panel validates the zone again
// (`time.LoadLocation`); a zone the browser does not know but the account
// already has stays selectable.
import { Combobox } from "@base-ui/react/combobox";
import { Trans, useLingui } from "@lingui/react/macro";
import { CheckIcon, ChevronDownIcon } from "lucide-react";
import { useMemo } from "react";
import { usePortalContainer } from "@/components/layout/portal-container";
import { browserTimeZone, timeZones } from "@/features/schedules/schedule-model";

/**
 * German names of IANA regions and of zone cities whose German name differs
 * from the English one beyond accents ("Wien" for Vienna); Intl has no API
 * for exemplar cities. Accent-only differences (Zürich, São Paulo) match
 * through the diacritic folding of `fold`.
 */
const GERMAN_NAMES: Record<string, string> = {
  Africa: "Afrika",
  America: "Amerika",
  Antarctica: "Antarktis",
  Arctic: "Arktis",
  Asia: "Asien",
  Atlantic: "Atlantik",
  Australia: "Australien",
  Europe: "Europa",
  Indian: "Indischer Ozean",
  Pacific: "Pazifik",
  Algiers: "Algier",
  Athens: "Athen",
  Baghdad: "Bagdad",
  Belgrade: "Belgrad",
  Brussels: "Brüssel",
  Bucharest: "Bukarest",
  Cairo: "Kairo",
  Chisinau: "Kischinau",
  Copenhagen: "Kopenhagen",
  Damascus: "Damaskus",
  Havana: "Havanna",
  Kyiv: "Kiew",
  Kiev: "Kiew",
  Lisbon: "Lissabon",
  Luxembourg: "Luxemburg",
  Mexico_City: "Mexiko-Stadt",
  Moscow: "Moskau",
  Nicosia: "Nikosia",
  Prague: "Prag",
  Riyadh: "Riad",
  Rome: "Rom",
  Singapore: "Singapur",
  Tashkent: "Taschkent",
  Tbilisi: "Tiflis",
  Tehran: "Teheran",
  Tokyo: "Tokio",
  Vienna: "Wien",
  Vilnius: "Wilna",
  Warsaw: "Warschau",
  Yerevan: "Eriwan",
};

/** Lowercase, accents and "ß" folded, "/" and "_" as spaces: "Zürich" → "zurich". */
export function fold(text: string): string {
  return text
    .normalize("NFD")
    .replace(/\p{M}/gu, "")
    .replaceAll("ß", "ss")
    .toLowerCase()
    .replaceAll(/[_/]+/g, " ")
    .replaceAll(/\s+/g, " ")
    .trim();
}

/** The zone's name in a time zone style of `locale`, or "" when the browser cannot tell. */
function zoneName(
  zone: string,
  locale: string,
  style: "shortOffset" | "shortGeneric" | "longGeneric",
): string {
  try {
    const part = new Intl.DateTimeFormat(locale, { timeZone: zone, timeZoneName: style })
      .formatToParts(new Date())
      .find((p) => p.type === "timeZoneName");
    return part?.value ?? "";
  } catch {
    return "";
  }
}

/**
 * Everything a search can match for `zone`, folded: the IANA name, the German
 * names of its parts, the UTC offset and the generic names in the UI language
 * and in English ("Mitteleuropäische Zeit", "Austria Time", "Moskau (Ortszeit)").
 */
export function zoneSearchText(zone: string, locale: string): string {
  const german = zone
    .split("/")
    .map((part) => GERMAN_NAMES[part])
    .filter((name): name is string => name !== undefined);
  const names = [
    zone,
    ...german,
    zoneName(zone, locale, "shortOffset"),
    zoneName(zone, locale, "longGeneric"),
    zoneName(zone, locale, "shortGeneric"),
    ...(locale === "en" ? [] : [zoneName(zone, "en", "shortGeneric")]),
  ];
  return fold(names.join(" "));
}

/** Whether a folded search text contains the query (also folded). */
export function matchesZone(searchText: string, query: string): boolean {
  const wanted = fold(query);
  return wanted === "" || searchText.includes(wanted);
}

/** The selectable zones: the browser's list plus the account's and the device's own zone. */
export function zoneList(current: string, device: string): string[] {
  const set = new Set(timeZones(current));
  if (device !== "") set.add(device);
  return [...set].sort((a, b) => a.localeCompare(b, "en"));
}

export function TimezoneCombobox({
  id,
  value,
  onChange,
  onClear,
  invalid,
  describedBy,
}: {
  id: string;
  value: string;
  onChange: (zone: string) => void;
  /** The text was removed. Without it the chosen zone stays. */
  onClear?: () => void;
  invalid: boolean;
  describedBy: string | undefined;
}) {
  const { t, i18n } = useLingui();
  const container = usePortalContainer();
  // The list is fixed for the page; the account's and the device's zone are always in it.
  // biome-ignore lint/correctness/useExhaustiveDependencies: computed once per mount on purpose.
  const zones = useMemo(() => zoneList(value, browserTimeZone()), []);
  const offsets = useMemo(
    () => new Map(zones.map((zone) => [zone, zoneName(zone, i18n.locale, "shortOffset")])),
    [zones, i18n.locale],
  );
  const searchTexts = useMemo(
    () => new Map(zones.map((zone) => [zone, zoneSearchText(zone, i18n.locale)])),
    [zones, i18n.locale],
  );

  return (
    <Combobox.Root
      items={zones}
      value={value === "" ? null : value}
      onValueChange={(next) => {
        if (typeof next === "string") onChange(next);
        else onClear?.();
      }}
      filter={(zone: string, query: string) =>
        matchesZone(searchTexts.get(zone) ?? fold(zone), query)
      }
      autoHighlight
    >
      <Combobox.InputGroup className="relative flex h-10 w-full max-w-sm min-w-0 items-center rounded-md border border-input bg-card focus-within:border-ring has-aria-invalid:border-destructive dark:bg-subtle">
        <Combobox.Input
          id={id}
          autoComplete="off"
          spellCheck={false}
          translate="no"
          placeholder={t`Search, for example Vienna`}
          aria-invalid={invalid}
          aria-describedby={describedBy}
          className="h-full w-full min-w-0 rounded-md bg-transparent ps-2.5 pe-10 text-base outline-offset-0 aria-invalid:outline-destructive placeholder:text-muted-foreground md:text-sm"
        />
        <Combobox.Trigger
          aria-label={t`Show all time zones`}
          className="absolute end-0 flex h-full w-10 items-center justify-center rounded-e-md text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring focus-visible:outline-solid"
        >
          <ChevronDownIcon aria-hidden="true" className="size-4" />
        </Combobox.Trigger>
      </Combobox.InputGroup>
      <Combobox.Portal container={container}>
        <Combobox.Positioner className="z-50 outline-none" sideOffset={4}>
          <Combobox.Popup className="w-(--anchor-width) max-w-(--available-width) min-w-0 rounded-lg border bg-popover text-popover-foreground shadow-md">
            <Combobox.Empty className="text-sm empty:sr-only">
              <p className="px-3 py-3 break-words text-muted-foreground">
                <Trans>
                  No time zone matches. Try another city, a region or an offset such as GMT+1.
                </Trans>
              </p>
            </Combobox.Empty>
            <Combobox.List className="max-h-[min(20rem,var(--available-height))] overflow-y-auto overscroll-contain py-1 outline-none data-empty:p-0">
              {(zone: string) => (
                <Combobox.Item
                  key={zone}
                  value={zone}
                  className="grid min-h-10 cursor-default grid-cols-[1rem_minmax(0,1fr)_auto] items-center gap-2 px-2.5 py-2 text-sm outline-none select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                >
                  <Combobox.ItemIndicator className="col-start-1">
                    <CheckIcon aria-hidden="true" className="size-4" />
                  </Combobox.ItemIndicator>
                  <span className="col-start-2 min-w-0 break-words" translate="no">
                    {zone}
                  </span>
                  <span className="col-start-3 text-xs text-muted-foreground tabular-nums">
                    {offsets.get(zone)}
                  </span>
                </Combobox.Item>
              )}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  );
}

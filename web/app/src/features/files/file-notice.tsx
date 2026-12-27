// The result of the last action above the file list: a line, or what did not
// work with the files concerned (TASK-0588 AC-03: none of them is left out).
import { Plural, useLingui } from "@lingui/react/macro";
import { CircleAlertIcon } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";

export interface NoticeNames {
  text: string;
  /** Says what the names are, when the text does not lead over to them. */
  title?: string;
  /** Files the text is about, already readable (`visibleName`). */
  names: string[];
  /** More names exist than are listed. */
  more?: boolean;
}

export type Notice =
  | { kind: "success"; text: string }
  | { kind: "error"; text: string; details: (string | NoticeNames)[] };

/** At most this many names are drawn per detail; the rest is a count. */
export const MAX_NOTICE_NAMES = 200;

const scrollClass =
  "max-h-48 overflow-y-auto rounded-sm outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring";

function NameList({ detail }: { detail: NoticeNames }) {
  const { t } = useLingui();
  const shown = detail.names.slice(0, MAX_NOTICE_NAMES);
  const hidden = detail.names.length - shown.length;
  return (
    <>
      <div className="break-words">{detail.text}</div>
      {shown.length > 0 && detail.title !== undefined && (
        <div className="mt-1 font-medium">{detail.title}</div>
      )}
      {shown.length > 0 && (
        <section
          aria-label={detail.title ?? t`Files concerned`}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a scrollable block must be reachable by keyboard (WCAG 2.1.1).
          tabIndex={0}
          className={scrollClass}
        >
          <ul className="flex list-disc flex-col gap-0.5 ps-5">
            {shown.map((name) => (
              <li key={name} className="break-all">
                {name}
              </li>
            ))}
          </ul>
        </section>
      )}
      {hidden > 0 ? (
        <div>
          <Plural value={hidden} one="and # more" other="and # more" />
        </div>
      ) : (
        detail.more === true && <div>{t`There may be more.`}</div>
      )}
    </>
  );
}

export function FileNotice({ notice }: { notice: Notice }) {
  if (notice.kind === "success") {
    return (
      <p role="status" className="text-sm">
        {notice.text}
      </p>
    );
  }
  return (
    <Alert variant="destructive">
      <CircleAlertIcon aria-hidden="true" />
      <AlertTitle>{notice.text}</AlertTitle>
      <AlertDescription>
        <ul className="flex list-disc flex-col gap-1 ps-5">
          {notice.details.map((detail) =>
            typeof detail === "string" ? (
              <li key={detail} className="break-words">
                {detail}
              </li>
            ) : (
              <li key={detail.text}>
                <NameList detail={detail} />
              </li>
            ),
          )}
        </ul>
      </AlertDescription>
    </Alert>
  );
}

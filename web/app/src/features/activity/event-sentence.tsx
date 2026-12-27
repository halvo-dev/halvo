// One activity event as a sentence of React nodes ("**admin** started
// **Lobby**"), shared by the timeline and the short lists (recent-events.tsx).
// The wording itself is in activity-sentences.ts; recorded values are rendered
// as text nodes, never as markup (T-B07).

import type { I18n } from "@lingui/core";
import { msg, plural } from "@lingui/core/macro";
import type { ReactNode } from "react";
import { Avatar } from "@/components/avatar";
import {
  type AnyActivityEvent,
  activityLabel,
  actorLabel,
  OWNER_MARKER,
  ownerLabel,
  subjectTypeLabel,
} from "@/features/activity/activity-model";
import { activityDetail, activitySentence } from "@/features/activity/activity-sentences";
import { mainSubject } from "@/features/activity/activity-timeline-model";

// Sentinels for the React parts of a translated sentence.
const ACTOR = "⁣actor⁣";
const OBJECT = "⁣object⁣";

const FILE_EVENTS =
  /^server:(file\.(chmod|compress|create-directory|decompress|delete|download|rename|write)|sftp\.)/u;

function Name({ children }: { children: ReactNode }) {
  return (
    <strong className="font-semibold break-words hyphens-manual text-foreground">{children}</strong>
  );
}

/** The object of a sentence: "backup **Wochenend-Sicherung**", "**Lobby**", "**23 files**". */
function objectParts(i18n: I18n, event: AnyActivityEvent): { node: ReactNode; text: string } {
  const properties = event.properties as Record<string, unknown>;
  if (FILE_EVENTS.test(event.event)) {
    const count = typeof properties.file_count === "number" ? properties.file_count : undefined;
    const paths = Array.isArray(properties.paths) ? properties.paths : [];
    const first = typeof paths[0] === "string" ? paths[0] : undefined;
    const text =
      count === 1 && first !== undefined
        ? first
        : count !== undefined
          ? i18n._(msg`${plural(count, { one: "# file", other: "# files" })}`)
          : i18n._(msg`files`);
    return { node: <Name>{text}</Name>, text };
  }
  const subject = mainSubject(event);
  if (subject === undefined) {
    const text = i18n._(msg`an object`);
    return { node: text, text };
  }
  if (subject.type === "user" && subject.id === OWNER_MARKER) {
    const text = ownerLabel(i18n, subject.name);
    return { node: <Name>{text}</Name>, text };
  }
  if (subject.type === "server" || subject.type === "user") {
    const text = subject.name ?? subjectTypeLabel(i18n, subject.type);
    return { node: subject.name !== null ? <Name>{text}</Name> : text, text };
  }
  const type = subjectTypeLabel(i18n, subject.type);
  if (subject.name === null) return { node: type, text: type };
  return {
    node: (
      <>
        {type} <Name>{subject.name}</Name>
      </>
    ),
    text: `${type} ${subject.name}`,
  };
}

export interface EventSentence {
  node: ReactNode;
  text: string;
  /** The subject the sentence names, if any; a short list adds the others itself. */
  named: AnyActivityEvent["subjects"][number] | undefined;
}

export function eventSentence(i18n: I18n, event: AnyActivityEvent): EventSentence {
  const properties = event.properties as Record<string, unknown>;
  const actor = actorLabel(i18n, event.actor, event.event);
  const object = objectParts(i18n, event);
  const detail = activityDetail(event.event, properties) ?? "";
  const descriptor = activitySentence(event.event, properties);
  const translated =
    descriptor !== undefined
      ? i18n._({ ...descriptor, values: { actor: ACTOR, object: OBJECT, detail } })
      : // An event this build has no sentence for: the actor and the catalog description.
        `${ACTOR}: ${activityLabel(event.event, i18n.locale)}`;
  const parts = translated.split(/(⁣(?:actor|object)⁣)/u).filter((part) => part !== "");
  const node = parts.map((part, index) => {
    // The parts never reorder between renders, so the index is a stable key.
    const key = `${index}-${part}`;
    if (part === ACTOR) {
      const picture = event.actor.avatar_url;
      // A dense log: a picture tells people apart, repeated initials would not.
      if (typeof picture !== "string") return <Name key={key}>{actor}</Name>;
      return (
        // The picture stands in the padding of the name, so that a long address
        // cannot leave it alone on a line.
        <span key={key} className="relative ps-6.5">
          <Avatar size="xs" name={actor} src={picture} className="absolute -top-px start-0" />
          <Name>{actor}</Name>
        </span>
      );
    }
    if (part === OBJECT) return <span key={key}>{object.node}</span>;
    return <span key={key}>{part}</span>;
  });
  const text = translated.replaceAll(ACTOR, actor).replaceAll(OBJECT, object.text);
  const named =
    translated.includes(OBJECT) && !FILE_EVENTS.test(event.event) ? mainSubject(event) : undefined;
  return { node, text, named };
}

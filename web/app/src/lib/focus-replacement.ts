// Where the focus goes when "Try again" succeeds and its message goes away
// with the button (TASK-0760). A module of its own without imports: the error
// page of a route brings `RetryButton` into the first load of every page, which
// must stay small, and `lib/action-focus.ts` is not needed there.

/** How long the focus waits for the content, while the next part of it still loads. */
const REPLACEMENT_WAIT_MS = 5000;

const HEADING = "h1, h2, h3, h4, h5, h6, [role=heading]";
const TABLE = "table, [role=table], [role=grid]";
const FIELD = "input, select, textarea";
/** Says something about the content, for example "Loading…" or "3 entries". */
const MESSAGE = "[role=status], [aria-live]";
const BUSY = '[aria-busy="true"]';
const DIALOG = "[role=dialog], [role=alertdialog]";

/** The first `selector` in `element` that is shown and not a placeholder. */
function firstShown(element: HTMLElement, selector: string): HTMLElement | undefined {
  return [element, ...element.querySelectorAll<HTMLElement>(selector)].find(
    (found) => found.matches(selector) && found.closest(`${BUSY}, [hidden]`) === null,
  );
}

const headingIn = (element: HTMLElement) => firstShown(element, HEADING);

/** A place in the document that lost `child`: what is new in `parent` replaced it. */
interface LostPlace {
  parent: HTMLElement;
  child: HTMLElement;
  /** The other children, nearest first. */
  before: HTMLElement[];
  after: HTMLElement[];
}

function placesOf(lost: HTMLElement): LostPlace[] {
  const places: LostPlace[] = [];
  for (let child = lost; child.parentElement !== null; child = child.parentElement) {
    const children = [...child.parentElement.children].filter((el) => el instanceof HTMLElement);
    const index = children.indexOf(child);
    places.push({
      parent: child.parentElement,
      child,
      before: children.slice(0, index).reverse(),
      after: children.slice(index + 1),
    });
  }
  return places;
}

/** What to focus now; nothing while the content still loads, unless this is the `last` look. */
function replacementIn(place: LostPlace, last: boolean): HTMLElement | undefined {
  const known = new Set([...place.before, ...place.after]);
  const fresh = [...place.parent.children]
    .filter((element) => element instanceof HTMLElement)
    .filter((element) => !known.has(element) && !element.matches("title, style, script"));
  if (fresh.length > 0) {
    // A table often has no heading; the next one may belong to a box beside it.
    for (const region of fresh) {
      const found = firstShown(region, `${HEADING}, ${TABLE}`);
      if (found !== undefined) return found.matches(HEADING) ? found : region;
    }
    const region = fresh.find((element) => !element.matches(MESSAGE));
    if (region === undefined) return last ? fresh[0] : undefined;
    const loading = region.matches(BUSY) || region.querySelector(BUSY) !== null;
    return loading && !last ? undefined : region;
  }
  // The message only stood beside its content: a field above it, else what follows.
  const field = place.before
    .map((element) => (element.matches(FIELD) ? element : element.querySelector(FIELD)))
    .find((element) => element instanceof HTMLElement);
  if (field !== undefined)
    return field.isConnected && !field.matches(":disabled") ? field : undefined;
  const next = place.after[0];
  if (next !== undefined) return headingIn(next) ?? next;
  for (let around: HTMLElement | null = place.parent; around; around = around.parentElement) {
    const heading = headingIn(around);
    if (heading !== undefined) return heading;
    if (around.matches(DIALOG)) return around;
  }
  return undefined;
}

/** Focuses text or a region; the page stays where it is unless that is out of view. */
function focusContent(target: HTMLElement): void {
  if (target.tabIndex < 0 && !target.hasAttribute("tabindex")) {
    target.setAttribute("tabindex", "-1");
  }
  target.focus({ preventScroll: true });
  const { top } = target.getBoundingClientRect();
  // The sticky header covers what is above the scroll padding of the page.
  const { scrollPaddingTop } = getComputedStyle(document.documentElement);
  const covered = Number.parseFloat(scrollPaddingTop) || 0;
  // jsdom has no scrollIntoView.
  if (top < covered || top >= window.innerHeight) target.scrollIntoView?.({ block: "start" });
}

/**
 * TASK-0760: for a message that goes away together with its focused button,
 * because what it said is missing has arrived. Call it while `lost` (the
 * button, or anything in the message) is still in the document, e.g. in the
 * cleanup of a layout effect. Two frames later the first heading of what took
 * the message's place has the focus, or that region itself; a message that
 * only stood beside its content hands the focus to the field above it or to
 * what follows. While that still loads, the focus waits
 * (`REPLACEMENT_WAIT_MS`), and it follows if another part replaces its target.
 * A focus the user moved elsewhere is never taken.
 */
export function focusReplacement(lost: HTMLElement): void {
  const places = placesOf(lost);
  let start: number | undefined;
  let target: HTMLElement | undefined;
  const step = (now: number) => {
    start ??= now;
    const last = now - start >= REPLACEMENT_WAIT_MS;
    const active = document.activeElement;
    if (target?.isConnected === true) {
      if (active !== target) return; // The user moved on.
    } else {
      const place = places.find(({ parent, child }) => parent.isConnected && !child.isConnected);
      // Below the body only a dialog or the whole app goes away: nothing replaced it.
      if (place === undefined || place.parent === document.body) return;
      // The page, or a dialog around the message, is where a lost focus falls.
      if (active !== null && !active.contains(place.parent)) return;
      target = replacementIn(place, last);
      if (target !== undefined) focusContent(target);
    }
    if (!last) requestAnimationFrame(step);
  };
  // A dialog takes a focus lost inside it back to itself, again in the next frame.
  requestAnimationFrame(() => requestAnimationFrame(step));
}

// The text editor of the file manager (SPEC-0003 § 7.6, D39): CodeMirror 6 in an
// open ShadowRoot. Mounted there, style-mod uses `adoptedStyleSheets` instead of
// inserting <style> elements, so the panel CSP (`style-src 'self'`, no nonce, no
// 'unsafe-inline') stays unchanged. Colors come from the app's CSS custom
// properties, which inherit into the shadow root.
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { json } from "@codemirror/lang-json";
import { yaml } from "@codemirror/lang-yaml";
import {
  bracketMatching,
  defaultHighlightStyle,
  HighlightStyle,
  indentOnInput,
  StreamLanguage,
  syntaxHighlighting,
} from "@codemirror/language";
import { javascript } from "@codemirror/legacy-modes/mode/javascript";
import { lua } from "@codemirror/legacy-modes/mode/lua";
import { properties } from "@codemirror/legacy-modes/mode/properties";
import { shell } from "@codemirror/legacy-modes/mode/shell";
import { toml } from "@codemirror/legacy-modes/mode/toml";
import { html, xml } from "@codemirror/legacy-modes/mode/xml";
import { highlightSelectionMatches, search, searchKeymap } from "@codemirror/search";
import { Compartment, EditorState, type Extension } from "@codemirror/state";
import {
  drawSelection,
  EditorView,
  highlightActiveLine,
  highlightActiveLineGutter,
  keymap,
  lineNumbers,
} from "@codemirror/view";
import { type KeyboardEvent, type RefObject, useEffect, useRef } from "react";
import { detectLanguage, type LanguageId } from "@/features/files/languages";

/** What the editor page needs from either editor. */
export interface EditorHandle {
  getValue(): string;
  focus(): void;
}

export interface CodeEditorProps {
  initialValue: string;
  /** The file name, as the `aria-label` of the content element (no `aria-labelledby` across the shadow boundary). */
  label: string;
  fileName: string;
  /** The language the person picked; undefined: the one the file name stands for. */
  language?: LanguageId | undefined;
  readOnly: boolean;
  /** Tab inserts indentation only while this is on; `Esc` then `Tab` always leaves. */
  tabIndents: boolean;
  onChange: () => void;
  onSave: () => void;
  handleRef: RefObject<EditorHandle | null>;
  /**
   * Extra description of the content element. IDREFs do not cross the shadow
   * boundary, so CodeMirror gets it as `aria-description` text and the textarea
   * fallback as `aria-describedby` (the IDs in `describedBy`).
   */
  description?: string | undefined;
  describedBy?: string | undefined;
}

function contentAttributes(label: string, description: string | undefined) {
  return EditorView.contentAttributes.of({
    "aria-label": label,
    ...(description !== undefined && description !== "" ? { "aria-description": description } : {}),
  });
}

/** The CodeMirror mode of a language; plain text has none. */
export function languageExtension(language: LanguageId): Extension {
  switch (language) {
    case "json":
      return json();
    case "yaml":
      return yaml();
    // The properties mode also reads `[section]` lines and `;` comments.
    case "ini":
    case "properties":
      return StreamLanguage.define(properties);
    case "toml":
      return StreamLanguage.define(toml);
    case "shell":
      return StreamLanguage.define(shell);
    case "lua":
      return StreamLanguage.define(lua);
    case "javascript":
      return StreamLanguage.define(javascript);
    case "xml":
      return StreamLanguage.define(xml);
    case "html":
      return StreamLanguage.define(html);
    case "plain":
      return [];
  }
}

/** The mode of a file by its name (§ 7.6); plain text otherwise. */
export function languageFor(fileName: string): Extension {
  return languageExtension(detectLanguage(fileName));
}

// The tag set of CodeMirror's default highlight style, with every color replaced
// by a contrast-safe token (styles.css, ≥ 4.5:1 in light and dark). Reading the
// tags from `defaultHighlightStyle.specs` avoids a direct @lezer/highlight import.
const SYNTAX_COLORS: Record<string, string> = {
  "#404740": "var(--syntax-comment)",
  "#708": "var(--syntax-keyword)",
  "#219": "var(--syntax-atom)",
  "#164": "var(--syntax-number)",
  "#a11": "var(--syntax-string)",
  "#e40": "var(--syntax-string)",
  "#00f": "var(--syntax-property)",
  "#30a": "var(--syntax-property)",
  "#085": "var(--syntax-atom)",
  "#167": "var(--syntax-atom)",
  "#256": "var(--syntax-property)",
  "#00c": "var(--syntax-property)",
  "#940": "var(--syntax-comment)",
  "#f00": "var(--destructive)",
};

export const highlight = HighlightStyle.define(
  defaultHighlightStyle.specs.map((spec) =>
    typeof spec.color === "string"
      ? { ...spec, color: SYNTAX_COLORS[spec.color] ?? "var(--syntax-property)" }
      : spec,
  ),
);

// Every color comes from a token that meets 4.5:1 on its surface in light and dark (styles.css).
const theme = EditorView.theme({
  "&": {
    color: "var(--foreground)",
    backgroundColor: "var(--background)",
    border: "1px solid var(--input)",
    borderRadius: "var(--radius)",
    // A page can set --code-editor-height (it inherits into the shadow root).
    height: "var(--code-editor-height, min(70svh, 42rem))",
    fontSize: "0.875rem",
  },
  "&.cm-focused": {
    outline: "var(--editor-focus-outline, 2px solid var(--ring))",
    outlineOffset: "2px",
  },
  ".cm-scroller": { fontFamily: "var(--font-mono, ui-monospace, monospace)", lineHeight: "1.5" },
  ".cm-content": { caretColor: "var(--foreground)", padding: "0.5rem 0" },
  ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--foreground)" },
  ".cm-gutters": {
    backgroundColor: "var(--muted)",
    color: "var(--muted-foreground)",
    borderRight: "1px solid var(--border)",
    borderTopLeftRadius: "var(--radius)",
    borderBottomLeftRadius: "var(--radius)",
  },
  ".cm-activeLineGutter": { backgroundColor: "var(--muted)", color: "var(--foreground)" },
  ".cm-activeLine": { backgroundColor: "color-mix(in oklch, var(--muted) 60%, transparent)" },
  "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, ::selection":
    {
      backgroundColor:
        "var(--editor-selection-background, color-mix(in oklch, var(--ring) 35%, transparent))",
    },
  ".cm-selectionMatch": {
    backgroundColor:
      "var(--editor-selection-match-background, color-mix(in oklch, var(--ring) 20%, transparent))",
  },
  "&.cm-focused .cm-matchingBracket": {
    backgroundColor:
      "var(--editor-bracket-match-background, color-mix(in oklch, var(--ring) 30%, transparent))",
    outline: "1px solid var(--ring)",
  },
  ".cm-panels": { backgroundColor: "var(--muted)", color: "var(--foreground)" },
  ".cm-panels.cm-panels-top": { borderBottom: "1px solid var(--border)" },
  ".cm-panel.cm-search": { padding: "0.5rem", fontSize: "0.875rem" },
  ".cm-panel.cm-search input, .cm-panel.cm-search button": {
    color: "var(--foreground)",
    backgroundColor: "var(--background)",
    border: "1px solid var(--input)",
    borderRadius: "calc(var(--radius) - 4px)",
    fontSize: "0.875rem",
  },
  ".cm-panel.cm-search label": { color: "var(--foreground)", fontSize: "0.875rem" },
  ".cm-panel.cm-search input:focus-visible, .cm-panel.cm-search button:focus-visible": {
    outline: "var(--editor-focus-outline, revert)",
    outlineOffset: "var(--editor-control-focus-offset, revert)",
  },
  ".cm-searchMatch": {
    backgroundColor:
      "var(--editor-search-match-background, color-mix(in oklch, var(--ring) 25%, transparent))",
  },
  ".cm-searchMatch.cm-searchMatch-selected": {
    backgroundColor:
      "var(--editor-search-selected-background, color-mix(in oklch, var(--ring) 45%, transparent))",
  },
});

/**
 * Text typed over a non-empty selection goes into a transaction instead of the
 * browser's own contenteditable editing. Chromium wraps such text in
 * `<span style="color: …">` when the selection starts in a highlighted token,
 * to keep its look; the panel CSP blocks the style attribute and reports a
 * `style-src-attr` violation (TASK-0038). CodeMirror would redraw the line
 * anyway, so the result is the same text, as one undoable typing step.
 */
export const typeOverSelection = EditorView.domEventHandlers({
  beforeinput(event, view) {
    if (event.inputType !== "insertText" || event.data === null || view.composing) return false;
    if (view.state.readOnly || view.state.selection.ranges.every((range) => range.empty)) {
      return false;
    }
    event.preventDefault();
    view.dispatch({
      ...view.state.replaceSelection(event.data),
      userEvent: "input.type",
      scrollIntoView: true,
    });
    return true;
  },
});

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

/** Moves focus to the next (or previous) focusable element of the page outside `host`. */
function leaveEditor(host: Element, shadow: ShadowRoot, backwards: boolean): void {
  const candidates = [...document.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (element) => !host.contains(element) && element.getClientRects().length > 0,
  );
  const after = (element: HTMLElement) =>
    (host.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
  const target = backwards
    ? candidates.filter((element) => !after(element)).at(-1)
    : candidates.find(after);
  if (target !== undefined) {
    target.focus();
    return;
  }
  // Nothing follows: leave to the document, like Tab from the last element does.
  const inner = shadow.activeElement;
  if (inner instanceof HTMLElement) inner.blur();
}

/**
 * `Esc` then `Tab` (within 2 s) always leaves the editor (§ 7.6). CodeMirror's
 * own tab focus mode hands that Tab to the browser, but Firefox then keeps the
 * focus inside the shadow root; so a capture listener on the shadow root, which
 * runs before CodeMirror, moves the focus itself. Returns the cleanup.
 */
function installEscapeThenTab(shadow: ShadowRoot, host: Element): () => void {
  let escapedAt = 0;
  const listener = (event: Event) => {
    if (!(event instanceof KeyboardEvent)) return;
    if (event.key === "Escape") {
      escapedAt = Date.now();
      return;
    }
    if (event.key === "Tab" && Date.now() - escapedAt < 2_000) {
      event.preventDefault();
      event.stopPropagation();
      escapedAt = 0;
      leaveEditor(host, shadow, event.shiftKey);
      return;
    }
    if (!["Shift", "Control", "Alt", "Meta"].includes(event.key)) escapedAt = 0;
  };
  shadow.addEventListener("keydown", listener, true);
  return () => shadow.removeEventListener("keydown", listener, true);
}

/** Whether this browser can mount CodeMirror in a shadow root with adopted stylesheets. */
export function supportsShadowEditor(): boolean {
  return (
    typeof ShadowRoot !== "undefined" &&
    "adoptedStyleSheets" in ShadowRoot.prototype &&
    typeof CSSStyleSheet !== "undefined" &&
    typeof CSSStyleSheet.prototype.replaceSync === "function"
  );
}

/** CodeMirror 6 in an open ShadowRoot (D39). */
export function CodeEditor(props: CodeEditorProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  const tabCompartment = useRef(new Compartment());
  // Label, read-only state and language change through compartments, so a locale
  // switch or a permission change never rebuilds the view (unsaved text and undo stay).
  const labelCompartment = useRef(new Compartment());
  const readOnlyCompartment = useRef(new Compartment());
  const languageCompartment = useRef(new Compartment());
  const callbacks = useRef({ onChange: props.onChange, onSave: props.onSave });
  callbacks.current = { onChange: props.onChange, onSave: props.onSave };
  const { initialValue, label, readOnly, handleRef, description } = props;
  const language = props.language ?? detectLanguage(props.fileName);
  // Read once when the view is built; later changes go through the compartments.
  const initial = useRef({ tabIndents: props.tabIndents, label, language, readOnly, description });

  useEffect(() => {
    const host = hostRef.current;
    if (host === null) return;
    const shadow = host.shadowRoot ?? host.attachShadow({ mode: "open" });
    const mount = document.createElement("div");
    shadow.replaceChildren(mount);
    const view = new EditorView({
      root: shadow,
      parent: mount,
      state: EditorState.create({
        doc: initialValue,
        extensions: [
          lineNumbers(),
          highlightActiveLineGutter(),
          highlightActiveLine(),
          history(),
          drawSelection(),
          typeOverSelection,
          indentOnInput(),
          bracketMatching(),
          highlightSelectionMatches(),
          search({ top: true }),
          syntaxHighlighting(highlight),
          languageCompartment.current.of(languageExtension(initial.current.language)),
          theme,
          readOnlyCompartment.current.of(EditorState.readOnly.of(initial.current.readOnly)),
          labelCompartment.current.of(
            contentAttributes(initial.current.label, initial.current.description),
          ),
          tabCompartment.current.of(initial.current.tabIndents ? keymap.of([indentWithTab]) : []),
          keymap.of([
            {
              key: "Mod-s",
              preventDefault: true,
              run: () => {
                callbacks.current.onSave();
                return true;
              },
            },
            ...defaultKeymap,
            ...historyKeymap,
            ...searchKeymap,
          ]),
          EditorView.updateListener.of((update) => {
            if (update.docChanged) callbacks.current.onChange();
          }),
        ],
      }),
    });
    viewRef.current = view;
    const removeEscapeThenTab = installEscapeThenTab(shadow, host);
    handleRef.current = {
      getValue: () => view.state.doc.toString(),
      focus: () => view.focus(),
    };
    return () => {
      removeEscapeThenTab();
      handleRef.current = null;
      viewRef.current = null;
      view.destroy();
      shadow.replaceChildren();
    };
  }, [initialValue, handleRef]);

  useEffect(() => {
    viewRef.current?.dispatch({
      effects: [
        labelCompartment.current.reconfigure(contentAttributes(label, description)),
        readOnlyCompartment.current.reconfigure(EditorState.readOnly.of(readOnly)),
      ],
    });
  }, [label, readOnly, description]);

  useEffect(() => {
    viewRef.current?.dispatch({
      effects: languageCompartment.current.reconfigure(languageExtension(language)),
    });
  }, [language]);

  useEffect(() => {
    viewRef.current?.dispatch({
      effects: tabCompartment.current.reconfigure(
        props.tabIndents ? keymap.of([indentWithTab]) : [],
      ),
    });
  }, [props.tabIndents]);

  return (
    <div
      ref={hostRef}
      data-testid="code-editor-host"
      // TASK-0443: editor shortcuts (Ctrl/⌘ K) stay with the editor.
      data-shortcuts="local"
      // TASK-0602: files read left-to-right in every language, and the styles
      // of the page end at the shadow root.
      dir="ltr"
      className="min-w-0"
    />
  );
}

/**
 * The textarea fallback of D39 for browsers without adopted stylesheets in
 * shadow roots: same contract (label, Tab toggle, `Esc`+`Tab`, save shortcut).
 */
export function TextareaEditor(props: CodeEditorProps) {
  const ref = useRef<HTMLTextAreaElement>(null);
  const escaped = useRef(false);
  const { handleRef } = props;
  useEffect(() => {
    handleRef.current = {
      getValue: () => ref.current?.value ?? "",
      focus: () => ref.current?.focus(),
    };
    return () => {
      handleRef.current = null;
    };
  }, [handleRef]);

  function onKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "s") {
      event.preventDefault();
      props.onSave();
      return;
    }
    if (event.key === "Escape") {
      escaped.current = true;
      return;
    }
    if (
      event.key === "Tab" &&
      props.tabIndents &&
      !escaped.current &&
      !event.shiftKey &&
      !props.readOnly
    ) {
      event.preventDefault();
      const area = event.currentTarget;
      area.setRangeText("\t", area.selectionStart, area.selectionEnd, "end");
      props.onChange();
    }
    escaped.current = false;
  }

  return (
    <textarea
      ref={ref}
      defaultValue={props.initialValue}
      aria-label={props.label}
      aria-describedby={props.describedBy}
      // TASK-0443: editor shortcuts (Ctrl/⌘ K) stay with the editor.
      data-shortcuts="local"
      readOnly={props.readOnly}
      spellCheck={false}
      onChange={props.onChange}
      onKeyDown={onKeyDown}
      className="h-[var(--code-editor-height,min(70svh,42rem))] w-full rounded-lg border border-input bg-background p-2 font-mono text-sm text-foreground"
    />
  );
}

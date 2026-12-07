import { undoDepth } from "@codemirror/commands";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { render } from "@testing-library/react";
import type { ComponentProps } from "react";
import { beforeAll, describe, expect, it, vi } from "vitest";
import { CodeEditor, type EditorHandle, typeOverSelection } from "@/features/files/code-editor";

beforeAll(() => {
  // jsdom has no layout; CodeMirror measures text ranges.
  const empty = { length: 0, item: () => null, [Symbol.iterator]: [][Symbol.iterator] };
  Range.prototype.getClientRects = () => empty as unknown as DOMRectList;
  Range.prototype.getBoundingClientRect = () => new DOMRect();
});

function viewOf(container: HTMLElement): EditorView {
  const root = container.querySelector('[data-testid="code-editor-host"]')?.shadowRoot;
  const element = root?.querySelector<HTMLElement>(".cm-editor");
  const view = element ? EditorView.findFromDOM(element) : null;
  if (view === null) throw new Error("no editor view");
  return view;
}

describe("CodeEditor (review finding 2)", () => {
  it("keeps the view, the unsaved text and undo when the label or read-only state changes", () => {
    const handleRef = { current: null as EditorHandle | null };
    const props: ComponentProps<typeof CodeEditor> = {
      initialValue: "a",
      label: "Content of x.txt",
      fileName: "x.txt",
      readOnly: false,
      tabIndents: false,
      onChange: vi.fn(),
      onSave: vi.fn(),
      handleRef,
    };
    const { container, rerender } = render(<CodeEditor {...props} />);
    const view = viewOf(container);
    view.dispatch({ changes: { from: 1, insert: "b" } });
    expect(undoDepth(view.state)).toBe(1);

    // A locale switch re-renders with a translated label.
    rerender(<CodeEditor {...props} label="Inhalt von x.txt" />);
    expect(viewOf(container)).toBe(view);
    expect(handleRef.current?.getValue()).toBe("ab");
    expect(undoDepth(view.state)).toBe(1);
    expect(view.contentDOM).toHaveAttribute("aria-label", "Inhalt von x.txt");

    rerender(<CodeEditor {...props} label="Inhalt von x.txt" readOnly />);
    expect(viewOf(container)).toBe(view);
    expect(view.state.readOnly).toBe(true);
    expect(handleRef.current?.getValue()).toBe("ab");
  });
});

describe("typeOverSelection (TASK-0038)", () => {
  function editor(doc: string, readOnly = false) {
    const parent = document.createElement("div");
    document.body.append(parent);
    const view = new EditorView({
      parent,
      state: EditorState.create({
        doc,
        extensions: [typeOverSelection, EditorState.readOnly.of(readOnly)],
      }),
    });
    return view;
  }
  const typed = (view: EditorView, data: string) => {
    const event = new InputEvent("beforeinput", {
      inputType: "insertText",
      data,
      bubbles: true,
      cancelable: true,
    });
    view.contentDOM.dispatchEvent(event);
    return event.defaultPrevented;
  };

  it("replaces a non-empty selection through a transaction, not the browser", () => {
    const view = editor("# comment\nkey=value");
    view.dispatch({ selection: { anchor: 0, head: view.state.doc.length } });
    expect(typed(view, "x")).toBe(true);
    expect(view.state.doc.toString()).toBe("x");
    expect(view.state.selection.main.head).toBe(1);
    view.destroy();
  });

  it("leaves typing at a cursor and read-only editors to CodeMirror", () => {
    const cursor = editor("key=value");
    expect(typed(cursor, "x")).toBe(false);
    expect(cursor.state.doc.toString()).toBe("key=value");
    cursor.destroy();

    const readOnly = editor("key=value", true);
    readOnly.dispatch({ selection: { anchor: 0, head: 3 } });
    expect(typed(readOnly, "x")).toBe(false);
    expect(readOnly.state.doc.toString()).toBe("key=value");
    readOnly.destroy();
  });
});

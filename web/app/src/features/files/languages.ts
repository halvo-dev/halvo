// The editor's languages (TASK-0588): which one a file name stands for and
// what the person picked instead. No CodeMirror import here, so a page can name
// a language without loading the editor; code-editor.tsx maps the IDs to modes.

export const LANGUAGE_IDS = [
  "plain",
  "html",
  "ini",
  "javascript",
  "json",
  "lua",
  "properties",
  "shell",
  "toml",
  "xml",
  "yaml",
] as const;

export type LanguageId = (typeof LANGUAGE_IDS)[number];

/** Proper names, the same in every UI language; plain text is translated by the editor page. */
export const LANGUAGE_NAMES: Record<Exclude<LanguageId, "plain">, string> = {
  html: "HTML",
  ini: "INI / CFG",
  javascript: "JavaScript",
  json: "JSON",
  lua: "Lua",
  properties: "Properties",
  shell: "Shell",
  toml: "TOML",
  xml: "XML",
  yaml: "YAML",
};

const BY_EXTENSION: Readonly<Record<string, LanguageId>> = {
  bash: "shell",
  cfg: "ini",
  cjs: "javascript",
  cnf: "ini",
  conf: "ini",
  htm: "html",
  html: "html",
  ini: "ini",
  js: "javascript",
  json: "json",
  json5: "json",
  jsonc: "json",
  lang: "properties",
  lua: "lua",
  mcmeta: "json",
  mjs: "javascript",
  properties: "properties",
  sh: "shell",
  svg: "xml",
  toml: "toml",
  ts: "javascript",
  xml: "xml",
  yaml: "yaml",
  yml: "yaml",
  zsh: "shell",
};

/** Whole names (lower case) whose language no extension tells. */
const BY_NAME: Readonly<Record<string, LanguageId>> = {
  ".bash_profile": "shell",
  ".bashrc": "shell",
  ".editorconfig": "ini",
  ".env": "properties",
  ".gitconfig": "ini",
  ".profile": "shell",
  ".zshrc": "shell",
};

/** Endings of a kept or disabled copy; the name before them tells the language. */
const COPY_ENDING = /\.(?:bak|backup|default|disabled|dist|example|old|orig|sample)$/;

/** The language of a file by its name; plain text when the name says nothing. */
export function detectLanguage(fileName: string): LanguageId {
  let name = fileName.toLowerCase();
  for (;;) {
    const known = Object.hasOwn(BY_NAME, name) ? BY_NAME[name] : undefined;
    if (known !== undefined) return known;
    const dot = name.lastIndexOf(".");
    const extension = dot > 0 ? name.slice(dot + 1) : "";
    const language = Object.hasOwn(BY_EXTENSION, extension) ? BY_EXTENSION[extension] : undefined;
    if (language !== undefined) return language;
    const shorter = name.replace(COPY_ENDING, "");
    if (shorter === name || shorter === "") return "plain";
    name = shorter;
  }
}

export function isLanguageId(value: string): value is LanguageId {
  return (LANGUAGE_IDS as readonly string[]).includes(value);
}

// The person's choice per file, for as long as the tab lives: it is a view
// setting of one file, nothing worth storing.
const chosen = new Map<string, LanguageId>();

function choiceKey(serverId: string, path: string): string {
  return `${serverId}\n${path}`;
}

export function chosenLanguage(serverId: string, path: string): LanguageId | undefined {
  return chosen.get(choiceKey(serverId, path));
}

/** `undefined` goes back to the detection by name. */
export function chooseLanguage(
  serverId: string,
  path: string,
  language: LanguageId | undefined,
): void {
  if (language === undefined) chosen.delete(choiceKey(serverId, path));
  else chosen.set(choiceKey(serverId, path), language);
}

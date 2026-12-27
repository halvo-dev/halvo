// The error texts of schedule and task fields. The editor and the import
// preview show the same text for the same mistake.
import { useLingui } from "@lingui/react/macro";
import { checkIgnored, IGNORE_PATTERNS_MAX } from "@/features/backups/backup-model";
import {
  CRON_BYTES_MAX,
  checkCommand,
  checkDeletePaths,
  DELETE_PATHS_MAX,
  SCHEDULE_NAME_MAX,
  utf8Length,
} from "@/features/schedules/schedule-model";

export function useFieldTexts() {
  const { t, i18n } = useLingui();
  const name = () => t`Enter a name with 1 to 191 characters.`;
  const timezone = () => t`Choose a time zone the panel knows.`;
  const offset = () => t`Enter a whole number of seconds from 0 to 900.`;
  return {
    cronInvalid: () => t`This expression is not valid or never matches. Check the five fields.`,
    offset,
    timezone,
    tooManyTasks: () => t`A schedule can have at most 10 tasks.`,
    name: (value: string): string | undefined =>
      value.trim() === "" || [...value].length > SCHEDULE_NAME_MAX ? name() : undefined,
    cron: (value: string): string | undefined => {
      if (value.trim() === "") return t`Enter a cron expression.`;
      return utf8Length(value) > CRON_BYTES_MAX
        ? t`The expression may be at most 640 bytes long.`
        : undefined;
    },
    command: (value: string): string | undefined => {
      switch (checkCommand(value)) {
        case "empty":
          return t`Enter the console command.`;
        case "too_long":
          return t`The command may be at most 1,024 bytes long.`;
        case "control":
          return t`The command may not contain control characters or line breaks.`;
        case undefined:
          return undefined;
      }
    },
    ignored: (patterns: readonly string[]): string | undefined => {
      const problem = checkIgnored(patterns);
      if (problem === undefined) return undefined;
      if (problem.kind === "too_many") {
        const max = new Intl.NumberFormat(i18n.locale).format(IGNORE_PATTERNS_MAX);
        return t`Enter at most ${max} patterns.`;
      }
      const line = problem.line;
      return t`Line ${line} is longer than 512 bytes.`;
    },
    deletePaths: (paths: readonly string[], typed = true): string | undefined => {
      const problem = checkDeletePaths(paths, typed);
      if (problem === undefined) return undefined;
      if (problem.kind === "empty") return t`Enter at least one path.`;
      if (problem.kind === "too_many") return t`Enter at most ${DELETE_PATHS_MAX} paths.`;
      const line = problem.line;
      switch (problem.kind) {
        case "root":
          return t`Path ${line}: name a file or folder. The whole server folder cannot be deleted.`;
        case "absolute":
          return t`Path ${line}: remove the slash at the start. Paths begin in the server's folder.`;
        case "dot":
          return t`Path ${line}: “.”, “..”, double slashes and a slash at the end are not allowed.`;
        case "backslash":
          return t`Path ${line}: separate folders with “/”, not with a backslash.`;
        case "control":
          return t`Path ${line} contains control characters.`;
        case "too_long":
          return t`Path ${line} is too long: at most 512 characters, and 255 bytes per name.`;
        case "too_deep":
          return t`Path ${line} is nested too deeply: at most 64 folders.`;
        case "reserved":
          return t`Path ${line} belongs to Halvo and cannot be deleted.`;
        case "space":
          return t`Path ${line} starts or ends with a space. Remove it.`;
        case "duplicate":
          return t`Path ${line} is in the list twice.`;
      }
    },
    deleteFilesUnavailable: () =>
      t`This server's node cannot delete files for a schedule yet. Nothing was saved.`,
  };
}

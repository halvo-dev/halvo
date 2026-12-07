// The upload list moved into the app-level tray (TASK-0444, `components/upload-tray`);
// the progress bar look stays shared with the file operations panel.
export const progressClass =
  "h-2 w-full overflow-hidden rounded-full bg-muted [&::-moz-progress-bar]:bg-primary [&::-webkit-progress-bar]:bg-muted [&::-webkit-progress-value]:bg-primary";

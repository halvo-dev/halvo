# Schedules

A schedule does something at fixed times without you: restart the server every night, make a backup, send a message to the players, or delete old files.

## Example: a restart every night with a warning

1. Open **Schedules** and select **Create schedule**.
2. Enter a **Name**, for example "Nightly restart".
3. Under **Preset**, choose **Every day at 04:00**. Check the **Time zone**.
4. Select **Only when the server is online**, so that a stopped server stays stopped.
5. Select **Add task**. Choose the action **Console command** and enter `say Restart in 5 minutes`.
6. Select **Add task** again. Choose **Power action**, then **Restart**. Enter `300` in **Wait before this task (seconds)**.
7. Select **Create schedule**.

The page shows the next five runs before you save. Check that they are what you expect.

## The tasks

A schedule has up to 10 tasks, or fewer if an admin has set a lower number. They run one after the other.

| Action | What it does |
|---|---|
| **Console command** | Sends one line to the console, as if you had typed it. |
| **Power action** | Starts, stops, restarts or kills the server. |
| **Backup** | Creates a [backup](backups.md). Under **Files to leave out (optional)** you can name files that it should not contain. |
| **Delete files** | Deletes files and folders of the server, for example old logs. |

**Wait before this task (seconds)** adds a pause of up to 900 seconds (15 minutes) after the task before it.

If a task fails, the rest of the run is skipped. Select **Continue with the next task if this one fails** if the next task should run anyway.

When the server has reached its backup limit, a scheduled backup deletes the oldest backup that is not locked. [Lock](backups.md#lock-a-backup) the backups that you want to keep.

### Delete files

Under **Files and folders to delete**, enter one path per line, up to 20. A path begins in the top folder of the server and has no slash at the start, for example `logs/old.log`.

- A folder is deleted with everything in it. This cannot be undone.
- Patterns such as `*` do not work. Name each file, or the folder that holds the files.
- A path that no longer exists is not an error.
- Files that the egg of the server protects stay, and the task then counts as failed.

The node of your server has to support this action. If it does not, the panel says so and does not save the schedule.

## Times

For most cases a **Preset** is enough. For other times choose **Custom expression** and enter five fields: minute, hour, day of the month, month and day of the week. A star means "every".

| Expression | Runs |
|---|---|
| `0 6 * * *` | every day at 06:00 |
| `*/30 * * * *` | every 30 minutes |
| `30 4 * * 1-5` | at 04:30 from Monday to Friday |
| `0 12 1 * *` | at 12:00 on the first day of every month |

The times count in the time zone of the schedule, also when the clocks change.

## Run, pause, change or delete

- **Run now** starts a run at once. The normal times do not change.
- The menu of a schedule has **Pause** and **Resume**, **Edit** and **Delete**.
- The details of a schedule show its **Run history**: when it ran, which task failed, and whether the paths of **Delete files** are gone.

## Copy a schedule to another server

The other server can also be on another Halvo panel.

1. Open the menu of the schedule and select **Export**. Your browser saves a file.
2. Open **Schedules** of the other server and select **Import**.
3. Choose the file, read the preview and select **Import schedule**.

## Whose permissions count

A schedule runs with the permissions of the person who saved it last. If that person loses a permission that a task needs, the schedule stops and shows **Paused: permission lost**. It runs again when somebody who may do everything in it saves it.

For the same reason a subuser can change or run a schedule only with the permission for every task in it.

## Why a run was skipped

| Message | Reason |
|---|---|
| **Skipped: the server was not running** | **Only when the server is online** is selected. |
| **Skipped: the previous run was still running** | The run before it took too long. Choose more time between the runs. |
| **Skipped: missed while the panel was offline** | The panel was not running at that time. The run is not repeated. |

A server can have 20 schedules.

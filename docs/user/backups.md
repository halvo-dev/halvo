# Backups

A backup is a copy of all files of your server at one moment. With it you get your world back after a mistake, a broken plugin or a failed update.

Databases are not part of a backup. If a plugin keeps its data in a [database](databases.md), save that data separately.

## Create a backup

1. Open **Backups**.
2. Select **Create backup**.
3. Enter a name that you will recognise later, such as "Before the 1.21 update". You can leave it empty.
4. If the backup must not be deleted by accident, select [**Lock the backup**](#lock-a-backup).
5. Select **Start backup**.

The server keeps running. Files that change at that moment can be saved half finished, so stop the server first if the backup has to be perfect.

You can leave the page while the backup runs. It is ready when its state is **Finished**.

### Leave files out

In **Files to leave out (optional)** you can name files that the backup should not contain, one pattern per line:

```text
logs/
*.tmp
```

For patterns that should apply to every backup, create a file with the name `.halvoignore` in the top folder of the server. A server that comes from another panel can keep its `.pelicanignore` or `.pteroignore`; Halvo reads the first of the three that exists.

## The limit

The page shows how many backups you have and may have, for example "3 of 10 backups used". Backups that are still running count too, failed ones do not. When the limit is reached, delete an old backup or ask an admin for a higher limit. If the page says **Backups are turned off**, your server has a limit of 0.

An admin can also limit how many backups you create in a short time. Without a change by the admin, it is two in 10 minutes.

## Lock a backup

A locked backup cannot be deleted by accident, and a [schedule](schedules.md) never removes it to make room.

Open the menu of the backup, select **Rename or lock**, select **Locked**, then **Save**. To unlock it, do the same and clear the box.

## Restore a backup

1. Select **Restore** in the row of the backup.
2. Choose how:
   - **Merge** writes the files of the backup over the current ones. Files that are not in the backup stay.
   - **Replace** makes the server hold exactly the files of the backup. Everything that was added since then is lost.
3. Leave **Back up the current state first** selected. Halvo then makes a backup with the name "Before restore", and you can go back if the result is not what you wanted. This backup needs a free place in your limit.
4. If you want to know what will be different, open **What changes**.
5. Confirm with the button at the bottom. It names what will happen, for example **Back up, then merge files**.

The server is stopped first. While the restore runs, you cannot start it or change its files. Start it yourself when the restore has finished.

After a broken plugin, **Merge** is often enough, but it does not remove the plugin. To undo everything, choose **Replace**.

If a restore fails, some files may be missing. Restore a backup again before you start the server.

## Download a backup

1. Open the menu of the backup and select **Download**.
2. Wait until the panel says that the download is ready. For a large server this takes a while.
3. Select **Save the file** before the time that the page shows. If you are too late, select **Prepare again**.

Keep the browser open until the file is complete. The page says what happens if the download breaks off:

- **An interrupted download can be continued.** Continue it in the download list of your browser.
- **If the download breaks off, it starts again from the beginning.** The node sends the file without preparing it first.

To check that the file is complete, open the details of the backup. When **Checksum of the download file (SHA-256)** has a value, compare it with the one of your file; the page names the command for it.

Everything on your server is in this file, also passwords in settings of plugins. Do not pass it on.

## Get a mail about backups

1. Select **Notifications** at the top of the page **Backups**.
2. Choose **Manual backups**, **Scheduled backups** or both.
3. Select **Save**.

You get a mail when a backup has finished or failed. The setting applies only to you and only to this server. The panel needs to be set up for mail.

## Delete a backup

Open the menu of the backup and select **Delete**. This cannot be undone. A locked backup has to be unlocked first, and a running one has to finish.

**Delete all backups** in the menu **More actions for all backups** at the top removes every backup of the server. It works only if none of them is locked or still running.

## What the states mean

| State | Meaning |
|---|---|
| **Waiting**, **Running** | The backup is not ready yet. |
| **Finished** | You can restore and download it. |
| **Failed** | There is no backup. Open the details to see why. |
| **Incomplete** | Some files could not be read and are missing. Everything else was saved. |
| **Result unknown** | The node has not reported the result. Wait; the panel clears this up by itself. |

# Subusers

A subuser is another person who may work on your server. You decide what that person can do. Each subuser has their own account, so never share your password.

## Invite somebody

1. Open **Subusers** (under **More**).
2. Select **Invite a subuser**.
3. Enter the **Email address** of the person.
4. Choose a preset, or select single permissions under **Permissions in detail**.
5. Select **Invite**.

The person gets access at once. If the address has no account on this panel yet, the panel creates one and sends a mail with a link to choose a password. If the panel cannot send mail, an admin has to set a password for them.

## The presets

| Preset | For whom |
|---|---|
| **View only** | People who should look but change nothing. They see the console, files, backups and schedules. |
| **Console** | People who read the console, send commands and start, stop and restart the server. |
| **Moderation** | Moderators: console and power, reading files, creating backups. |
| **Everything except subusers** | People you trust fully. They cannot invite or change other subusers. |

After choosing a preset you can still add or remove single permissions.

## Permissions to be careful with

Some permissions give away more than their name suggests:

- Console commands: on a Minecraft server, somebody who can send commands can make themselves an operator.
- Changing files: with a changed plugin, that person can run any program inside your server.
- Downloading backups: a backup contains all files, also passwords in plugin settings.
- Seeing database passwords: with them, the person can read and change the data directly. The [activity](activity-and-webhooks.md) shows who looked at a password.

You cannot grant a permission that you do not have yourself.

## Change or remove a subuser

Open the menu of the person:

- **Edit permissions**: change the permissions, then select **Save permissions**.
- **Remove**: the person loses access at once.

A schedule that the person saved last stops if they lose a permission that it needs. See [Schedules](schedules.md#whose-permissions-count).

In both cases open consoles, file transfers and SFTP connections of the server end. Everybody who still has access can connect again.

If somebody had seen a database password, [change it](databases.md#change-the-password) after you remove them. The panel does not do that for you.

A server can have up to 50 subusers.

## If you are a subuser

You see only the pages and buttons that your permissions allow. **Your access** on the page **Subusers** lists what you may do. If something is missing, ask the owner of the server.

To give up your access, select **Leave this server** there. Only the owner, or a subuser who may invite people, can add you again.

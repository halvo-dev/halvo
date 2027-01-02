# Halvo user guide

This guide is for people who have a game server on a Halvo panel, or who help somebody else run one. You need a browser and an account. You do not need access to the machine that the server runs on.

If you run the panel itself, read the [operator guide](../operator/README.md) instead.

## Start here

1. [First steps](first-steps.md): sign in, find your server, start and stop it.
2. [Console](console.md): read what the server prints and send commands.
3. [Backups](backups.md): make one before you change anything important.

## Pages

| I want to | Page |
|---|---|
| Sign in, find a server, start, stop or restart it | [First steps](first-steps.md) |
| Read the console, send commands, see CPU and memory | [Console and usage](console.md) |
| Upload, edit, move, pack or delete files in the browser | [Files](files.md) |
| Connect with an SFTP program | [SFTP](sftp.md) |
| Change the game version, the Java version or other startup values, rename the server | [Startup and settings](startup-and-settings.md) |
| Save the server and get an old state back | [Backups](backups.md) |
| Restart, back up, send commands or delete files at fixed times | [Schedules](schedules.md) |
| Get a MySQL or MariaDB database for a plugin | [Databases](databases.md) |
| Add a port, or change the one that players use | [Network](network.md) |
| Let other people help you | [Subusers](subusers.md) |
| See who did what, send events to Discord | [Activity and webhooks](activity-and-webhooks.md) |
| Use a script, a bot or a tool made for Pterodactyl or Pelican | [API keys](api-keys.md) |
| Change your password, email address, picture, language or second factor | [Your account](account.md) |

## Words you will meet

| Word | Meaning |
|---|---|
| Panel | The website you sign in to. |
| Node | The machine that your server runs on. One panel can have many nodes. |
| Owner | The person a server belongs to. The owner may use every function in this guide that an admin has not turned off or limited. |
| Subuser | A person whom the owner or another subuser has given access to a server. A subuser sees only what their permissions allow. |
| Admin | A person who runs the panel. Admins set limits such as memory, disk space and the number of backups. |
| Egg | The template that tells Halvo how to install and start a certain game or server software. An admin chooses it. |

## If something is missing

Halvo hides or locks what you may not use. If a tab or button from this guide is not there, it usually has one of these reasons:

- You are a subuser and do not have the permission. Ask the owner of the server.
- An admin has set the limit for your server to 0, for example for databases or backups. Ask an admin.
- The server is suspended. You can still see it, but only an admin can unsuspend it.
- The node is offline or in maintenance. The page says so. Try again later.

Words in bold are the labels that you see in the panel when its language is English. The panel is also available in German and 30 machine-translated languages; [Your account](account.md#language-and-time-zone) says how to switch.

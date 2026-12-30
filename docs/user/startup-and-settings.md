# Startup and settings

**Startup** holds the values that the server starts with. **Settings** holds its name, its picture and the connection details.

## Change startup values

Which values exist depends on the egg, for example the game version, the name of the server file or the number of players.

1. Open **Startup**.
2. Change the values under **Variables**. Below each one you see what is allowed, for example a whole number from 1 to 500.
3. Select **Save startup settings**.
4. Restart the server. The change applies only at the next start.

A value with a note such as **Read only: set by an admin.** can be changed only by an admin. The startup command itself can also be changed only by an admin.

For Minecraft, a different version in the variables is often not enough. The files of the new version may come only with a [reinstall](#reinstall-the-server).

## Change the image

The image holds the programs that your server needs, for Minecraft above all the Java version. If the console says that the server needs a newer Java version, change it here.

1. Open **Startup**.
2. Under **Docker image**, choose another entry, for example a higher Java version.
3. Select **Save startup settings** and restart the server.

If you see **A custom image set by an admin**, only an admin can change it.

## Rename the server

1. Open **Settings**.
2. Change **Name** and **Description** under **Name and description**. An admin can turn off changes to the description.
3. Select **Save**.

This changes only what the panel shows. The name that players see in their server list is set in the files of the game.

## Give the server a picture

Under **Picture** in the **Settings** you have three ways:

- **Upload a picture** from your computer: PNG, JPEG, WebP or GIF, at most 1 MiB.
- **Picture of a game**: choose a game, and the panel fetches its official picture.
- **Picture from an address**: enter an address that starts with `https://`.

The picture is shown only in the panel, not in the game.

## See the limits of your server

**About this server** in the **Settings** shows the memory, CPU and disk limits, the number of backups (**Backup slots**) and of databases, and the **Server ID**. An admin may ask you for this ID when you need help.

## Reinstall the server

A reinstall runs the install script of the egg again. It helps when files of the game are missing or damaged, or when you want another version of the game.

The files of the server are not deleted, but the script may overwrite some of them. Make a [backup](backups.md) first.

1. Open **Settings** and go to **Danger zone**.
2. Select **Reinstall** and confirm. A running server is stopped first.
3. Wait until the state **Installing** is gone, then start the server.

If you see **The installation failed**, the server cannot start until a reinstall works. Read the reason on the page. If you cannot fix it, ask an admin.

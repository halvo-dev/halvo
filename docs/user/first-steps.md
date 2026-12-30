# First steps

## Set up your account

Most people get an email with a link when an admin or a server owner creates an account for them.

1. Open the link. The page **Set up your account** appears.
2. Choose a password with at least 15 characters. Several words in a row work well.
3. Select **Set up account**.
4. Sign in with your username or email address and the new password.

The link works once and for 7 days. If it has expired, open the sign-in page and select **Setup link expired? Request a new one**.

## Sign in

1. Open the address of the panel in your browser.
2. Enter your **Username or email address** and your **Password**.
3. On your own computer you can select **Stay signed in on this device for up to 30 days**. Leave it off on a computer that other people use.
4. Select **Sign in**.

If you have set up a [second factor](account.md#second-factor), the panel then asks for it. Some panels require one. In that case the page **Set up a second factor** appears after the password, and you continue when it is done.

Your panel may offer more ways to sign in, such as **Sign in with a passkey** or an account of another service. A passkey or a linked account works only after you have added it under [Your account](account.md).

**Forgot your password?** Select that link on the sign-in page and enter your email address. The link in the email works once and for 60 minutes. When you have saved the new password, every device is signed out.

## Find your server

After you sign in you see **Servers**, the list of all servers that you own or that somebody shares with you.

- **Search servers** finds a server by its name. Your own servers are also found by their server ID or their address, for example `203.0.113.7:25570`.
- **Mine** shows only servers that you own, **Shared with me** only those of others.
- **Table** and **Cards** change how the list looks.

Above the list you see what has happened since your last visit, for example crashes, restarts and failed backups.

Select the name of a server to open it. From every page you can also press `Ctrl K` (`⌘ K` on a Mac), type the start of a name and press Enter.

## The page of a server

At the top you see the name of the server, its state and its address. Select the address to copy it. This is what players enter in their game.

The state is one of these:

| State | Meaning |
|---|---|
| **Offline** | The server is not running. |
| **Starting** | The server program has started but is not ready for players yet. |
| **Running** | Players can join. |
| **Stopping** | The server is saving and shutting down. |

Below the address are the sections: **Overview** (with the console), **Files**, **Backups**, **Schedules**, **Startup** and **Settings**. Under **More** you find **Databases**, **Network**, **Subusers**, **Mounts**, **Activity** and **Webhooks**. On a narrow screen more of them move there. Subusers see only the sections that they may use.

## Start, stop and restart

The buttons are at the top right of the server page.

- **Start** starts the server.
- **Stop** ends it in the way the game expects, so that it can save first. This can take some minutes for a large world.
- **Restart** stops the server and starts it again.

Players who are on the server are disconnected by **Stop** and **Restart**.

Use the **Stop** button, not a stop command in the console. If the server program ends without the button, Halvo treats that as a crash and starts the server again.

### When the server does not stop

Open the menu **More server actions** and select **Kill**. Then confirm with **Kill now**. The server ends at once and does not save. Everything since the last save is lost, so use this only when **Stop** does not work.

### When the server stays on "Starting"

A server that needs long to start is not stopped. You can send commands to it, and after some minutes you can also restart it. If players can join but the state stays **Starting**, tell an admin: the egg of the server waits for a line in the console that never comes.

### When the server crashes

Halvo starts a crashed server again by itself. If it crashes a second time within a minute, it stays offline and the page says **Crash loop: the server stays offline**. Read the last lines in the [console](console.md), fix the cause, then start the server by hand. Until then schedules do not start it either. An admin can change the time between two crashes, or turn the automatic start off.

While the automatic start is still waiting, **Stop** cancels it. The same holds when the node was restarted and your server is about to start again.

## Questions of the game

Some games need something from you before they start. Halvo then shows a notice above the console. Select **Review** to answer it.

- **The Minecraft EULA needs to be accepted**: read the agreement, then accept it. Halvo writes it to `eula.txt` and starts the server.
- **The server needs a different Java version**: choose another image. See [Startup and settings](startup-and-settings.md#change-the-image).
- **The server needs a Steam Game Server Login Token**: create a token on the page of Steam that the notice links to, then enter it.
- **The Hytale server needs an account sign-in**: open the Hytale page that the notice links to, check that it shows the same code, and sign in. The server then runs with the Hytale account that you use, so continue only if you expect this.
- **SteamCMD ran out of disk space** or **The server reached its process limit**: delete files that you no longer need, remove the plugin or mod that causes it, or ask an admin for a higher limit.

## The bar at the top

- **Notifications** (the bell) holds messages of the panel for you.
- **Theme** switches between **Light**, **Dark** and **System**. **High contrast** makes lines and text stronger.
- The user menu holds your account, the language and **Sign out**. In the sidebar layout it is at the bottom left.

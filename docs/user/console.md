# Console and usage

The console shows what your server prints, line by line, and lets you send commands to it. It is in the section **Overview** of the server.

## Send a command

1. Wait until the console says **Connected** and the server is running.
2. Enter the command in the field below the output, as the game expects it. For Minecraft: `say Hello` or `whitelist add Alex`, without a slash.
3. Press Enter.

The up and down arrow keys bring back commands that you sent before.

To stop the server, use the **Stop** button instead of a command. [First steps](first-steps.md#start-stop-and-restart) says why.

## Find something in the output

- Type into **Find in the console output**. Enter jumps to the next match, Shift+Enter to the previous one.
- **Warnings** and **Errors** show only lines of that kind. **All** brings everything back.
- **Follow** keeps the newest line in view. Turn it off to read older lines in peace.

## Keep or share the output

- **Copy all** copies the output that your browser has loaded.
- **Download** saves it as a log file.

Look through the text before you post it in public. It can contain IP addresses of players.

The browser keeps a limited number of lines. For older ones, open the log files of the game under **Files**, for Minecraft in the folder `logs`. You can change the number of lines, the font and its size, and upload a font of your own, in your [preferences](account.md#preferences).

## CPU, memory, disk and network

Above the console are the values of the server and, behind the slash, its limits.

- **CPU**: 100 % is one processor core. A server with a limit of 400 % may use four.
- **Memory**: what the server uses at the moment. Java servers often reserve most of their memory at once, so a high value alone is no problem.
- **Disk**: how much space the files of the server take.
- **Network**: data that the server receives and sends.
- **Disk access**: how much the server reads from the disk and writes to it at the moment.

Open **History (24 h)** to see how the values changed. You can choose **1 h**, **6 h** or **24 h**.

If a server is slow, open **Diagnostics** below the console. A high value at **CPU throttled** means that the server has reached its CPU limit. If the last exit says **Out of memory**, the server needed more memory than it may use. Only an admin can raise limits.

## If the console does not connect

| Message | What to do |
|---|---|
| **The node is offline.** | Wait. The console connects again by itself. Your server may still be running. |
| **Your browser cannot reach the node securely.** | Try another network or browser. If it stays, tell an admin: the certificate or the address of the node is wrong. |
| **You can read this console but not send commands.** | You are a subuser without the permission to send commands. Ask the owner. |
| **Start the server to send commands.** | The server is not running. |

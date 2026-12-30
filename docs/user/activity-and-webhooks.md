# Activity and webhooks

**Activity** shows who did what on your server. **Webhooks** send such events to another service, for example a Discord channel. **Mounts** are extra folders that an admin shares with your server. You find all three under **More**.

## See who did what

1. Open **Activity**. The newest entry is at the top.
2. To see only one kind of entry, choose it under **Event**.
3. Select an entry to see who did it, when and from which IP address.
4. Select **Load older activity** to go further back.

This helps when a file is missing, or when the server was stopped and nobody knows why. The list also shows who looked at the password of a database, in the panel or with an API key.

## Send events to Discord

First create the webhook in Discord: open the settings of your channel, go to the integrations, create a webhook and copy its address. Then, in the panel:

1. Open **Webhooks** and select **New webhook**.
2. Enter a **Name**.
3. Paste the address into **Endpoint URL**. The panel sees that it belongs to Discord and chooses the format **Discord message**.
4. Select the **Events** that you want to hear about. A few are better than all of them.
5. Select **Create webhook**.
6. The panel shows a signing secret. Discord does not need it, so you can go on.
7. Open the webhook and select **Send a test event**. A message appears in your channel.

Everybody who knows the Discord address can write to your channel. Do not post it anywhere.

## Send events to your own program

Choose the format **JSON (regular)**. The address must start with `https://` and must be reachable from the internet.

After you create the webhook, the panel shows the **Signing secret** once. Copy it into your program right away. With it the program can check that a message really comes from your panel. The page of the webhook explains how, under **How receivers check the signature**. If you lose the secret, select **Rotate the secret** to get a new one.

Two more fields are there for programs that need them:

- **Custom headers**: up to 16 headers that are sent with every message, for example a key of the other side. If you later change the address to another host, you have to enter their values again.
- **Send a custom payload**: your own JSON text with placeholders instead of the standard one.

## If nothing arrives

1. Open the webhook and look at the **Deliveries**. Each entry shows the answer of the other side.
2. Correct the address if it is wrong. With **Redeliver** you can send an entry again.
3. If the page says **This webhook was turned off**, read the reason there. After 50 failed deliveries in a row, the panel turns a webhook off. Correct the problem, then turn it on again.

A server can have up to 10 webhooks.

## Use a shared folder

An admin can offer folders of the node to servers, for example a collection of maps. The page shows below the name of each folder where it appears in your server, usually below `/mnt/`.

1. Open **Mounts**.
2. Select the folders that you want to use.
3. Select **Save mounts**.
4. Restart the server.

If the page is empty, an admin has not shared a folder with your server. If it says **The server last started without this mount**, the node could not add the folder: ask an admin if your server needs it.

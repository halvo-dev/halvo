# API keys

With an API key, a script or a bot can work with your servers without your password. For example, a Discord bot can start the server, or a build script can upload a new plugin.

You do not need a key to use the panel in the browser.

## Create a key

1. Open the user menu, select **Account and password** and go to **API keys**.
2. Select **New API key**.
3. Enter a **Description** that tells you later what the key is for.
4. Choose under **Expires** how long it is valid.
5. If the script always runs on the same machine, enter its IP address under **Allowed addresses (optional)**. The key then works only from there.
6. Choose the **Permissions**. Select **Only the permissions chosen below** and pick what the script needs. **All of my server permissions** lets the key do everything on your servers that you can do.
7. Select **Create key**.
8. Copy the key. The panel shows it only this once. Then select **I have stored the key**.

Treat a key like a password. Do not put it into a public repository or a chat.

## Use a key

Send the key in the `Authorization` header of every request. This example lists your servers, if the key has the permission for it:

```bash
curl -H "Authorization: Bearer halvo_k_..." https://panel.example.com/api/client/servers
```

Replace `panel.example.com` with the address of your panel. **All requests of the API** on the page **API keys** opens the full list of requests, with their fields and answers.

Halvo has its own API. Programs that were written for Pterodactyl or Pelican do not work with it unless they support Halvo.

## Delete a key

Select the trash icon in the row of the key, then **Delete key**. Scripts that use it stop working at once. For your security, the panel also signs out your other sessions and ends open consoles, file transfers and SFTP connections.

Delete a key right away if somebody else may have seen it, and create a new one.

## If a request is refused

- The key has expired or was deleted.
- The request comes from an address that is not in the list of allowed addresses.
- The key does not have the permission for this request.
- You have lost the permission yourself. A key can never do more than you.

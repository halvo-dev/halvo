# SFTP

SFTP is a way to copy files between your computer and the server with a separate program. It is a good choice for whole worlds, for many files at once, and when you want to edit files with your own editor.

You need a program for it. FileZilla, WinSCP (Windows) and Cyberduck work, and so does the command `sftp` on Linux and macOS.

## Connect

1. Open the server and select **Settings**. The connection details are under **About this server**, in the part **SFTP**. The menu **More server actions** also has a direct way there: **Connection (SFTP)**.
2. Copy **Host**, **Port** and **Username** into your SFTP program. Choose the protocol SFTP, not FTP.
3. As password, enter the password of your panel account.
4. When you connect for the first time, the program shows a fingerprint. Compare it with **Host key fingerprint** in the panel. Accept it only if both are the same.

The username is made of your panel username and the ID of the server, for example `alex.srv_01jd…`. Each server therefore has its own username; the password is always the same.

With the command line it looks like this. `-P` is followed by the port:

```sh
sftp -P 2022 alex.srv_01jd0000000000000000000001@node1.example.com
```

Your password does not work for SFTP if your account has a [second factor](account.md#second-factor), or if you sign in to the panel only with a passkey or an account of another service. Use an SSH key then.

## Use an SSH key instead of the password

An SSH key is a pair of files. The private one stays on your computer, the public one goes to the panel.

1. If you have no key yet, create one with `ssh-keygen -t ed25519`. The public key is then in `~/.ssh/id_ed25519.pub`. PuTTYgen creates keys for WinSCP and FileZilla.
2. In the panel, open your account and select **SSH keys**, then **Add SSH key**.
3. Paste the public key into **Public key**, enter a **Name** such as "Laptop" and select **Add key**.
4. Tell your SFTP program to use the private key. The username stays the same.

Never paste or upload the private key. A public key is one line that starts with, for example, `ssh-ed25519`.

When your key works, you can turn off **Allow sign-in with my password** on the same page. SFTP then accepts only your SSH keys, which protects your files if somebody learns your password. The setting applies to all your servers.

If you remove a key, all other devices are signed out and open SFTP connections end.

## Good to know

- Subusers need the permission **Connect with SFTP.** and see and change only what their other file permissions allow.
- Some files can be protected by the egg of the server, as in the file manager.
- Files get the time of the upload. A program that wants to keep the original time may show a warning; the files are fine.
- Links are not supported.
- A connection without any activity ends after 15 minutes. Connect again to go on.

## If it does not work

| Problem | Check |
|---|---|
| The password is refused | Use the username from the panel with the dot and the server ID in it. Check that password sign-in is turned on under **SSH keys** in your account. |
| No connection at all | Compare host and port with the panel. Some networks block the port, so try another one. |
| "Permission denied" for a file | You are a subuser without that permission, or the file is protected. |
| **SFTP is disabled on this server's node.** | An admin has turned SFTP off. Use the [file manager](files.md). |

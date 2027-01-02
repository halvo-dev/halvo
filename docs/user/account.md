# Your account

Open the user menu, which is at the bottom left in the sidebar layout, and select **Account and password**. Your account has the sections **Profile**, **Preferences**, **Security**, **API keys**, **SSH keys** and **Activity**.

For some changes the panel asks you to confirm with your password or second factor that it is you.

If your host manages your account, the page says so. You then change your username, name and email address in the customer area of your host.

## Change your password

1. Open **Profile** and go to **Change password**.
2. Enter your current password and the new one. It needs at least 15 characters. A few words in a row are easy to remember and hard to guess.
3. Select **Change password**.

All your other sessions are signed out. Use the new password for SFTP too.

If you do not know your password any more, see [First steps](first-steps.md).

## Change your email address

1. Open **Profile** and enter the address under **New email address**.
2. Select **Send confirmation link**.
3. Open the link in the mail within 24 hours.

The address changes only when you open the link. After that you have to sign in again on every device.

## Change your username or name

You find both in **Profile**. The username is what you sign in with, also for SFTP, so update your SFTP program after a change. You can change it three times in 30 days. First and last name are optional.

## Add a profile picture

Under **Profile picture** in **Profile**, select **Upload a picture**: PNG, JPEG, WebP or GIF, at most 1 MiB. It is shown as a circle cut from the middle. Admins who may view users see it, and so do people who share a server with you. **Remove the picture** deletes it. An admin can turn off uploads.

## Second factor

With a second factor, a stolen password is not enough to get into your account. Set one up in **Security**.

### Authenticator app

You need an app on your phone that creates 6-digit codes.

1. Open **Security**. Under **Second factor**, select **Set up** at **Authenticator app**.
2. Scan the picture with the app.
3. Enter the 6-digit code that the app shows.
4. Save the **Recovery codes** that appear. The panel shows them only once.

Keep the recovery codes somewhere other than on your phone. If you lose the phone, each code lets you sign in once. With **Create new codes** you get a fresh set, and the old codes stop working.

### Codes by email

Select **Turn on** at **Codes by email**. At each sign-in you then get a mail with an 8-digit code. This needs a confirmed email address.

### Passkeys

A passkey lets you sign in with your fingerprint, your face or the PIN of your device, without a password. It also counts as a second factor. Select **Add passkey** and follow your browser.

With a second factor, SFTP no longer accepts your password. Add an [SSH key](sftp.md#use-an-ssh-key-instead-of-the-password) to keep using it.

## See where you are signed in

**Sessions** in **Security** lists every browser that is signed in to your account. If you do not know one of them:

1. Select **Sign out all other sessions**.
2. Change your password.
3. Look through **Activity** in your account for things that you did not do.

## Linked accounts

If your panel offers sign-in with another service, you can connect it under **Linked accounts** in **Security**. After that you can sign in with that service.

## Language and time zone

1. Open **Preferences** and go to **Language and time zone**.
2. Choose **Language** and **Time zone**.
3. Select **Save**.

The language also applies to the mails of the panel. The panel comes in 32 languages. All except English and German are machine translations, which the list says next to their names; if a text looks wrong, [propose a correction](../../CONTRIBUTING.md#translations). The time zone changes how times are shown to you. [Schedules](schedules.md) have their own time zone.

## Preferences

Other things that you can change in **Preferences**:

- **Display**: where the navigation is, how wide the pages are, whether buttons show their label, the units for memory and disk, and the period of the usage graphs.
- **Server list**: a table or cards, and how many servers one page shows.
- **Server console**: the font, its size and the number of lines that the console keeps. Under **Your own font** you can upload a TTF or WOFF2 file of at most 1 MiB.
- **Security notices**: whether you get a mail when something about your sign-in changes.

These settings apply only to you.

## Download your data

Select **Export my data** in **Profile**. You get a file with what the panel stores about your account. Passwords and keys are not in it.

## Delete your account

1. Delete your servers first, or ask an admin to give them to somebody else.
2. Open **Profile** and select **Delete account…**.
3. Type your username and confirm.

This cannot be undone. You also lose access to servers that others share with you.

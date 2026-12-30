# Files

The section **Files** shows the files of your server and lets you change them in the browser. For many or very large files, [SFTP](sftp.md) is faster.

Make a [backup](backups.md) before you change or delete something important. The file manager has no trash: what you delete is gone.

## Look around

Select a folder to open it. The path above the list takes you back; **Server files** is the top folder.

- **Filter in this folder** shortens the list to names that contain your text.
- **Search** looks for file names in this folder and all folders below it. Enter at least 3 characters. It searches names, not the content of files. On a server with very many files it can stop early and says so; then search in a smaller folder.

A folder shows at most 5,000 entries. Use SFTP to see all entries of a larger one.

## Edit a file

1. Select the file. It opens in the editor.
2. Change the text.
3. Select **Save** or press `Ctrl+S` (`⌘S` on a Mac).

Most games read their files only at the start, so restart the server afterwards.

The editor opens text files up to 4 MiB, unless an admin has set another size. Download other files and edit them on your computer.

If you leave the page without saving, your browser usually keeps the text for up to 7 days. When you open the file again, the editor offers **Restore** and **Discard**. It keeps no copy if the name of the file suggests that it holds a secret, or if the text is too large.

If somebody else changed the file in the meantime, the editor says so. **Reload** shows their version and drops yours. **Overwrite the file** saves yours and drops theirs. If you are not sure, select **Download my version** first where it is offered, or copy your text.

## Upload

1. Open the folder that the files belong in.
2. Select **Upload**, then **Files** or **Folder**. You can also drop files on the list, but not folders.
3. If a file with that name exists, choose **Replace** or **Skip**.

Uploads continue while you use other pages of the panel. Keep the browser tab open until they are done. The page says how large a single file may be.

### Let the server download a file

For a file that is on the internet you do not need your own computer in between:

1. Select **Upload**, then **From a URL**.
2. Enter the address of the file. It has to start with `https://`, unless an admin has allowed `http://` on the node.
3. If you want another name, fill in **File name (optional)**.
4. Select **Download to the server**.

Use the address of the file itself, not of the page that describes it. If the result is a small file with text in it, the address was that of a page.

## Download

Open the menu at the end of the row and select **Download**. For several files or a folder, select the boxes in front of them, then **Download as archive**. One archive can hold up to 100 selected entries.

If a download breaks off, you can continue it in the download list of your browser for 10 minutes. After that, start it again in the panel.

## Create, rename, move and copy

- **New** creates a **File** or a **Folder** in the open folder.
- The menu at the end of a row has **Rename**, **Move** and, for files, **Make a copy**.
- To move several entries, select their boxes, then **Move**. Enter the target folder from the top of the server files, for example `plugins/old`. It has to exist. A single dot (`.`) is the top folder.

## Pack and unpack

- **Compress** in the menu of a row, or for several selected entries, creates an archive in the same folder. The formats are `tar.gz`, `zip`, `tar.bz2` and `tar.xz`.
- **Extract** in the menu of an archive unpacks it. It works with `zip`, `7z`, `rar`, `tar`, `tar.gz`, `tar.bz2`, `tar.xz` and `tar.zst`, and with a single file packed as `.gz`, `.bz2`, `.xz` or `.zst`.
- Under **Extract into**, choose **A new folder** or **An existing folder**. In an existing folder, files with the same name are replaced. If the extraction stops early, the files written so far stay.

Your server may run on an older node that knows only `tar.gz` and `zip` for packing, does not open the newer formats and extracts only into a new folder. The dialog or the operation then says so, and your files stay as they are.

The progress is shown below the list, where you can also cancel. Links and special files in an archive are skipped; the list says how many. An archive with a password cannot be extracted.

## Delete

Select **Delete** in the menu of a row, or select several boxes, then **Delete**. A folder is deleted with everything in it. This cannot be undone. Files that the egg of your server protects stay, and the page says how many.

## Permissions of files

**Change permissions** sets the three digits that Linux uses: `644` is right for most files, `755` for folders and scripts. You rarely need this.

## Files that you cannot open

If a file or folder is blocked, the egg of your server protects it. Only an admin can change that. Halvo also does not follow links: an entry marked **Link (not followed)** cannot be opened, only deleted.

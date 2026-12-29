# Databases

Some plugins and mods store their data in a MySQL or MariaDB database. You can create one here. Its user can only access this one database.

You need a database only if the instructions of a plugin ask for one.

## Create a database

1. Open **Databases** (under **More**).
2. Select **Create database**.
3. Enter a **Name** with lowercase letters, digits and underscores, for example `luckperms`. The panel puts a short prefix in front of it.
4. Leave **Connections from** at `%` and **Maximum connections** at `0` if you are not sure.
5. Select **Create database** and wait until the state is **Ready**.

## Connect your plugin

Enter these values in the settings of the plugin and restart the server:

| The plugin asks for | You find it here |
|---|---|
| Host or address | **Address**, the part before the colon |
| Port | **Address**, the part after the colon, often `3306` |
| Database | **Database**, with the prefix |
| User | **Username** |
| Password | **Show password** in the row of the database |

If the plugin wants one long address instead, open the details and copy the **JDBC URL**.

Use the host exactly as the panel shows it. `localhost` does not work, because the database does not run inside your server.

## Change the password

Open the menu of the database and select **Change password**. The old password stops working right away, so enter the new one in every plugin that uses it.

## Delete a database

Open the menu of the database and select **Delete**. The database with all its tables is removed and cannot be brought back. A [backup](backups.md) of the server does not contain it.

## If you cannot create one

| Message | Meaning |
|---|---|
| **Databases are turned off** | The limit of your server is 0. Ask an admin. |
| **The database limit is reached. Delete a database or ask an admin.** | You have used all databases that you may have. |
| **No database host is set up** | The panel has no database server yet. Ask an admin. |

A database with the state **Failed** cannot be repaired. Delete it and create it again.

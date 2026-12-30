# Managing servers

Admins see the servers of every owner under **Management → All servers** (**Verwaltung → Alle Server**). The search finds a server by name, the start of its ID, its external ID or an address such as `203.0.113.5:25565`; filters narrow the list by owner, state, node and egg. What owners do with their servers is in the [user guide](../user/README.md).

## Creating a server

Select **Create server** (**Server anlegen**). The page needs a name, an owner, an egg, a node and the resources; everything else has a default.

**Node.** Choose one, or enter 1 to 8 node tags and let the panel choose. It then takes an online node that carries all the tags, is [public](nodes.md#general), has room for the server and has the most free memory. A range for the host port and an address that no other server uses are optional conditions.

**Ports.** The panel can take a free port of the node, you can choose one, or the server gets none. Create ports on the node first ([Ports of a node](nodes.md#ports)). **Network mode** (**Netzwerkmodus**) is the Docker network of the node, [macvlan](mounts-and-macvlan.md#macvlan-network-mode) if the node has a pool for it, or the [host network](mounts-and-macvlan.md#host-network-mode) or a [custom Docker network](mounts-and-macvlan.md#custom-networks) if the operator of the node allows them. The form also names the modes that the node does not offer, with the reason.

**After the installation.** **Start the server when it is ready** (**Server starten, sobald er bereit ist**) starts it once. You can also skip the install script of the egg, for example if you upload finished files.

**More settings** (**Weitere Einstellungen**) holds what most servers do not need: the description, the network mode, a startup command of its own, and [crashes, restarts and time zone](#crashes-restarts-and-time-zone).

You can also create a server from a backup: open **Backups → All backups** and choose **Create a server from it** (**Server daraus anlegen**) in the actions of the backup.

## Limits

You set the limits when you create a server. Later, most of them are on its tab **Startup** (**Starteinstellungen**) under **Resources and limits** (**Ressourcen und Limits**); the limits for databases, backups and ports are on the tabs of the same name.

| Limit | Meaning | A change applies |
|---|---|---|
| Memory | The RAM of the container, 128 MiB to 1 TiB. | more at once, less at the next start |
| CPU | In percent; 100 is one core. The server shares all cores or gets 1 to 64 cores of its own. | the limit at once, the mode and the number of own cores at the next start |
| Disk | 256 MiB to 1 TiB. See [Quota modes](nodes.md#quota-modes) for how strictly a node enforces it. | at once |
| JVM mode (**JVM-Modus**) | Halvo adds suitable Java flags automatically, from a fixed profile, or not at all. You can add flags of your own. | at the next start |
| Backups | How many the server may keep, 0 to 1000. 0 turns them off. | at once |
| Databases | 0 to 100. 0 turns them off. | at once |
| Allocations for the owner (**Port-Limit für den Besitzer**) | How many ports the owner and subusers may have in total, the primary one included, 0 to 100. Empty: they cannot add any. Ports that an admin adds are not limited. | at once |

Unlimited memory, CPU or disk needs the permission `admin.servers.unlimited`.

The memory usage that Halvo shows is what the server uses without the file cache that the kernel frees first, as in Pterodactyl and Pelican. The limit covers both, so a server that reads and writes many files can have less headroom than the graph shows.

**Container limits** (**Container-Limits**) in the same section are for special cases. Empty fields follow the [container defaults of the node](nodes.md#container-defaults). A change applies at the next start.

- **Swap** comes on top of the memory, up to 1 TiB. 0, the default, turns it off, -1 allows unlimited swap.
- **More than 64 GiB** of memory or swap needs a daemon with protocol version 1.13. For an older one the panel answers 503 `feature_unavailable`.
- **Process limit** (**Prozesslimit**) counts processes and threads. Once set for a server, it can be changed but not removed.
- **Size of /tmp** (**Größe von /tmp**) and **Run programs from /tmp** (**Programme aus /tmp ausführen**): some plugins load native libraries from there, for example for SQLite, and fail without it.
- **Docker labels**, up to 32, for programs that read the labels of a container, such as a reverse proxy or monitoring. Names that start with `halvo.`, `com.docker.`, `io.containerd.` or `org.opencontainers.` are reserved.

## Administration on the page of a server

Open a server in the list. The sections for admins are marked **Admin** on its tabs.

| Tab | What you can do |
|---|---|
| **Settings** (**Einstellungen**) | Change the name, description, owner and external ID. A new owner ends every open session of the server. **Status and deletion** and **Transfer** are here too, see below. |
| **Network** (**Netzwerk**) | Add free ports of the node, choose the primary one, set the limit for the owner and force the outgoing IP address. A server can have up to 100 ports. |
| **Startup** (**Starteinstellungen**) | Change the egg (only while the server is offline), the Docker image, the variables and the network mode, skip the install scripts on later installs, and read and download the full output of the last install, the download of the image included. The output needs `admin.servers.install_log`. |
| **Startup**, section **Runtime** (**Laufzeitumgebung**) | [Crashes, restarts and time zone](#crashes-restarts-and-time-zone), and the IO weight, 10 to 1000 and 500 by default, which decides who goes first when the disk is busy; not every node supports it (`io_weight` in [`halvod doctor`](doctor.md#halvod-doctor)). |
| **Databases**, **Backups**, **Mounts** (**Datenbanken**, **Backups**, **Mounts**) | Set the limits, and assign [admin mounts](mounts-and-macvlan.md#admin-mounts). |

**Reinstall** (**Neu installieren**) runs the install script of the egg again. It deletes no files, but the script can overwrite some.

### A startup command of its own

A server uses a startup command of its egg. If the egg runs in shell mode, you can turn on **A command for this server only** (**Ein Befehl nur für diesen Server**) and enter a line; the preview shows it with the values of the server, secrets hidden. For other eggs the option is not shown. Eggs in shell mode need a node with protocol version 1.13.

### Crashes, restarts and time zone

These settings are under **Runtime** (**Laufzeitumgebung**) on the tab **Startup** and under **More settings** when you create a server.

- **Crash handling** (**Absturzbehandlung**): whether the server starts again after a crash, whether exit code 0 counts as one, the seconds between two crashes and the console lines Halvo repeats. Each of the four follows the [defaults of the node](nodes.md#server-defaults) until you set it for the server. Unless changed, a server starts again after a crash, and a second crash within 60 seconds ends that until someone starts it.
- **Start again after the node restarts** (**Nach einem Neustart des Knotens wieder starten**): on by default, and only for a server that was running before ([Reboot of a node](cold-boot.md)).
- **Time zone** (**Zeitzone**): the one of the node, or its own from the next start on ([Time zone of servers](configuration.md#time-zone-of-servers)).
- **OOM killer** (**OOM-Killer**) is shown for information only. The kernel always ends a server that reaches its memory limit, and that counts as a crash.

A node with a daemon before protocol version 1.13 cannot apply the seconds, the console lines, a time zone or a server that stays off after a restart of the node. These fields then say that the node needs an update. The other settings can be saved.

### Suspending and deleting

These actions are on the tab **Settings** under **Status and deletion** (**Status und Löschen**).

- **Suspend** (**Sperren**) stops the server and ends every open session. The owner and subusers can only look at it until you unsuspend it. Unsuspending does not start it.
- **Mark as installed** and **Mark as failed** (**Als installiert markieren**, **Als fehlgeschlagen markieren**) override the install state, for example when you repaired an installation by hand.
- **Delete** (**Löschen**) removes the server and its files on the node. **Keep the backups** (**Backups behalten**) keeps them as backups of a deleted server; admins can create a new server from them.
- **Force delete server** (**Löschen des Servers erzwingen**) releases the ports and subusers even if the node is offline. The panel keeps asking the node to remove the data. For a node that is gone for good, [decommission it](nodes.md#a-node-that-is-gone-for-good) instead.

## Power for many servers

The tab **Servers** of a node's page has **Power for all servers** (**Ein/Aus für alle Server**): start, stop, restart or kill every server of the node that the action applies to. You need the right on every one of them; otherwise no server gets the command.

From the panel host, for one or several nodes or for single servers:

```sh
sudo halvo node list
sudo halvo server power --node NODE_ID --action restart --all
sudo halvo server power --node NODE_ID --action stop SERVER_ID SERVER_ID
```

The command prints for each server whether the action was queued or refused, and ends with an error if one was refused. `sudo halvo node list --json` prints the node IDs for a script.

## Transfers

A transfer moves a server with its files to another node. Start one on the tab **Settings** of the server with **Move to another node** (**Auf anderen Knoten verschieben**), or move up to 100 servers at once with **Move servers** (**Server verschieben**) under **Management → Transfers** (**Verwaltung → Übertragungen**). You need the transfer permission on both nodes, and the target has to be online.

1. The server stops, and its node blocks further changes to the files.
2. The files are copied to the target node and checked there.
3. The panel switches the server to the target node and removes the files on the old one.

Until step 3 you can cancel. If the switch itself fails, the page offers **Revert to the source node** (**Auf den Quellknoten zurücksetzen**). After a failed or canceled transfer the server stays stopped on its old node, with all its files.

Before you start, choose:

- **Ports on the target node.** The panel takes as many free ports as the server has, or you choose them. The address of the server changes, so tell its players.
- **Backups.** Backups on a [backup gateway](backups.md#backup-targets) always move along, and so do locked ones. Choose which of the others on the disk of the node move; the rest is deleted with the old copy.
- **Start on the target node** (**Auf dem Zielknoten starten**), or leave the server stopped.

**Transfer log** (**Übertragungsprotokoll**) on the page of the server shows each step. How many transfers a node does at the same time is the setting [`transfers.concurrency`](settings.md#game-servers).

## Database hosts

Servers get MySQL databases on hosts that you add under **Infrastructure → Databases** (**Infrastruktur → Datenbanken**). Halvo does not install a database server. It works with MySQL 8.0 or newer and MariaDB 10.6 or newer.

1. Create an admin user on the database server that may create users and databases and grant rights.
2. Select **Add a database host** (**Datenbank-Host hinzufügen**) and enter the address, the port and that user.
3. Choose how the panel secures the connection. **Encrypted, certificate and host name checked** (**Verschlüsselt, Zertifikat und Hostname geprüft**) is the safest. For a certificate authority of your own, paste its certificate.
4. **Test** (**Testen**) shows whether the connection works and which version answers.

| Field | Meaning |
|---|---|
| **Allow private and loopback addresses** (**Private und Loopback-Adressen erlauben**) | Needed for a database server in your own network or on the panel host. |
| **Address for game servers** (**Adresse für Gameserver**) | The address that users see, if game servers reach the host under another one than the panel. |
| **Maximum databases** (**Maximale Datenbanken**) | Empty means no limit. 0 keeps the existing ones and allows no new ones. |
| **Nodes** (**Knoten**) | Only servers on these nodes use the host. With none chosen, all do. |
| **Container access** (**Container-Zugriff**) | Up to 16 entries of node, local IP address and port. Containers cannot reach the ports of their node; an entry opens the one port of a database server that runs on the node itself. |
| **Underscores in grants** (**Unterstriche in Grants**) | Choose **Literal** (**Wörtlich**) only if `partial_revokes` is on at the MySQL server. |

A host can be deleted once it has no databases. The tab **Orphaned databases** (**Verwaiste Datenbanken**) lists databases of deleted servers that Halvo could not remove, for example because the host was offline. **Retry cleanup** (**Bereinigung erneut versuchen**) tries again; **Forget** (**Vergessen**) removes only the entry and leaves the database on its host.

Whether users may create databases, and which host gets a new one, are [instance settings](settings.md#databases).

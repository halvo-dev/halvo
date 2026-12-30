# Nodes and quota modes

A node is a host that runs game servers in Docker under `halvod`. Add it in the panel, then install it with [`node.sh`](install.md#node). The node's page shows its checks (the same as [`halvod doctor`](doctor.md#halvod-doctor)), its quota mode, userland proxy and transparent huge pages state, and whether user namespaces are active.

## Adding a node

Nodes are under **Infrastructure → Nodes** (**Infrastruktur → Knoten**) in the sidebar. The page shows one card per node with its state (**Online**, **Offline** or **Waiting for enrollment**; German **Online**, **Offline**, **Wartet auf Registrierung**), CPU, memory and data disk use, the servers and ports on it, a CPU sparkline of the last hour and the last report. A tag filter narrows the list.

1. Select **Add a node** (**Knoten hinzufügen**) in the page header (or in the empty state on a panel without nodes). A dialog opens.
2. Enter a **Name** (1 to 64 characters, unique) and the **Public URL** (**Öffentliche URL**): the `https` address browsers use to reach the daemon, for example `https://node1.example.com:8443` (the daemon listens on port 8443 by default). Select **Create node** (**Knoten anlegen**).
3. The same dialog turns into **Enroll {name}** (**{name} registrieren**). It shows each of the following once; copy what you need before you close it:
   - **Panel certificate** (**Zertifikat des Panels**), only for a panel with a self-signed certificate: its SHA-256 fingerprint, which the commands pin with `--fingerprint`.
   - **New server** (**Neuer Server**): the `node.sh` install command for a fresh host (**Copy the install command**). It contains no token. On the panel's own host, add `--local` at the end.
   - **Enrollment token** (**Registrierungstoken**): paste it when the script asks. It works once and for one hour (**Copy the token**).
   - **If halvod is already installed** (**Wenn halvod bereits installiert ist**): the `halvod enroll` command (**Copy the enroll command**).
4. Run the command on the node ([Installation](install.md#node)). The dialog reports **Waiting for the node to connect…** and then **Connected** (**Verbunden**); **Done** (**Fertig**) closes it. A click beside the dialog does not close it while the commands are shown, so they are not lost by accident; **Close** or Esc does.

A lost or expired token is replaced with **New enrollment token** (**Neues Registrierungstoken**) on the node's card, which opens the same **Enroll {name}** dialog with a fresh token. From a shell, `halvo node token NODE_ID` does the same ([Installation](install.md#node)).

Node self-update is enabled by default. Add `--self-update disabled` to the `node.sh` command to turn off pre-staging and updates from the panel. The installer writes `HALVOD_SELF_UPDATE=disabled` into `/etc/halvo/halvod.env`. You can re-run the installer with `--panel URL --self-update enabled` or `--panel URL --self-update disabled` on an enrolled node without another token. The installer also installs the channel's current halvod; add `--version <installed>` (for example `--version 1.2.3`) to keep the installed version. In the existing env file it changes only the self-update setting, and an explicit `--self-update` always restarts the daemon, including when you retry after an interrupted run. A re-run without `--self-update` keeps the existing value. See [Updates](updates.md#a-node-with-self-update-turned-off) for manual package updates and offering an update again in the panel.

## The node page

Select a node's name on its card to open its page. Warnings, for example about soft disk limits, are at the top. The page has four tabs:

| Tab | Contents |
|---|---|
| **Overview** (**Übersicht**) | Live usage, the checks, what the servers have been given of the node, the CPU cores, technical details of the daemon and the host, [Docker storage](#docker-storage) and the [diagnostics bundle](#diagnostics-bundle) |
| **Ports** | The addresses and ports that servers can use, see [Ports](#ports), and the [macvlan pool](mounts-and-macvlan.md#turning-macvlan-on) |
| **Servers** (**Server**) | The servers on the node and [power for all of them](servers.md#power-for-many-servers) |
| **Settings** (**Einstellungen**) | Everything you can change, in the sections below |

| Section of the settings | Described under |
|---|---|
| **General** (**Allgemein**) | [General](#general) and [Changing the name or the address](#changing-the-name-or-the-address) |
| **Capacity** (**Kapazität**) | [Capacity](#capacity) |
| **Container defaults** (**Container-Standardwerte**) | [Container defaults](#container-defaults) and [MTU of the server network](#mtu-of-the-server-network) |
| **Server defaults** (**Server-Standardwerte**) | [Server defaults](#server-defaults) |
| **SFTP and uploads** (**SFTP und Uploads**) | [SFTP limits and key-only login](#sftp-limits-and-key-only-login) and [Upload limit](#upload-limit) |
| **Downloads from a URL** (**Downloads von einer URL**) | [Pulling files from a URL](#pulling-files-from-a-url) |
| **Daemon** | [Daemon settings](#daemon-settings) and [Behind a reverse proxy](#behind-a-reverse-proxy) |
| **Backups** | [Backup settings of a node](backups.md#backup-settings-of-a-node) |
| **Backup downloads** (**Backup-Downloads**) | [SHA-256 of a backup archive](backups.md#sha-256-of-a-backup-archive) |
| **Panel address** (**Adresse des Panels**) | [Panel and nodes on different host names](tls-and-domains.md#panel-and-nodes-on-different-host-names) |
| **Maintenance mode** (**Wartungsmodus**) | [Node maintenance mode](#node-maintenance-mode) |
| **Decommission node** (**Knoten stilllegen**), root admins only | [Moving or removing a node](#moving-or-removing-a-node) |

You need `admin.nodes.read` to see the page and `admin.nodes.manage` to change it.

### General

- **Description** (**Beschreibung**): up to 500 characters that only admins see, for example the location.
- **Public** (**Öffentlich**): automatic placement may put new servers on the node. When off, the node only gets the servers that an admin places on it. Existing servers stay.
- **SFTP alias** (**SFTP-Alias**): a host name that users see for SFTP instead of the node's address. Port and host key stay the same.
- **Tags**: up to 16, for example `eu-central` or `nvme`. They filter the list of nodes, and a new server can be placed on any node that carries the tags you choose.
- **Further addresses** (**Weitere Adressen**): addresses the node does not know itself, for example the public one behind NAT. The panel offers them when you create ports.

### Changing the name or the address

Under **General** (**Allgemein**), **Change name and address…** (**Name und Adresse ändern …**) changes the node's name and its public URL. The name needs `admin.nodes.manage` on this node. The address needs a root admin in sudo mode, and an API key cannot change it: browsers send the access of the users to their servers to this address.

Before you change the address, set it up on the node: the DNS record, the port and a certificate that is valid for the new host name ([TLS and domains](tls-and-domains.md#panel-and-nodes-on-different-host-names)). The panel does not change the node's certificate.

**Check and save** (**Prüfen und speichern**) asks the new address first. If this node answers there with a valid certificate, the address is saved. Otherwise the dialog says what it found, and **Save anyway** (**Trotzdem speichern**) saves the address all the same:

| What the dialog says | What it means |
|---|---|
| **The certificate is not valid for this address** (**Das Zertifikat gilt nicht für diese Adresse**) | This node answers, but its certificate names another host. Browsers refuse the console and the files. |
| **The certificate has expired** (**Das Zertifikat ist abgelaufen**) | This node answers, but browsers refuse its certificate. |
| **The certificate is not valid yet** (**Das Zertifikat ist noch nicht gültig**) | This node answers, but its certificate starts later. Check the date and time on the node. |
| **Another certificate answers at this address** (**Unter dieser Adresse antwortet ein anderes Zertifikat**) | Normal behind a proxy or a CDN with its own certificate. Otherwise another machine answers there: do not save. |
| **The panel gets no answer at this address** (**Das Panel erhält unter dieser Adresse keine Antwort**) | Wrong address, DNS or firewall, or the panel is in another network than the browsers. |
| **The panel cannot check this address** (**Das Panel kann diese Adresse nicht prüfen**) | The panel never connects to its own machine, to reserved addresses or without encryption. |
| **The panel does not know the node's certificate yet** (**Das Panel kennt das Zertifikat des Knotens noch nicht**) | The node has not connected since it was added. |
| **Browsers do not connect to an IPv6 address** (**Browser verbinden sich nicht mit einer IPv6-Adresse**) | The address is an IPv6 address such as `https://[2001:db8::5]:8443`. Create an AAAA record and use the host name. |

The panel refuses an address with an empty port (`https://node1.example.com:`) and a host that ends in a number but is not a plain IPv4 address (`3221225985`, `0xc0.0.2.1`), because browsers read them in another way. A node that already has such an address keeps it, but consoles and files do not open until you change it.

The panel refuses the address of another node, unless that node is decommissioned. It does not check this when you add a node, so a replacement can be added at the address of a dead machine. After a change, new consoles, uploads and downloads go to the new address, and transfers that are running end at the old one. A console that is open changes to the new address with its next access token, within 10 minutes. Pages that were open before ask for a reload.

The same from a shell is `sudo halvo node update --name NAME --public-url URL NODE_ID` (see [Configuration](configuration.md#running-halvo-commands-from-a-shell)). It refuses a name or an address of another node too, but does not check who answers at the address.

### Capacity

These values decide how many servers fit on a node. A change affects only new servers and increases; existing servers keep their limits.

| Setting | Meaning |
|---|---|
| **Disk overallocation (%)** (**Speicher-Überbuchung (%)**) | How far the disk limits of all servers together may exceed the disk. |
| **Memory overallocation (%)** (**Arbeitsspeicher-Überbuchung (%)**) | The same for memory. |
| **Memory reserve for the host** (**Arbeitsspeicher-Reserve für den Host**) | Memory that no server gets. |
| **CPU capacity (%)** (**CPU-Kapazität (%)**) | 100 is one logical core. Automatic placement stops at this capacity; 0 sets no limit. |
| **CPU overallocation (%)** (**CPU-Überbuchung (%)**) | How far the CPU limits of servers with shared cores may exceed the capacity. |
| **Reserved shared cores** (**Reservierte geteilte Kerne**) | Physical cores that servers with cores of their own can never take. |

### Container defaults

They count for every server without a value of its own ([Limits](servers.md#limits)) and apply at its next start.

| Setting | Default | Meaning |
|---|---|---|
| **Process limit per server** (**Prozesslimit pro Server**) | 512 | Processes and threads of one server. |
| **Size of /tmp** (**Größe von /tmp**) | 100 MiB | Temporary files, kept in memory. |
| **Run programs from /tmp** (**Programme aus /tmp ausführen**) | off | Some plugins need it for their native libraries. |
| **DNS servers** (**DNS-Server**) | empty | Up to 3. Empty uses those of Docker. |
| **Repair file ownership at every start** (**Dateibesitz bei jedem Start reparieren**) | off | Gives all files of a server back to its user before it starts. Large servers then start more slowly. |

**Console limits** (**Konsolenlimits**) apply at once. **Console lines per second** (**Konsolenzeilen pro Sekunde**, default 2000) drops output beyond this rate; short bursts may be twice as fast. **Console lines kept** (**Aufbewahrte Konsolenzeilen**, default 500) is how many earlier lines a user sees when the console opens.

These settings need a daemon with protocol version 1.11 or newer.

### Server defaults

What a server does after a crash and which network a new server gets. The crash settings count for every server without a value of its own ([Crashes, restarts and time zone](servers.md#crashes-restarts-and-time-zone)).

| Setting | Default | Meaning |
|---|---|---|
| **Restart after a crash** (**Neustart nach einem Absturz**) | on | When off, a server stays offline after a crash. |
| **Exit code 0 counts as a crash** (**Exit-Code 0 gilt als Absturz**) | on | A stop through Halvo is never a crash. |
| **Seconds between two crashes** (**Sekunden zwischen zwei Abstürzen**) | 60 | A second crash within this time ends the restarts until someone starts the server. 0: Halvo always restarts it, after a pause of up to 60 seconds. |
| **Console lines after a crash** (**Konsolenzeilen nach einem Absturz**) | 2 | How many of the last lines Halvo repeats in the console, 0 to 50. |
| **Network mode of new servers** (**Netzwerkmodus neuer Server**) | Docker network of the node | Existing servers keep theirs. The other modes are described in [Mounts and network modes](mounts-and-macvlan.md). |

The seconds and the lines need a daemon with protocol version 1.13. For an older one the fields show the values in force and say that the node needs an update; the other settings can be changed.

### MTU of the server network

The servers of a node share the Docker network `halvo`. It has Docker's default MTU, 1500 bytes unless Docker is configured otherwise. A node whose own connection carries less, for example through a VPN or a tunnel, needs a smaller one. Set it in **Container defaults** (**Container-Standardwerte**) under **MTU of the server network** (**MTU des Servernetzwerks**): 1280 to 65535. Leave the field empty for Docker's default.

A value needs a daemon with protocol version 1.13. For an older one the panel refuses it with 503 `feature_unavailable` and accepts only Docker's default. If you go back to an older daemon later, the panel keeps the value, no longer sends it and shows it as not applied. The network then keeps the MTU it has, and servers start as usual.

Docker cannot change the MTU of a network that exists, so `halvod` removes its network and creates it again with the new value:

- It does this by itself as soon as no server on the node uses the network, and otherwise leaves the network as it is. Running servers are not interrupted, and servers start as usual, with the former MTU until then.
- Check with `sudo halvod doctor`: the check `bridge_mtu` appears while the network has another MTU than the settings, and says what to do.
- To have the new value sooner, stop all servers of the node at a quiet time. `halvod` recreates the network within 10 seconds; then start the servers again.
- A server start or an install at that very moment waits. This takes less than a second; if Docker hangs, it ends with `network_unavailable` after 30 seconds, and you start it again.
- If Docker refuses the new value, `halvod` creates the network with the former one, or with Docker's default, and tries again every 10 minutes. `halvod doctor` names the reason.
- A host route over the subnets of the network, for example of a VPN that sends all traffic through its tunnel (OpenVPN `redirect-gateway def1`), keeps `halvod` from creating the network again, so it leaves the present one alone and servers go on with it. `halvod doctor` names the route. Take the VPN down at a quiet time with all servers of the node stopped; within 10 minutes `halvod` recreates the network, and the VPN can start again.
- `halvod` changes only a network that it created itself, and only for its MTU. For any other difference it refuses to start servers and leaves the network alone.

### Subnets of the server network

The network has the subnets `172.29.0.0/16` and `fd48:616c:766f::/64`. If another Docker network or a route of the host, for example of a VPN, is in one of them when `halvod` creates the network for the first time, it takes the next free range of its list instead:

- IPv4: `172.16.208.0/20`, `10.71.208.0/20`, `10.77.208.0/20`, `10.83.208.0/20`
- IPv6: `fd48:616c:766f:1::/64`, `fd48:616c:766f:2::/64`

The log and `sudo halvod doctor` (check `bridge_subnet`) then say which one it is. The node keeps it: a restart, another MTU and a network that somebody removed do not change it, also when the default is free again. `halvod` never moves a network that exists. If the network has another range of the list and you set none, the node keeps that one from then on.

To use a range of your own, set `HALVOD_BRIDGE_IPV4_SUBNET` or `HALVOD_BRIDGE_IPV6_SUBNET` and restart `halvod`. A node from the packages has its settings in `/etc/halvo/halvod.env`, one in a container in the environment of the container. A range that you set is used or refused, never replaced. If the network exists already, change it at a quiet time, because no server runs until you are done:

1. Stop all servers of the node.
2. Set the range and restart `halvod`. It refuses the present network, which has the former range.
3. Run `sudo docker network rm halvo`. `halvod` creates the network with your range within 10 seconds.
4. Start the servers again.

If no range is free, no server on the node starts, and the check `bridge_network` names what is in the way and the setting. The same holds if Docker refuses to create the network. `halvod` tries again every 10 seconds, so the node also goes on by itself when a VPN no longer routes every address. If Docker says that a range overlaps another network, `halvod` tries the next one.

An earlier version of `halvod` knows only the default. On a node with another range from the list it refuses the network and starts no server. Before you go back to such a version, note the range that `sudo halvod doctor` names in the check `bridge_subnet` and set it as a range of your own. Its message says to fix or remove the network; do not remove it, because the servers of the node use it. You can delete the setting after the next update: the node keeps its range.

### Daemon settings

Only a root admin can change the section **Daemon**. The node checks a change against its host and applies all of it or nothing; servers keep running. If it cannot reach the panel for five minutes afterwards, it goes back to the previous values. The section needs a daemon with protocol version 1.13.

| Setting | Default | Meaning |
|---|---|---|
| **Address for console and files** (**Adresse für Konsole und Dateien**) | `:8443` | Open the new port in the firewall before you change it. The old one stays open for 10 minutes. If the port changes, [change the address of the node](#changing-the-name-or-the-address) too. |
| **Address for SFTP** (**Adresse für SFTP**) | `:2022` | The same applies. |
| **Time zone of the servers** (**Zeitzone der Server**) | the host's | See [Time zone of servers](configuration.md#time-zone-of-servers). |
| **CPU burst** (**CPU-Burst**) | on | A server may use more than its limit for a moment, for example while it starts. |
| **Memory for installations** (**Arbeitsspeicher für Installationen**) | 1024 MiB | An installation gets at least this much, also if its server has less. |
| **Size of a console log file**, **Console log files per server** (**Größe eines Konsolenprotokolls**, **Konsolenprotokolle pro Server**) | 10 MiB, 3 files | How much console output Docker keeps for a server. |
| **Log level of the daemon** (**Protokollstufe des Daemons**) | `info` | `debug` writes much more. |
| **Largest download from a URL** (**Größter Download von einer URL**) | 10 GiB | The free disk limit of the server counts as well. |
| **Time limit of a download from a URL** (**Zeitlimit für einen Download von einer URL**) | 3600 seconds | A download that takes longer is canceled. |
| **Directories the file search skips** (**Verzeichnisse, die die Dateisuche überspringt**) | `node_modules`, `.git`, `cache`, `logs` | Up to 32 names. |
| **Disk measurement every** (**Speichermessung alle**) | 60 seconds | Without hard quotas, a shorter time finds a full server sooner and reads the disk more ([Quota modes](#quota-modes)). |

The section also has [Proxies and browser access](#behind-a-reverse-proxy) and a list of all values in force. A value with a lock is set on the node, in `halvod.env` or as a flag. Change it there and restart the daemon ([Daemon flags](configuration.md#daemon-flags)).

### Docker storage

**Docker storage** (**Docker-Speicher**) on the overview shows how much space images, containers and the build cache use. **Remove unused images** (**Ungenutzte Images entfernen**) first shows which images it would remove: those from the allowed prefixes that no server and no container uses. Images of other software stay. If a server needs a removed image later, the node downloads it again. On the node, `sudo halvod maintenance image-prune --dry-run` shows the same, and without `--dry-run` it removes them; the command leaves images without a name alone.

### Diagnostics bundle

**Collect a diagnostics bundle** (**Diagnosepaket zusammenstellen**) puts the versions, the checks, the settings in force, the list of containers and, if you want, the end of the daemon log into one text file for a support request. Passwords, tokens, keys and paths are always blacked out; the panel URL and the addresses of the node are too, unless you include them. The panel sends the file nowhere and keeps it for one hour. Names of images stay readable, so read the text before you share it.

## Ports

Servers can only use ports that you have created on their node. Open the tab **Ports** and select **Create ports** (**Ports anlegen**):

- **Address, CIDR or hostname** (**Adresse, CIDR oder Hostname**), for example `203.0.113.5`, `203.0.113.0/28` or `play.example.com`. Networks can be as large as `/25` for IPv4 and `/121` for IPv6. `0.0.0.0` listens on every address; for one port you can use either that or single addresses, not both.
- **Ports**: single ones and ranges from 1024 to 65535, for example `25565, 25570-25580`. A range has at most 1000 ports, and you can enter 64 of them.
- An optional **Alias** that users see next to the address.

The menu of a port changes its alias and your notes. **Show the port in the address** (**Port in der Adresse anzeigen**) can be turned off if players join by name only, for example with an SRV record. A **Locked** (**Gesperrt**) port can only be removed from its server by an admin. Only free ports can be deleted.

**Change address** (**Adresse ändern**) moves all free ports of an address to another one, after a preview. It moves all of them or none.

**Automatic range for owners** (**Automatischer Bereich für Besitzer**): with a range of up to 10,000 ports, owners can add ports to their servers themselves, up to the [limit of the server](servers.md#limits). Halvo creates the port if it does not exist yet.

## Server usage history

The panel stores the CPU, memory, disk and network usage of each server for the last 24 hours, one row per minute, also when nobody has the page of the server open. CPU and network keep the highest value of the minute, memory and disk the last one. A minute without a report stays empty, for example while the server is stopped or the node is offline.

The memory of a server is what it uses without the file cache the kernel frees first (`memory.current` minus `inactive_file`); the limit still covers both.

A server that runs all day needs about 0.3 to 0.5 MiB for this in PostgreSQL. For 1000 servers, plan with 300 to 500 MiB. Older rows are removed by the regular maintenance of the panel. There is nothing to configure.

The API has the same data: `GET /api/client/servers/{server_id}/resources/history?range=1h` (or `6h`, `24h`) for users who may read the console, and the same path under `/api/application` with `admin.servers.read`.

## Data directory

| Path | Owner and mode | Contents |
|---|---|---|
| `/var/lib/halvod` | `root 0700` | the state root: `daemon.db` with `store-enrollment.json`, the node identity (`node.json`, `node.key`), install scripts, node-local backups (`backups/`), install logs, the self-update state, the ACME cache (SPEC-0012 D53) |
| `/var/lib/halvod/servers` | created by `halvod` | one directory per server (`--servers-dir`, `HALVOD_SERVERS_DIR`) |
| `/etc/halvo/halvod.env` | `root 0600` | the daemon settings ([Configuration](configuration.md)) |
| `/etc/halvo/halvod-tls/` | `root 0700` | the self-signed data-path certificate, if `node.sh` made one |

The panel keeps its own `/var/lib/halvo`, so one host can run the panel and a node. `halvod` never changes the mode or owner of a directory it did not create. It refuses a group- or world-writable state or servers directory, or a parent it would create one in, and names it; fix it with `chown root` and `chmod go-w`. Any of these directories may be a [symlink to another disk](configuration.md#directories-behind-a-symlink).

**The state of `daemon.db` belongs to one enrollment of the node**, and `store-enrollment.json` says to which one. After a [new enrollment](disaster-recovery.md#reconnect-the-nodes) the next start of `halvod` drops what the panel had not confirmed yet and takes the revocations from the panel again; servers and files stay. With `node.json` and `node.key` of an earlier enrollment, for example from a backup, `halvod` does not start and changes nothing: put the current files back, or enroll the node again. This does not hold for an enrollment with which only `halvod` 1.0.0-beta.1 has run: the file never names it. With the files of such an enrollment `halvod` starts and drops this state as after a new enrollment, and later it refuses the current files. Then only a new enrollment helps. If you copy the state root, copy it as a whole, never `daemon.db` alone, and let only one machine run with it. `halvod` also refuses to start while another one runs with the same directory. `halvod doctor` and `halvod maintenance` may run beside it.

The servers directory must be on a **case-sensitive** filesystem (server files may differ only in case); `node.sh` refuses a case-insensitive one. A separate filesystem for `/var/lib/docker` is recommended, not required (`halvod doctor` check `docker_data_root`). With Docker's containerd image store, images and container layers are in the directory of containerd instead, usually `/var/lib/containerd`, and the recommendation is for that one as well. `halvod` finds out which one it is and checks the free space there before it pulls an image (`halvod doctor` check `image_storage`).

## Quota modes

At every start the daemon probes whether the filesystem of the servers directory enforces project quotas, and reports one of three modes (SPEC-0004 D3):

| Mode | When | Disk limits |
|---|---|---|
| `project_quota` | project quotas enforced **and** Docker userns-remap on | hard: the kernel bounds every write, tenants cannot change project IDs. The node page says **Hard disk quotas active** (**Harte Speicherquoten aktiv**) under **Host**. |
| `project_quota_without_userns` | project quotas enforced, userns-remap off | the kernel limit applies, but a container process may move its own files out of its project. The daemon re-assigns the whole tree at every start (bounded by `--repair-max-entries` and `--repair-max-duration`) and measures usage as a second layer. Not called hard. |
| `measured` | no project quotas (for example ext4 without the `project` feature) | the daemon scans each running server every `--disk-check-interval` (default 60 s) and before every start: at 95 % the disk state is `warning`, above 100 % the server is stopped. Until the next scan a container can fill the filesystem. |

The one-command path works in every mode; the warnings stay visible in `halvod doctor` and on the node page until you fix them.

**The probe has a 30 s bound per write.** On XFS the probe makes a 2 MiB control write and then a write limited to 1 MiB; ext4 only the limited one. Each write syncs every 4 KiB and must finish within 30 seconds. On a very slow or busy data disk (shared storage, heavy writeback) a write can exceed that bound; the probe is stopped and the node starts in `measured` mode. The daemon logs one warning, `disk quota probe not enforced; the node uses measured disk limits`, whose `reason` names the cause (`probe write exceeded the 30s bound (slow or busy data disk): quota probe write timed out` for the bound). The mode is decided at start only: when the disk is idle again, restart `halvod` (or run `sudo halvod doctor --probe` to test first).

**The panel shows soft limits.** A node in `measured` mode shows the warning **Disk limits are only measured, not enforced** (**Speicherlimits nur gemessen, nicht hart durchgesetzt**) at the top of its page and on its card in the node list; `project_quota_without_userns` shows **Disk limits are not fully enforced** (**Speicherlimits nicht vollständig durchgesetzt**). **Why and how to fix this** (**Ursache und Abhilfe**) opens the cause and the fix with a link to the next section.

### Getting hard quotas

Use a dedicated XFS volume mounted with `prjquota` at the servers directory, **before the first server is created** (mounting over a directory with servers hides their files). `node.sh` prints these commands and never runs them:

```sh
sudo mkfs.xfs /dev/<device>
echo '/dev/<device> /var/lib/halvod/servers xfs prjquota,nosuid,nodev 0 2' | sudo tee -a /etc/fstab
sudo mkdir -p -- '/var/lib/halvod/servers' && sudo mount '/var/lib/halvod/servers' && sudo chown 0:0 -- '/var/lib/halvod/servers' && sudo chmod 0700 -- '/var/lib/halvod/servers' && sudo systemctl restart halvod
```

An ext4 filesystem works too once it has the `project` feature (`tune2fs -O project,quota` on the **unmounted** filesystem) and is mounted with `prjquota`. Then confirm with `sudo halvod doctor --probe`: the `disk_quota` check runs the enforcement probe and must report `ok` (`project_quota`).

The probe uses the highest ID of `--project-id-range` (default `1000000-1999999`). If that ID is already used on the filesystem, the probe is skipped, the mode is `measured` and `disk_quota` fails with "probe project ID in use": choose another range.

## User namespaces (userns-remap)

With userns-remap, root in a container is an unprivileged user on the host, which blunts container escapes such as the runc vulnerabilities of 2025 (ADR-0028, threat T-C01).

- **Fresh Docker** (installed by `node.sh`): `halvod setup-docker --fresh-install` turns userns-remap on (`"userns-remap": "default"`, user `dockremap`) and the userland proxy off before Docker's first container.
- **Existing Docker**: Halvo changes nothing. `halvod doctor` reports `project_quota_without_userns` (or `measured`) and recommends it. `sudo halvod setup-docker` without `--fresh-install` only prints the `daemon.json` it would write.

Turning userns-remap on for an existing Docker affects every container on that Docker daemon (Docker keeps a separate image and container store per mapping) and the ownership of existing server files. Do it only on a node without servers, for example after moving them away with a transfer, then add the keys to `/etc/docker/daemon.json`, restart Docker and `halvod`, and check `halvod doctor`. Images that need real host root do not run on such a node; normal game server images do not need it.

The remap user is `--userns-remap-user` (default `dockremap`, from `/etc/subuid` and `/etc/subgid`).

## Node maintenance mode

Maintenance mode takes a node out of normal use while you work on it (SPEC-0014 D70, D73). Turn it on in the node's settings under **Maintenance mode** (**Wartungsmodus**) with **Turn on maintenance mode** (**Wartungsmodus einschalten**), or with:

```sh
sudo halvo node update --maintenance on NODE_ID
sudo halvo node update --maintenance off NODE_ID
```

While it is on:

- every client request for a server on that node (power, console, files, SFTP logins, backups, schedules firing) is refused with 409 `node_maintenance`, **for root admins too**;
- client changes that only touch panel state and reach the node later (ports, mounts, startup, settings) are still allowed;
- the application API and the `halvo` CLI keep working, so admins can change settings;
- new servers are not placed on the node;
- sessions opened before the switch end at their token expiry (at most 10 minutes), and commands queued before it still run;
- a refused SFTP login does not count toward the login lockout.

Running servers keep running. Panel maintenance during an update is a different thing ([Updates](updates.md#maintenance-mode)).

## Node versions

The panel accepts nodes on its own NodeLink version and the minor ones before it down to v1.10, so you can update the panel first and the nodes afterwards ([Updates](updates.md#node-updates)). When a node or the panel goes back to an older version, see [Back to a version without NodeLink v1.13](updates.md#back-to-a-version-without-nodelink-v113). A node on one of the older minors shows **Previous version, still supported** (**Vorherige Version, weiter unterstützt**) on the **Updates** page, and its servers' pages say **Node outdated: denylist, crash policy and IO weight are not applied** (**Knoten veraltet: Sperrliste, Absturzrichtlinie und IO-Gewicht werden nicht angewendet**): features of the newer contract (for example the file denylist, crash policy and IO weight) are not applied to its servers until it is updated. Older nodes show **Outdated** (**Veraltet**), are refused and show the `node.sh` re-run command.

## Remote settings

The panel sends the settings of a node to its daemon. `--no-remote-settings` (`HALVOD_NO_REMOTE_SETTINGS=true`) keeps the operator-tunable ones (capacity, backup limits, macvlan pool, container defaults, daemon settings) at the node's local values; the panel then answers changes to them with 409 `remote_settings_disabled`, and `halvod doctor` lists the locked fields (`remote_settings`). Security-relevant settings (database host protection, protected addresses, SFTP read-only, the SFTP limits and key-only login) are always applied, also with this switch.

## SFTP limits and key-only login

These limits are in the section **SFTP and uploads** (**SFTP und Uploads**) of the node's settings. A node applies a change at once, without a restart, and keeps it across restarts.

- **SFTP sessions per user and server** (**SFTP-Sitzungen je Benutzer und Server**): 1 to 128, default 4. How many SFTP connections one user can keep open to one server. Transfer programs open one per parallel transfer; raise the value if users see refused connections. One user can reach the limit from a single address; without a higher value here an address holds at most 32 sessions on the node. A node holds at most 512 sessions, so at the highest value one user can take a quarter of them with a single server.
- **SFTP logins in progress per IP address** (**Laufende SFTP-Anmeldungen je IP-Adresse**): 1 to 256, default 8. Connections that have not logged in yet, per IPv4 address or IPv6 /64. Raise it if many users share one address, for example behind the NAT of an office. A node holds at most 256 such connections; when it is full, a new one closes the oldest of the address that holds the most.
- **SFTP with SSH keys only** (**SFTP nur mit SSH-Schlüsseln**): the node refuses password logins for every account, administrators included, and does not send a password to the panel. The panel refuses passwords for this node as well, in case an older `halvod` that does not know the setting asks. Users need an SSH key in their account.

A lower limit or key-only login applies to new connections. Open sessions stay open, also those that began with a password. To end them, suspend the server, change the user's password or restart `halvod`.

SFTP clients can set permissions, modification times (`sftp put -p`, "preserve timestamp" in WinSCP and FileZilla) and the size of files. Owners cannot be changed. A write that exceeds the disk limit of the server ends with status 15, `quota exceeded`; a node without free space above its reserve answers `disk reserve exceeded`. Changing the size writes a new copy of the file, so making a file smaller also needs free disk limit for the part that stays; a server copies one file at a time in this way. A second change of a size meanwhile fails with `another file of this server is being copied, try again later`.

`scp` of OpenSSH 9.0 and later uses SFTP and works for new and existing files. A program that opens an existing file without emptying it and writes from its start keeps the part it did not overwrite; that part is copied when the file is closed, waits up to 20 seconds for another copy of the same server, and needs free disk limit. If another file took the name during such an upload, the upload fails and the new file stays. OpenSSH has no text for status 15, so `scp` and `sftp` show a full disk limit as `Unknown status`.

Clients can create and read symbolic links (`ln -s` in `sftp`). The target must be an existing file or folder of the same server that is reached without another link; the link is stored with a relative path. Halvo itself does not follow links: a link can be listed, read and deleted, but not opened, renamed or replaced through SFTP or the file manager.

## Upload limit

The section **SFTP and uploads** (**SFTP und Uploads**) also has **Upload limit per file** (**Upload-Limit je Datei**): the largest file, in MiB, that a user can upload in the file manager. The default 0 sets no limit; the disk limit of the server and the reserve of the node always count. The node refuses a larger file before it reads or reserves anything, also for administrators and API clients, and also when someone saves a file in the editor. The browser refuses it before it sends anything. A change applies to the next upload.

The limit does not count for SFTP and scp, for files that are pulled from a URL (`--pull-max-bytes` limits those) and for unpacking an archive. Users can bring in a large world by SFTP.

## Behind a reverse proxy

Browsers connect to a node directly for the console and the files. If a reverse proxy or a CDN stands in front of the node's data path (port `8443` by default), the node sees the address of the proxy as the client, and the limits per address then count all visitors as one. A root admin sets three values for the node under **Proxies and browser access** (**Proxys und Browserzugriff**). They have no flag, apply to the next request and need no restart:

- **Trusted proxies** (**Vertrauenswürdige Proxys**): the proxies that connect to the node, up to 64 addresses or networks such as `198.51.100.10/32`. Only a connection from one of them may name the client in `X-Forwarded-For`. The node reads that header from right to left and takes the first address that is not a trusted proxy. From any other address it ignores the header.
- **Provider in front of the node** (**Anbieter vor dem Knoten**): for a proxy of your own that has Cloudflare in front of it. With **Cloudflare**, the node takes the client from `CF-Connecting-IP` when the hop in front of your trusted proxies is a Cloudflare address. It does not make the node trust Cloudflare's own connections ([Cloudflare](#cloudflare)).
- **Additional browser addresses** (**Weitere Browseradressen**): up to 16 addresses such as `https://games.example.com` whose pages may use the console and the files next to the panel, with a token of the panel. They get no cookies, so download sessions and backup downloads work only from the panel. A path, a wildcard or `http://` is refused.

The client address is what the limits per address count, for example for a console without a token or the form of a download, and what the activity shows. The log has both, `client_ip` and `peer_ip`. The limits per user and per token stay as they are, whatever the proxy sends.

- List the single addresses of proxies you control, not a whole private network such as `10.0.0.0/8`. Whoever connects from an address in the list can name any client address. In a private network that includes the game servers on your other nodes: they could get past the limits per address and put false addresses into the activity.
- The proxy must send exactly one `X-Forwarded-For` header with addresses only, at most 20 entries and 2048 bytes. Otherwise the node answers 400 `bad_request`, and its log names the proxy at most once a minute.
- SFTP does not go through an HTTP proxy and always uses the address of the connection.

### Connections of a proxy

The node counts open connections by the address that connects, before it can read a header. All visitors behind one proxy therefore share the connections of that proxy, and each open console uses one.

| Who connects | Open connections at most |
|---|---|
| any address (IPv6: a /64 network) | 1 % of the node's HTTP connections, but at least 64 |
| each address in **Trusted proxies** | half of the node's HTTP connections, but at least 64 |

- The node's HTTP connections are 40 % of the open files that `halvod` may have. `sudo halvod doctor` shows both numbers in `connection_limits`. With 524288 open files, these are 209715 connections: 2097 for an address and 104857 for a trusted proxy. With 1024 open files, they are 409, 64 and 204.
- When an address or a proxy has used up its share, a new connection takes the place of the one that has been without a request for the longest time. If every one of them is serving a request, such as an open console, the node closes the new connection at once and without an answer. A proxy then usually reports 502 to the visitor. Other addresses are not affected.
- When all HTTP connections of the node are in use, the node closes those without traffic for 10 seconds. A console, an upload or a download of a user stays, and so does a transfer from another node. A new connection waits up to one second for a free place and then gets 503.
- If one proxy needs more, raise the limit: run `sudo systemctl edit halvod.service`, add `LimitNOFILE=` with a larger number below `[Service]` (up to 1048576 counts), and restart the service. Let the proxy reuse its connections to the node as well.
- Do not set `LimitNOFILE=` below 24000. An address then has fewer connections than one user may have requests at a time, and a single user can use them up for everybody behind the same address, such as the panel.
- A change of the trusted proxies applies to new connections. Open ones stay open.

### Cloudflare

Which addresses belong in **Trusted proxies** depends on who connects to the node:

| Setup | Trusted proxies | Provider in front of the node |
|---|---|---|
| visitor → Cloudflare → node | Cloudflare's networks | makes no difference |
| visitor → Cloudflare → your proxy → node | only the address of your proxy | **Cloudflare** |

Without Cloudflare's networks in the first setup, the node sees every visitor as Cloudflare, whatever the provider says.

Cloudflare publishes the current list on its page `www.cloudflare.com/ips`, as plain text at `www.cloudflare.com/ips-v4` and `www.cloudflare.com/ips-v6`. Halvo does not update your entries, so compare them with that list from time to time.

All customers of Cloudflare share these networks. Somebody who knows the address of the node can connect to it from a Cloudflare Worker and choose the client address. This gets nobody in without a token of the panel, and the limits per token still hold, but the limits per address and the addresses in the activity are then only as good as that. The second setup avoids it if your proxy accepts connections only from your own Cloudflare zone, for example with Authenticated Origin Pulls and a certificate of your own.

## Archives

In the file manager, users can unpack and create archives. The node does the work, inside the disk limit of the server.

- **Unpack** `zip`, `tar`, `tar.gz`, `tar.bz2`, `tar.xz`, `tar.zst`, `7z` and `rar`, and single files that are packed as `.gz`, `.bz2`, `.xz` or `.zst`.
- **Create** `tar.gz`, `zip`, `tar.bz2` and `tar.xz`.
- **Limits** for one archive: 100,000 entries, 64 GiB unpacked, 250 times the size of the archive, and 60 minutes. They are fixed.
- Archives with a password and archives in several volumes are refused.

The node unpacks `7z` and `rar` in a separate process without access to the network or to files. It has at most 512 MiB of memory, and a node runs two of them at the same time. If a node cannot start this process, it refuses both formats with `host_requirement_failed` and writes the reason to its log (`journalctl -u halvod.service`). The other formats keep working.

## Limits for file requests

A node runs only so many uploads and downloads at a time. These limits are fixed:

| At a time | One server | One user | Whole node |
|---|---|---|---|
| uploads and copies | 4 | 16 | 32 |
| downloads of files and of finished backup archives | 8 | 32 | 64 |
| backup archives that the node builds or streams for a download | 2 | 2 | 4 |
| downloads as an archive | 1 | 1 | 2 |
| file requests of any kind | – | 64 | – |

- A user counts over all servers, browsers and addresses on that node, also through an API client.
- The next request gets 429 `rate_limited`. It works again as soon as one of the others has ended.
- For the download of a backup the node first builds its archive as a file. If it cannot, for example for lack of room, it streams the archive. A build that the user cancels goes on and keeps its place only for the server, not for the user and the node.
- An upload that sends nothing for 30 seconds ends by itself.
- SFTP has limits of its own.

## Pulling files from a URL

Users can let the node download a file into a server from a URL.

- **Public https targets only** by default: plain `http://` URLs are refused with 422 `pull_target_forbidden`, as are private, loopback and link-local targets and the node's own ports. TLS is verified, and every redirect is checked again (SPEC-0014 D76, D78).
- Limits: `--pull-timeout` (default 1 h), 60 s without bytes, and the smaller of the server's free quota and `--pull-max-bytes` (default 10 GiB).
- Off for the whole instance with the setting `files.pull_enabled`, or on one node with `--no-remote-download`; then pulls answer 409 `pull_disabled`.

### A mirror in your own network

Three settings open more, for the whole node. An admin who may manage the node sets them on the node page under **Downloads from a URL** (**Downloads von einer URL**). They need no restart:

- **Private addresses allowed for downloads** (**Für Downloads erlaubte private Adressen**) lists the private targets that pulls may reach, each with its ports. An address is a single address, a range (IPv4 from `/8`, IPv6 from `/48`) or a DNS name without a wildcard; up to 32 entries with up to 16 ports each. Addresses must be private: RFC 1918, RFC 6598 (carrier-grade NAT, Tailscale) or IPv6 `fc00::/7`. The page names the entry that the panel refuses.
- An entry with an address or a prefix counts for URLs that contain the address. For a URL with a name, list that name. All its addresses must then be private.
- **Downloads over http://** (**Downloads über http://**) allows `http://`: only if every target on the way, redirects included, is in the list, or also for public targets. Anybody on the way can change a file that comes over `http://`. A redirect from `https://` to `http://` is always refused.
- **Redirects per download** (**Weiterleitungen pro Download**) is the number of redirects a pull follows, from 0 to 10.

**Every tenant of the node reaches what you list.** List single addresses and ports instead of whole networks, and nothing that trusts its network instead of asking for a password.

Some addresses stay refused whatever the list says:

- loopback, link-local and metadata addresses,
- every address on an interface of the node, on every port,
- the addresses that the name of the panel has on the node,
- the protected addresses of the node settings,
- the networks of Docker with all containers. With a macvlan pool, this is the whole subnet of the pool, so a mirror cannot be in it.

The node looks up the address of the panel at the start of such a pull, and its interfaces and Docker networks again before every hop. If the panel or Docker does not answer, the pull ends with `pull_disabled`. If the panel is behind a CDN, other sites on the same addresses of the CDN are refused too while the list or `http://` is in use.

**The node does not know every address that leads to it or to the panel.** It cannot refuse these:

- its own public address, if it is behind NAT or a load balancer,
- further addresses of the panel, for example a private one while the name of the panel has the public one,
- other addresses that no interface has, for example one that a router forwards to the node.

A private one of these is reachable only if the list covers it, so list single addresses and ports instead of broad ranges. A public one is reachable over `https://` like any other public address, and over `http://` too if you allow that for public targets, so allow `http://` only for the addresses in the list if your mirror is one of them.

**Every tenant can find out which of the listed targets answer.** A pull from a target that answers ends differently from one that does not. A range with a port is therefore a way to search that range for this port.

The node applies the values of the panel from daemon protocol version 1.13 on. For an older node, the panel saves only the default values and refuses everything else with `feature_unavailable`. If a node with stored values goes back to an older version, it does not apply them, and the page says so at each of them.

The same settings are flags of `halvod run`. Set them in `halvod.env` and restart `halvod`:

```bash
HALVOD_PULL_PRIVATE_ALLOWLIST="10.0.0.5 443,mirror.lan 443,192.168.20.0/24 8443"
HALVOD_PULL_PLAIN_HTTP=off
HALVOD_PULL_MAX_REDIRECTS=5
```

A flag wins over the panel: the page then shows the field as locked, and a change answers 409 `remote_settings_disabled`. `--pull-private-allowlist` takes each target as `HOST PORT`; repeat a host for a second port. `none` is an empty list that the panel cannot change; an empty value counts as not set, so the list of the panel applies. The value needs quotes in `halvod.env`, because it has spaces. `--pull-plain-http` is `off`, `private` (only targets in the list) or `all`.

## The size limit of the file editor

The editor in the browser opens and saves files up to 4 MiB. Change the limit under **Settings → Game servers** (**Einstellungen → Gameserver**), **Maximum file editor size (bytes)** (`files.editor_max_bytes`, 1 byte to 16 MiB). Uploads, downloads and SFTP have their own limits and do not follow it.

- A connected node gets a new value at once, any other node when it connects again. Reload an open file page to use it there.
- A node whose version does not know the setting keeps 4 MiB, and so does the editor for its servers.
- A node answers at most 8 editor reads at a time for one server, 32 for one user and 64 in all. Further ones get 429 `rate_limited`.

## Moving or removing a node

Servers move between nodes with a transfer: one server on its own page, or several at once under **Management → Transfers** (**Verwaltung → Übertragungen**), see [Transfers](servers.md#transfers). The target needs the same free memory, disk and CPU cores as for a new server of that size. While a node has not yet answered a change of the server's limits, either the old or the new limits can end up applying, so the target needs room for both; what is not needed is free again after the answer. To retire a node, transfer or delete its servers, then [uninstall](uninstall.md#node) `halvod` and delete the node in the panel.

After the last byte the target node still has work to do: it checks the copy, puts a backup repository of the source node in place and tests it. With a large repository on a slow disk this takes minutes, and the transfer waits for it. An attempt that gets no answer at all ends at the latest 30 minutes after the start of the copy; with more data this limit grows, up to 24 hours. The panel makes up to four attempts. **Cancel transfer** (**Übertragung abbrechen**) in the same section ends the wait at once.

Deleting a node (**Delete node…** (**Knoten löschen …**) in the section **Decommission node** of the node's settings, or `DELETE /api/application/nodes/{node_id}`) needs a root admin in sudo mode. The panel refuses it while the node is online and not decommissioned, while any server (including a force-deleted one still waiting for the node) is on it, while one of its transfers is not finished, while a backup repository is still bound to it, or while a database host is restricted to this node alone (change the host's nodes first). Deleting removes the node's ports, its bindings to mounts (a mount restricted to this node alone is deleted with it, because an empty node list would make it apply to every node) and its backup-target binding.

### A node that is gone for good

When a node's host is lost permanently (disk or hardware failure, deleted VM), its servers cannot be deleted normally because the node never confirms. Use **Decommission node…** (**Knoten stilllegen …**) on the node page instead (root admin, sudo mode, type the node name):

1. Make sure the node is really gone and its daemon is stopped. The panel refuses while the node is online.
2. Decommission it. In one step the panel locks the node out (a daemon that comes back is refused and must be enrolled again with a new token), ends its transfers, deletes all of its servers in the panel (owners and subusers lose access at once, game databases become orphans you can clean up under **Infrastructure → Databases → Orphaned databases** (**Verwaiste Datenbanken**)) and forgets every backup stored on the node itself, which is lost with the host.
3. Gateway backups (disk or S3 behind the backup gateway) are kept unless you clear **Keep the gateway backups** (**Gateway-Backups behalten**). Bring them back as described in [Recovering from a lost node](#recovering-from-a-lost-node).
4. Delete the node once nothing is left on it. If backup repositories are still bound to it, move them to another node, or delete their backups first.

Owners whose servers were removed this way can delete their accounts again. Decommissioning can be repeated safely; a server whose deletion still waits for another node's transfer cleanup is removed as soon as that node answers.

A server that had already moved to another node stays. If the lost node never confirmed a change of this server's limits, the decommission ends that change as lost (`command_lost`): the server keeps its present limits, what the change had reserved is free, and you can change the limits again. While a transfer of the server is still running, the change stays open. Decommission the node once more (**Decommission again…**, **Erneut stilllegen …**) when the transfer has ended.

### Recovering from a lost node

Backups on the node itself (node-local target) are lost with the host. Backups on a backup gateway (disk or S3) are not: they live on the gateway, and the panel only binds each repository to the node that may use it. To restore them on another node, move the repository there first:

1. Make sure the repository's node is lost: it is decommissioned, or it has not been seen for at least **24 hours**. A node that was seen more recently still holds the repository; restore its backups there instead.
2. The repository must belong to a deleted server (an orphaned repository). A decommission makes all of them orphans; for a node you do not want to decommission, delete its servers with **Keep the backups** (**Backups behalten**, in the section **Status and deletion** (**Status und Löschen**) of the server) first. A repository that still belongs to a server moves only with the server's transfer.
3. Move it, as a root admin in sudo mode: on the page of the decommissioned node under **Gateway backups of this node** (**Gateway-Backups dieses Knotens**), or in **Backups → All backups**, where the row of such a backup says **The node of this backup is lost.**, choose **Move to another node…** (**Auf anderen Knoten verschieben …**) and pick a node that is not decommissioned (API: `POST /api/application/backup-repositories/{repository_id}/move` with `{"node_id": "…"}`, session only).
4. In the same step the repository gets a new gateway password for the new node; once the gateway has reloaded, the old node's password no longer works, so a daemon that comes back cannot write to it. Nothing is copied. The audit log (**Audit log**, **Auditprotokoll**) records `admin:backup-repository.move`.
5. Choose **Create a server from it** (**Server daraus anlegen**) in the actions menu of one of its backups with the new node, or restore a backup into a server on that node. Until the gateway has confirmed the new password, the restore waits.

The panel refuses the move with a conflict for a node-local repository, a repository that belongs to a server, a node seen within the last 24 hours, the repository's own node or a decommissioned destination, and with "busy" while an operation on the repository has not provably ended. If you cannot reach the panel at all, the offline recovery with the recovery words still works (see [Backups and recovery](backups.md#drill-2-offline-recovery-without-the-panel)).

# Eggs

Halvo accepts community eggs in PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2 and PLCN_v3 format as JSON or YAML. Native `halvo.egg/v1` definitions use JSON. Review the translated definition and its issues in the import preview before confirming it.

## Hytale sign-in

An egg with the feature `hytale_oauth` tells the console when the server waits for a Hytale account. The import, the egg editor and every export keep the feature. A server of such an egg needs a node with NodeLink v1.13 or newer: on an older node the panel refuses to create, start or transfer it with `feature_unavailable`. If your nodes are older, remove the feature from the egg; the server then runs without the notice.

## File denylists

Some community exporters serialize a filtered `file_denylist` as an object with gaps in its numeric keys. Halvo imports these entries in numeric key order. For example, `{"10":"c","0":"a","2":"b"}` becomes `["a","b","c"]`. Each key must be a decimal integer that fits in an int, without a sign or leading zeros except `0`. Empty objects become empty lists.

The preview adds one informational `field_ignored` issue for each converted non-empty object: the numeric keys are replaced by array positions. Empty objects produce no denylist issue. Invalid entries are dropped with a `field_invalid` warning. Their issue pointers retain the original key, such as `/file_denylist/10`. Halvo keeps up to 128 valid entries, each at most 255 bytes long; entries must be non-empty strings without NUL or control characters. Further valid entries produce a `limit_exceeded` warning.

An object with any non-canonical key is dropped as a whole with `field_invalid`. Duplicate keys in JSON or YAML reject the entire source with `egg_source_invalid`. Native `halvo.egg/v1` definitions require a denylist array.

## Eggs that build on another egg

In Pterodactyl and Pelican an egg can take its configuration or its install script from another egg, its parent (**Copy Settings From**, **Copy Script From**). Eggs in Halvo are complete in themselves. When you import such an egg, Halvo copies the missing parts from the parent: the stop, the started detection, the config files, the startup command and the denied files, or the install script with its image and shell. What the egg has itself stays, and variables are not copied.

The denied files of both eggs are put together, so that everything stays protected that the parent protects. An exception of the egg (`!name`) is left out if the parent has denied files, because it could allow one of them. The preview names both.

1. Import the parent first. If the parent has a parent of its own, start with that one.
2. Import the egg, from a file or a URL. The preview shows the section **Parent egg** (**Übergeordnetes Egg**).
3. Choose the parent and click **Import with this parent** (**Mit diesem Egg importieren**). The preview is made again and lists what was copied.
4. Check the preview and save the egg.

The file does not contain the name of the parent, only the number or ID that the parent has in the panel the egg comes from. The section **Parent egg** shows it. You find the name in that panel, at the egg.

An import has one parent. If an egg takes its configuration from one egg and its install script from another, choose the one with the configuration, and add the script yourself under **Edit before saving** (**Vor dem Speichern bearbeiten**).

The copy is made once. **A later change to the parent does not reach the egg.** Halvo also does not store which egg was the parent. If the egg has an update URL, the daily check marks it like any other egg when its source has changed. The update needs the parent again:

- **Update from source** (**Aus der Quelle aktualisieren**) opens the preview, where you choose the parent. The same egg is updated, and its servers keep it.
- An update of several eggs at once does not change such an egg. The result is **Needs a review** (**Prüfung nötig**).

To take over a change of the parent, update the egg from its source and choose the parent, even if the source is unchanged.

An egg with settings of its own can lack only the config files and the denied files of its parent. Halvo then shows a warning and the same choice. You can save the egg without a parent, but then the files that the parent denies are not protected.

## Edits of configuration files

An egg can change configuration files of the server before each start, for example to write the port into `server.properties`. Besides fixed values, an edit can use the following:

- **A regular expression** in JSON and YAML files. Write `regex:` and the pattern as the condition; the new value can use the groups with `$1` or `${name}`. The pattern is in RE2 syntax and has at most 1 KiB, the value it runs on at most 64 KiB.
- **Entries of a list** in JSON and YAML files: `name[0]` is the first entry, `name[]` every entry.
- **Missing elements** in XML files. Halvo creates them.

Values that come from a variable are written as they are; a `$1` in them has no meaning. A file can have up to 8 MiB.

If a JSON or YAML file cannot be changed or an edit exceeds a limit, the server does not start, and the error names the reason. For INI, XML and TOML files, and for a file whose name comes from a variable, the start log has the warning `config_patch_failed` and the server starts anyway.

## What Halvo takes from an image

Halvo uses the files and the environment variables of a Docker image and, for an egg in shell mode, its entrypoint and command. User, working directory, hostname, ports and network always come from Halvo, for servers and for installers. The rest of the image's configuration:

- **Volumes** (`VOLUME`): each volume path of the image is an empty directory in memory of at most 64 MiB. It counts towards the server's memory, programs in it cannot be run, and its content is gone after a stop. Files that the image has there are not visible. Only the server's own directory `/home/container` is kept, so an egg for a database must put its data there, as the usual ones do. If a symlink of the image leads a volume path to that directory, or to the target of an [admin mount](mounts-and-macvlan.md#where-a-mount-may-appear), the path is that directory and not a new one.
- **Health checks** (`HEALTHCHECK`) do not run.
- **Stop signal** (`STOPSIGNAL`): Halvo stops a server as its egg says, and uses the image's signal only for an egg that asks for it ([Stop](#how-long-a-server-may-take-to-start-and-to-stop)). Docker uses it when it stops a container itself, for `docker stop` and when Docker shuts down.

Halvo refuses an image with `image_not_allowed` if it has one of these:

- a label that begins with `halvo.`, because Halvo finds its own containers by these labels;
- a volume path inside a directory that Halvo mounts, for example `/home/container/world`, or `/mnt/server/data` in the image of an installer, or a path below the target of an admin mount of the server: files there would look like server files, but would be gone after a stop and missing in every backup;
- a volume path that is not a usable directory: `/`, a relative path, or `/proc`, `/sys`, `/dev` and paths below them, or a file;
- a volume path above a directory that Halvo mounts, if a symlink leads there and the volume would hide the mount;
- a volume path and a symlink that leads a file of Halvo or Docker, for example `/etc/hostname`, into the server's directory;
- more than 64 volume paths.

An image needs no time zone data, but some programs show the right local time only with it ([Time zone of servers](configuration.md#time-zone-of-servers)).

These rules hold for the place where a volume path ends up. If `/data` in the image is a symlink to `/home/container`, the volume path `/data/world` is refused like `/home/container/world`. Every symlink on the way counts: a path that goes through `/home/container` and ends outside of it is refused as well. So is a path that leads nowhere usable: symlinks in a circle, more than 40 of them, or a file on the way. The daemon looks the paths up in the image without running anything from it.

The daemon log names the label of a refused image, or the path and the place to which it leads (`image refused`, field `reason`). Use another image, or change this one where it is built: a `Dockerfile` that is based on it cannot remove a label or a `VOLUME`.

`docker image inspect --format '{{json .Config.Volumes}}' <image>` shows the volume paths of an image. `docker ps` shows the ID of the image for containers of Halvo and not its name, because each container is created from exactly the image that was checked. `docker image inspect --format '{{.RepoDigests}}' <ID>` shows the name.

### Volumes that earlier versions left behind

Up to the update that brought these rules, Docker created an anonymous volume for each volume path of an image. It was outside the server's disk limit, and it stayed on the node when the container was removed. Halvo does not delete these volumes, because it cannot tell whose they are and a program may have written data to them. Only nodes that ran such images have them; mostly these are images of databases.

A server that was created or started before the update has its old container until its next start. Start those servers once, then list the anonymous volumes that no container uses:

```sh
sudo docker volume ls --filter dangling=true --filter label=com.docker.volume.anonymous
```

Look into a volume before you remove it. `docker system df -v` shows the sizes.

```sh
sudo ls -la "$(sudo docker volume inspect --format '{{.Mountpoint}}' <name>)"
sudo docker volume rm <name>
```

Other software that uses Docker on the same host can have anonymous volumes, too. If the node runs only Halvo and you need none of the data, `sudo docker volume prune` removes all anonymous volumes that no container uses, after a confirmation.

## Image names

A node resolves the name of an image before it looks at its list of allowed prefixes, so a prefix always means the registry that the image really comes from:

| In the egg | Resolved |
|---|---|
| `ghcr.io/ptero-eggs/yolks:java_21` | unchanged |
| `itzg/minecraft-server:java21` | `docker.io/itzg/minecraft-server:java21` |
| `eclipse-temurin:21-jre` | `docker.io/library/eclipse-temurin:21-jre` |
| `index.docker.io/…`, `registry-1.docker.io/…` | `docker.io/…` |

An image needs a tag or a digest. Without `--allowed-image-prefix` a node pulls from `yolks:`, `installers:`, `games:` and `steamcmd:` of `ghcr.io/pterodactyl`, `ghcr.io/parkervcp` and `ghcr.io/pelican-eggs`, and from `yolks:` and `installers:` of `ghcr.io/ptero-eggs`. From Docker Hub it pulls only the official Java image `docker.io/library/eclipse-temurin:`, which the Forge egg of older Pterodactyl versions uses. To allow another image from there, give the node the whole prefix, for example `docker.io/itzg/minecraft-server:`. The option replaces the default list, so repeat the prefixes that you still need ([Configuration](configuration.md#daemon-flags)).

## How long a server may take to start and to stop

**Start.** A server is **starting** until a line of its console matches the started detection of the egg. If none does within the start timeout, the server keeps running and stays **starting**. The console then shows `[halvo] no started line after <n> s` once, and a matching line that comes later still makes the server **running**. A server that stays **starting** for good has a started detection that does not fit its console output: correct it in the egg. After the start timeout you can restart such a server, by hand or with a schedule; Halvo stops it as the egg says and starts it again. A node that still runs the previous release refuses this with `server_busy`. For schedules such a server counts as online: a schedule that runs **only when the server is online** (**Nur wenn der Server online ist**) starts, and its console commands are sent. A node that still runs the previous release refuses the commands with `server_not_running`. The start fails with `start_timeout` only if the container does not run by then, for example because Docker hangs.

**Stop.** The egg says how a server is stopped: with a console command, with a signal, or with the stop signal of the image (`STOPSIGNAL`, or SIGTERM without one). If the server still runs after the stop timeout, Halvo kills it, and it may lose what it has not saved. A restart of `halvod` during the stop does not start the time again.

If Halvo itself stops a server to protect the node, it waits for the stop timeout but at most 30 seconds. It does so when the server is above its disk limit, when the disk of the node is almost full and the server has no disk limit, and when the network rules of the node are not in place. If the server is already stopping at that moment, it also has at most 30 seconds left.

An egg that you import gets a stop timeout of 600 seconds. Eggs that you imported before the update that brought this keep their 30 seconds until you import or update them again, or change **Stop timeout (seconds)** (**Stopp-Zeitlimit (Sekunden)**) in the egg. That is worth it for servers with a large world.

A schedule allows for these times. A power task fails with `schedule_step_timeout` only after the stop timeout (stop, restart) plus the start timeout (start, restart) plus 5 minutes, and never before 10 minutes. All tasks of a run together have one hour, not counting their delays.

## Halvo's egg catalog

The source **Halvo index** (**Halvo-Index**) under **Sources** (**Quellen**) on the page **Egg index** (**Egg-Index**) is the default source: Halvo's own signed egg catalog. It lists Halvo's bundled eggs and curated community eggs, all as `halvo.egg/v1`. Every egg still goes through the normal import preview before anything is installed.

The panel accepts the Halvo index only with a valid signature from Halvo's catalog key, which is built into the panel; it never accepts it unsigned and never with any other key. The catalog key is a separate key from the one that signs Halvo releases. **This version has neither the address of the catalog nor the catalog key, so the Halvo index cannot be used** and shows **Not reachable** (**Nicht erreichbar**). The eggs that come with Halvo, import by URL or file and your own index sources work regardless.

An index is valid for at most 30 days. Halvo re-signs its catalog before then; if it ever expires, the Halvo index shows **Outdated** (**Veraltet**) and its eggs are not listed until a fresh index is published. Eggs you already imported stay installed.

Your own index sources are fetched the same way. They show as **Unsigned** (**Unsigniert**) unless they are a copy of Halvo's catalog signed with the catalog key.

## Eggs that come with Halvo

Paper, Velocity and Vanilla are Halvo's own eggs. The setup wizard offers them, and you decide whether to import them.

Twelve more are the default eggs of Pterodactyl (MIT, with the images and install scripts of that project; Halvo changed two things for Forge, so that it also installs Minecraft 26 and newer and installs on a node with default settings). The panel adds them by itself when it starts, on a new install and after the update that brings them. The activity log shows each one as created by the system.

The panel adds each of them once. You can edit, rename or delete them like any other egg: later starts and updates of Halvo do not change them and do not bring a deleted one back. An egg is left out if you already have one with the same name, the same source file or the same UUID. Halvo does not update these eggs later, because their source has no update URL. If one cannot be added, the others still are, the panel log names it, and the panel tries again every hour.

| Egg | Before you create a server |
|---|---|
| Ark: Survival Evolved, Garrys Mod, Insurgency | nothing to fill in |
| Bungeecord, Mumble Server, Teamspeak3 Server | nothing to fill in |
| Counter-Strike: Global Offensive | needs a Steam game server login token. This is the old game: Steam still offers its server files, but Valve no longer updates them. |
| Custom Source Engine Game | needs the Steam app ID, the game name and a map |
| Forge Minecraft | nothing to fill in: it installs the newest Minecraft version that Forge supports. If you set an older version, also choose the Java image that fits it. This holds for the egg that comes with Halvo. |
| Rust | needs an RCON password |
| Sponge (SpongeVanilla) | installs SpongeVanilla for Minecraft 1.12.2; choose the Java 8 image |
| Team Fortress 2 | needs a Steam game server login token |

The Steam games, Rust included, need a node with an x86-64 processor, because their images exist for no other. Ark: Survival Evolved, Bungeecord, Forge Minecraft, Garrys Mod and Rust also need a node with NodeLink v1.13 or newer: on an older node the panel refuses to create, start or transfer such a server with `feature_unavailable`.

## Updates of imported eggs

Once a day the panel fetches the update URL of every egg that has one and marks eggs with a newer version with **Update available** (**Update verfügbar**). It never changes an egg by itself. You update an egg with **Update from source** (**Aus der Quelle aktualisieren**) on its page, or select several marked eggs in the egg list.

An update replaces the whole definition with that of the source. Changes you made to the egg by hand are lost, also when you update several eggs at once and even if the source itself has not changed. To see the difference first, update the egg on its own page: the preview shows it before anything is saved. Updating several eggs at once has a time limit. An egg that failed because its source or one of its servers did not answer in time can simply be updated again.

A newer version means that the source gives a different definition than at the last import. An egg you only edited yourself is not marked, and neither is one whose source was merely exported again. There is one exception: for eggs imported before this check existed, Halvo does not know what the source gave at the import. If you edited such an egg and its source file has changed since, it is marked, because the panel cannot tell the two apart; an update from the source settles it. Eggs without an update URL are not checked, and neither are eggs from Halvo's egg catalog. After an import or an update, and after you edit a marked egg, the egg is checked again within the next runs; the panel looks for due eggs every 10 minutes and takes up to 10 at a time.

If a source cannot be reached or no longer contains an egg, the egg and its marker stay as they are, and the panel tries again a day later. The egg list does not show this. The panel log has the line `egg update check failed` with the egg's ID and an error code, for example `egg_fetch_failed`. For an egg with a newer version that [builds on another egg](#eggs-that-build-on-another-egg), the log has the line `egg update needs its parent egg` with the egg's ID. To see the problem at once, open the egg and update it from its source: the failed fetch is reported there.

## Server and egg pictures

An egg can have a picture. Every server of that egg shows it, also to users who cannot open the eggs themselves. A server can have its own picture instead: the owner sets it, or a subuser with the permission `server.settings.change_icon`. Removing it shows the egg's picture again. Halvo ships no game pictures.

A picture is uploaded or fetched once from an `https://` URL. PNG, JPEG, GIF (the first frame) and WebP are accepted, at most 1 MiB, each side 16 to 4096 pixels and at most 4194304 pixels in total (2048 × 2048). SVG is refused. Halvo scales the picture down to fit 512 × 512 pixels, keeps its proportions and stores it as a new PNG in the panel's database, so it is part of a database backup and nothing of the original file remains.

For a URL, the panel makes the request, not the browser:

- The URL is not stored and not written to the log. Halvo does not fetch the picture again later.
- Private, loopback, link-local and metadata addresses are refused, and so are the panel's and the nodes' own addresses. At most 3 redirects are followed, under the same rules, and the answer must arrive within 5 seconds.
- Each user can fetch 10 pictures in 10 minutes, for servers and eggs together.

Uploads have a limit of their own: 30 per user in 10 minutes. The panel works on two pictures at a time and gives up on one after 2 seconds, so one user cannot slow it down for the others.

A failed fetch answers `icon_fetch_failed` without the reason, so that nobody can use the panel to look around your network. The reason is in the panel log.

Duplicating an egg copies its picture, and deleting an egg or a server deletes it. Exports in Halvo's own format and in PLCN_v3 contain the picture; PTDL_v2 has no place for it, and the export report says so. An import does not take over a picture: set it after importing.

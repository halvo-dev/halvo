# Tools made for Pterodactyl or Pelican

Billing modules, bots and scripts written for the API of Pterodactyl 1.15.3 or Pelican 1.0.0 can use a Halvo panel. They need two values: the address of the panel, and an API key in the format of the panel they were made for. The start of the key tells Halvo which of the two APIs to answer with.

A tool of your own is better off with the [API of Halvo](api.md), which can do more and has clearer errors.

## Connect a tool

1. Find out which panel the tool was made for, and whether it wants a key of an account or one of the application API. Billing modules want the application API; tools that start servers or read their console want an account key.
2. Create the key in the web interface and choose **Pterodactyl** or **Pelican** as its format:

   | Key | Starts with | Where | Can do |
   |---|---|---|---|
   | Account key | `ptlc_` or `pacc_` | **API keys** in your own account | `/api/client`: the servers of this account |
   | Application key | `ptla_` or `papp_` | **Application API keys** in the administration | `/api/application`: users, servers, nodes and so on |

3. Enter the address of the panel in the tool, for example `https://panel.example.com`, without `/api`. Tools that ask for a host name and a separate switch for TLS get `panel.example.com` and TLS on.
4. Enter the key, and let the tool test the connection if it can.

An application key has a level for each kind of object: none, read, or read and write. If the documentation of the tool names the levels, choose those. For a billing module, these are usually enough:

| Object | Level |
|---|---|
| Users, servers | Read and write |
| Nodes with their allocations and locations, eggs with their nests | Read |
| Databases of servers | None, unless the module creates databases |

The key keeps only the permissions that its creator still has. It is shown once, can be limited to IP addresses and is deleted on the same page. See [API keys](api.md#two-kinds-of-api-keys) for the rules that hold for every key.

### Keys that work in the other panels, but not here

- An account key never reaches `/api/application`, not even that of an administrator. Pterodactyl allows that, and some tools rely on it. Give such a tool an application key if it accepts one.
- No key can make a user a root administrator, delete a node, or read or change passwords, second factors, API keys and SSH keys of its own account. An application key cannot change the account of the person who created it either.
- Where the panel requires a second factor, the keys of a user without one get an error (400 `TwoFactorAuthRequiredException`) until the factor is set up.

## Settings

The card **API compatibility** in the settings of the administration has three settings:

| Setting | Default | Effect |
|---|---|---|
| **Answer tools made for Pterodactyl and Pelican** (`compat.enabled`) | on | When off, every key in one of the two formats is refused with 401. The keys are kept. Without such a key nobody can use this API, so a new installation is closed. |
| **Web pages that may call this API** (`compat.cors_origins`) | empty | Origins of web pages whose scripts call the API in the browser, such as `https://shop.example.com`. A tool that runs on a server needs no entry. |
| **Live console for these tools** (`compat.websocket.enabled`) | on | When off, tools can send commands but cannot follow the console. |

## Known tools

The table comes from the public documentation of the tools and from tests that send Halvo the requests we expect from them. We did not test the tools themselves. The versions of the documentation are those of December 2026.

| Tool | Key | Notes |
|---|---|---|
| WHMCS module | application, Pterodactyl format | Leave the user name of the server entry empty and put the key into the password field. |
| Paymenter extension | application, Pterodactyl format | |
| Blesta module | both | The account key starts and stops the servers of all customers, so it has to belong to a root administrator. |
| PteroStats | application | Its guide asks for the account key of an administrator, which gets 403 here. The bot shows every node as offline, because it asks the daemon itself with an access that Halvo does not give out. |
| Nodeactyl and bots that use it | both | Methods that change the account, its keys or its password answer 403. |

**Use a Pterodactyl key (`ptla_`) for WHMCS and Paymenter.** When a customer changes the package, these modules send memory, disk and CPU in an old form that only Pterodactyl accepts. With a Pelican key (`papp_`) the request succeeds, but memory, disk and CPU of the server stay as they were; only the numbers of databases, allocations and backups change. Pelican itself does the same.

In a product or package of a billing module:

- **Memory** must be between 128 MiB and 1 TiB (1,048,576 MiB). More than 64 GiB needs a node with a current daemon; an older one answers 503 and nothing is changed. Halvo has no servers without a memory limit.
- **CPU and disk must have a limit.** `0` stands for "unlimited" in the other panels. No key may set it here, and a key cannot change the limits of a server that an administrator made unlimited.
- **Swap** is accepted and has no effect. It reads as `0`.
- **Location** is a tag of a node, see below. With several locations, a node with any of them will do.
- **Startup command** and **image** need values that the egg or your permissions allow.

## Numbers and names

- **IDs.** Halvo gives users, servers, nodes and other objects a number when a tool first needs one. The numbers begin at 1 and have nothing to do with those of a panel that you used before. A shop that stored numbers of the old panel must link its services anew. The number of a deleted object is never used again.
- **Locations** (Pterodactyl) are the tags of the nodes, in lower case. A node with several tags is in the location with the lowest number; one without tags is in `untagged`. A location can be deleted when no node has the tag.
- **Nests** (Pterodactyl) are the tags of the eggs. An egg is in the nest of each of its tags. Tools cannot create or change nests.
- **External IDs** work as described under [External IDs](api.md#external-ids).

## Differences

Everything that is not listed here answers as the recorded panels do. Where a row names only one panel, the other does not have the request.

### Errors

The errors have the shape and the class names of the other panel. The field `meta.halvo_code` has the code of Halvo in addition, which [Troubleshooting](troubleshooting.md) explains.

| Case | Answer |
|---|---|
| A server that does not exist, and one that the key may not see | Always the same 404 |
| Internal errors | Always `HttpException` with a fixed text; no names of classes or files |
| A path that only the other panel has | 404 |
| A field that the key may not change | 403 or 422; nothing of the request is saved |
| A database, or another task of a node, that takes longer than 30 seconds | 504. The task goes on; read the list again before you repeat the request. |

### Users and roles

| Request | Difference |
|---|---|
| Create or change a user | `root_admin` answers 403. A new password ends the sessions of the user. A user created without one gets an email to set it, which needs a mail server. `language` can be `en` or `de`. |
| Delete a user | 400 while the user owns servers |
| Assign or remove roles (Pelican) | The key must be allowed to give every permission of the role. Roles that were created through the API work, too. |
| Read roles (Pelican) | The permissions of Halvo under the names of Pelican; those without such a name are not shown |
| Create or change a role (Pelican) | The permissions in the request count, while Pelican ignores them. A name that Halvo does not know, or one without the names it needs, answers 422. Permissions without a name in Pelican stay. |
| Delete a role (Pelican) | 400 while a user has it |

### Servers

| Request | Difference |
|---|---|
| Read servers | `swap` is `0`. With `include=transfer`, the running transfer or nothing. |
| Create a server, change its limits | See the limits above. 400 `NoViableNodeException` when no node can take the server. |
| Create a server without the values of its variables | The variables get the defaults of the egg. Pterodactyl answers 422, and Pelican leaves them empty. |
| Change the start | A variable that the egg does not have answers 422. |
| Delete with force | Also works while the node is offline: the daemon deletes the files as soon as it is back. |
| Transfer (Pelican) | The rules for [transfers](servers.md) in Halvo decide whether it can start. Cancelling without a transfer answers 406 with a JSON error. |
| Databases of a server | Passwords only for keys with read and write for databases of servers. Creating one and changing its password wait up to 30 seconds. |

### Nodes, locations, nests and eggs

| Request | Difference |
|---|---|
| Read nodes | `memory` and `disk` are what the node measured. |
| Nodes with room (`deployable`) | With several locations or tags, a node with any of them |
| Create a node | The node still has to be set up with the command from the web interface, see [Nodes](nodes.md). `upload_size` and `daemon_sftp` of the request have no effect; change them afterwards. The scheme `http` is only allowed for a node on the machine of the panel. |
| Change a node | `memory` and `disk` are accepted and not stored. A new location replaces the tag of the old one. |
| Delete a node | 403. Only a root administrator can do that, in the web interface. |
| Configuration of a node | 501. A node of Halvo has no configuration that another system could read. |
| Delete an allocation | 400 while a server uses it |
| Create or change a location (Pterodactyl) | The short name must be valid as a tag; 422 if it is not, or if the tag exists. |
| Delete a location (Pterodactyl) | 400 while a node has the tag |
| Nests (Pterodactyl) | Tags, see above. An egg asked for in a nest that is none of its tags answers 404. |
| Import and export eggs (Pelican) | The limits and checks of an [import](eggs.md) apply. The export is a `PLCN_v3` file. An imported egg gets an ID (UUID) of its own. An egg whose startup command uses a variable that it does not have is refused. |
| Delete an egg or a database host (Pelican) | 400 while it is in use |

### Mounts, webhooks and plugins (Pelican)

| Request | Difference |
|---|---|
| Create a mount | The rules for [mounts](mounts-and-macvlan.md) apply; 422 if the path is not allowed. |
| Add a mount to a server | 400 if the node or the egg of the server is not linked to the mount |
| Remove a node or an egg from a mount | 409 for the last one, because the mount would be open to all of them |
| Read webhooks | The address without its path and the names of the headers without their values. A masked value that is sent back stays as it is. |
| Create or change a webhook | 422 for an address in a private network. The types are `regular` and `discord`, the events those of Halvo. |
| Test a webhook | `dispatched` is `false` when nobody answers at the address. |
| Plugins | 501. Halvo has no plugins. |

### Requests with an account key

| Request | Difference |
|---|---|
| Servers of the account | `type=admin` and `type=admin-all` only for root administrators, ignored otherwise |
| Names of permissions | The descriptions are those of Halvo. |
| Account | `admin` is `true` only for a root administrator. |
| API keys, SSH keys, second factor, user name, email address and password of the account | 403 |
| Activity of the account and of a server | The events of Halvo; those that the other panels have, too, get the name they have there. Another person's account is not shown with an entry, and the activity of a server has no IP addresses. |
| One server | `include=subusers` needs the permission to see them. The start command shows its variables only to users who may read the startup. |
| Live console | The address is one of the panel, not of the node. |
| Resources | For Pterodactyl, a node that cannot be reached is an error. For Pelican, the state is `missing`, as there. |
| Command | 502 when the server is offline |
| Databases | Creating one and changing its password wait up to 30 seconds. |
| Files: list, read, write | A file can have at most 4 MiB. The types of files are those that the node finds. |
| Files: names | Taken as they are. A space at the start or the end belongs to the name, while the other panels remove it. |
| Files: change permissions | 422 for a mode with setuid, setgid or the sticky bit |
| Files: extract an archive | Needs the permission to change files besides those for archives and for new files, because it can overwrite some |
| Files: fetch from a URL | 422 for an address in a private network |
| Links to download and upload files and to download backups | The address is one of the node. A link works once and for 15 minutes. |
| Schedules: tasks | The actions and the number of tasks are those of Halvo. |
| Schedules: create or change | Without `month` 422, as in Pelican. Pterodactyl answers 500. |
| Users of a server | The names of the permissions are translated. Those that only Halvo has are not shown and stay when a tool changes the user. `2fa_enabled` is always `false`. |
| Create a backup | A list of ignored files that Halvo cannot read answers 422. The checksum is a SHA-256. |
| Startup | The command and the images as Halvo uses them |

## Limits

| What | Limit |
|---|---|
| Requests per minute | [`api.rate_limit.client` and `api.rate_limit.application`](settings.md#api-rate-limits) for each key; beyond them 429 with `Retry-After` |
| Body of a request | 1 MiB; 4 MiB for the content of a file |
| Large bodies at the same time | 4 for each user, 32 for the panel. A request without a place after a short wait answers 429. |
| Size of an answer | 32 MiB; 400 beyond that, so ask for a smaller page |
| Large answers (over 64 KiB) and reads of database passwords at the same time | 2 for each user, 16 for the panel. A request without a place after a short wait answers 429 with `Retry-After`. |
| Requests that wait for a database task at the same time | 16 for each user; beyond them 429 with `Retry-After` |
| Entries on a page | 100 on the client API, 50 for backups, 10,000 on the application API |
| `include` | 10 names, two levels deep |
| Live consoles | 5 for each key and server; 16 on one node and 50 in total for each user, 500 for the panel |

## If a tool does not work

| The tool reports | Reason and remedy |
|---|---|
| 401 `Unauthenticated.` | The key is wrong or deleted, or the setting is off. |
| 403 on every request | An account key on the application API or the reverse, a request from an address that the key does not allow, or a level that is too low |
| 403 when an order is processed | CPU or disk is `0` in the product. Set a limit. |
| 400 with "No nodes satisfying the requirements" | No node with this location has enough memory, disk and free allocations, or it is not public. |
| 404 for objects that exist | The number is from the old panel, or the key may not see the object. |
| Errors in the browser about CORS | The tool runs in the browser: enter the address of its web page in the settings. |

`meta.halvo_code` in the answer says what Halvo refused. The access log of the panel has the path and the status of every request, but no bodies.

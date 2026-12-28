# After a reboot of a node

When a node's host restarts, the servers that were running before come back on their own. This page describes the order in which that happens, which servers stay stopped, and what to check (SPEC-0017).

## The order

1. **Docker** starts. Halvo's containers have no restart policy of their own, so no game server starts here.
2. **`halvod`** starts after Docker (`halvod.service`). It compares the kernel's boot ID (`/proc/sys/kernel/random/boot_id`) with the one it stored for each server. A different ID means the host restarted, and `halvod` notes which servers were starting or running before. This is not a crash: it does not count for the crash policy, and it never locks a server.
3. **The panel** has to be reachable. If it runs on the same host, PostgreSQL and `halvo.service` start in the same boot. `halvod` connects to the panel and receives the node's settings.
4. **The firewall rules** for the game servers are applied and verified with those settings. Until then `halvod` refuses every start.
5. **The servers** start one after the other, one every 3 seconds. The last one of 100 servers therefore begins about 5 minutes after the first. Before each start `halvod` fetches the server's current settings from the panel, so a change made while the node was down applies.

**The servers wait for the panel.** As long as the panel is unreachable from the node, the servers of that node stay stopped, however long that takes. They start once the connection is back; you do not have to do anything on the node.

A restart or an update of `halvod` alone is not a reboot: running servers keep running, and stopped ones stay stopped.

Inside an LXC container the boot ID comes from the kernel of the host, so a restart of the container alone is probably not seen as a reboot.

## What stays stopped

- Servers that were stopped, or were being stopped, when the host went down.
- Servers that are locked after repeated crashes (`crash_locked`).
- Servers that were suspended in the meantime, or that have a transfer, a restore or an installation in progress.
- Servers for which the node no longer has enough memory, CPU or disk.

A server that was refused for one of these reasons stays stopped until someone starts it. `halvod` does not try again on its own.

## After a crash without a reboot

A server that crashes while the node keeps running is a different case: `halvod` restarts it according to its crash policy. Right before the restart it fetches the server's current settings from the panel, too. A server that was suspended in the meantime stays stopped, also after you unsuspend it, until someone starts it.

This restart does **not** wait for the panel. If the panel does not answer, for example during its own update, the server starts with the settings the node already has. The node cannot know of a suspension made in that time: such a server starts, and the panel stops it as soon as the node is connected again.

`halvod` logs `the panel did not send the settings; the crashed server starts with its stored settings` in that case, and `server not started after its crash` with the reason in `error_code` when a server stays stopped.

## Keeping servers down

[Maintenance mode](nodes.md#node-maintenance-mode) does **not** keep servers down: servers that ran before the reboot start again on a node in maintenance mode, too. Stop them before you reboot:

```sh
sudo halvo server power --node NODE_ID --action stop --all
```

This also works while maintenance mode is on. Wait until the servers are offline, then reboot. Afterwards start the ones you want; the command with `--action start --all` starts every server of the node, also those that were stopped before.

If the host is already down, suspend the servers that must not start; `halvod` sees that before it starts them. The panel refuses a stop while the node is offline. Once the node is online again, a stop or a kill also cancels a start that is still waiting, although the server already shows as offline.

In the web app, open the server: its page says that the node was restarted and that the server starts again, and **Stop** cancels that. The entry **Stop** is also in the menu of the server's row in the server list. This needs NodeLink v1.13 on the node. With an older `halvod` the page does not show the waiting start; use the command instead, which works with every version:

```sh
sudo halvo server power --node NODE_ID --action stop SERVER_ID
```

## What to check

1. The services:

   ```sh
   systemctl status docker halvod
   systemctl status postgresql halvo   # on the panel host
   ```

2. The node is online in the panel, and `sudo halvod doctor` shows no failed check ([Doctor output](doctor.md)).
3. The daemon's log since the boot:

   ```sh
   sudo journalctl -b -u halvod.service
   ```

   | Message | Meaning |
   |---|---|
   | `host restarted; servers start again once the firewall is verified and the panel is connected` | The reboot was detected. `servers` is the number of servers that will start. |
   | `server not started after the host restart` | This server stays stopped. `server_id` names it, and `error_code` is the reason ([Troubleshooting by error code](troubleshooting.md)). |
   | `server waits after the host restart: the panel refuses its settings` | The panel answered, but did not give out the settings of this server; `reason` says why. `halvod` asks again, at most 5 minutes apart. After one hour of nothing but `not_found` it gives up, with the message above. |
   | `boot ID not readable; servers do not start again after a host restart` | `halvod` cannot tell a reboot from its own restart. Start the servers by hand. |

4. The server list in the panel: the servers that ran before are running again. With many servers, allow 3 seconds for each.

If the first message is there but no server starts, the node is still waiting: check that it is online in the panel, and look for firewall errors in the same log.

## The first reboot after an update

Older versions of `halvod` did not store the boot ID. The new version stores it when it starts for the first time, so servers come back after every reboot from then on. If the update itself was followed by a reboot before the new `halvod` ever ran, start the servers by hand once.

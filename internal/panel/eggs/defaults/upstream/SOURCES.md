# Bundled eggs from Pterodactyl

The eggs that Pterodactyl ships by default, byte for byte except for two places in the Forge egg ([below](#changed-files)). The panel imports each one once, through the normal importer (`eggs.Service.SeedBundled`).

- Repository: https://github.com/pterodactyl/panel
- Commit: `8fd1225e316c52b2b98a8706e3c35b5ecae01925` (v1.15.3)
- License: MIT, Copyright © Dane Everitt and contributors. The text is in [LICENSE.md](LICENSE.md); it is built into the panel together with the eggs.

| Key | Egg | File | Path in the repository | SHA-256 of the original |
|---|---|---|---|---|
| `bungeecord` | Bungeecord | `egg-bungeecord.json` | `database/Seeders/eggs/minecraft/egg-bungeecord.json` | `46b096192a51347f55d73902d4278282fd529e284f0ad11df61b96db62a85ff0` |
| `forge` | Forge Minecraft | `egg-forge-minecraft.json` | `database/Seeders/eggs/minecraft/egg-forge-minecraft.json` | `7c2c861da3415cfe5edaef1d21ad68a7eeff75436b650ddb3782122df8c4f7e4` |
| `sponge` | Sponge (SpongeVanilla) | `egg-sponge--sponge-vanilla.json` | `database/Seeders/eggs/minecraft/egg-sponge--sponge-vanilla.json` | `3c6096e18a2ff347c55b7f23e1a9ea4fcff0ffa78ec8d6542373a263f7960e28` |
| `rust` | Rust | `egg-rust.json` | `database/Seeders/eggs/rust/egg-rust.json` | `24f8e602179561301dd29465b8c4c06a4f1f4cad86f9dbcbe3ac1f34e45702d0` |
| `ark` | Ark: Survival Evolved | `egg-ark--survival-evolved.json` | `database/Seeders/eggs/source-engine/egg-ark--survival-evolved.json` | `2ef53b521fa6341330fef4f79d9e85c6da1db0cc6737fdf1cdd6f1de335db488` |
| `csgo` | Counter-Strike: Global Offensive | `egg-counter--strike--global-offensive.json` | `database/Seeders/eggs/source-engine/egg-counter--strike--global-offensive.json` | `0dac16c3de10584cc1bc807bd9525b938dd5b5e1683efa7c50b51236ba1973a3` |
| `source` | Custom Source Engine Game | `egg-custom-source-engine-game.json` | `database/Seeders/eggs/source-engine/egg-custom-source-engine-game.json` | `0fc5460ab862bc8042fe279f81a1f4297cb3cc370999abf0fb07893c86fa21c9` |
| `gmod` | Garrys Mod | `egg-garrys-mod.json` | `database/Seeders/eggs/source-engine/egg-garrys-mod.json` | `0138f69ad99bb77a739db318a8149ccf5331e1dbbe2a5d48f8dbb80b8eb872a4` |
| `insurgency` | Insurgency | `egg-insurgency.json` | `database/Seeders/eggs/source-engine/egg-insurgency.json` | `18cd359c1e828cd9fc71508cf508cfa12b44467a3316d34d8cecb381712f9651` |
| `tf2` | Team Fortress 2 | `egg-team-fortress2.json` | `database/Seeders/eggs/source-engine/egg-team-fortress2.json` | `5b64f27587557d05c3d999dfbdecb965886b7ecc6fdd202169e0222462241f35` |
| `mumble` | Mumble Server | `egg-mumble-server.json` | `database/Seeders/eggs/voice-servers/egg-mumble-server.json` | `af1f9e258fca2ce5077e03f36e2dbec5cacf07481a27e7a4230441fbca8bd4ca` |
| `teamspeak3` | Teamspeak3 Server | `egg-teamspeak3-server.json` | `database/Seeders/eggs/voice-servers/egg-teamspeak3-server.json` | `1cbb8b4b1c3c3eb87482eb027140c9cd4af10f9ec56c281a75b12e9a9865e6b9` |

## Changed files

A file listed here differs from its original.

| Changed key | SHA-256 of the file here |
|---|---|
| `forge` | `abd4bd229af45cc472f4a0d60fc33ca6bceeb6c3688cc58abc4a76f30249faca` |

Two places are changed in `forge`, and nothing else. `TestUpstreamEggs` puts the original text back and compares the hash.

- The image of the install script was `eclipse-temurin:8-jdk-jammy` from Docker Hub. A node pulled from there only if its operator allowed it, so on a node with default settings the installation failed with `image_not_allowed` (since TASK-0735 a node allows this image, too). The image is now `ghcr.io/pelican-eggs/installers:java_8`, which the default image prefixes allow. It has the same Java (Temurin 8), and `curl` and `jq`, which the script uses.
- The install script chose by a list of version numbers (1.17 to 1.23) whether Forge starts from `unix_args.txt` or from a jar. Minecraft 26 is not in the list, so a server with the default version `latest` installed without a file that starts. The condition now looks whether the installer made a `unix_args.txt`.

## Rules

The key names the egg in the table `eggs.bundled_eggs` of every install. Never change or reuse one: a new key brings the egg to all installs, also to those that deleted it.

To update an egg, replace its file with a newer original and change the commit and the hash here. All files come from one commit. A changed file needs its change again, unless the newer original no longer needs it. `TestUpstreamEggs` checks this page against the files.

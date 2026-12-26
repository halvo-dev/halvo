# Importing eggs

Halvo accepts community eggs in PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2 and PLCN_v3 format as JSON or YAML. Native `halvo.egg/v1` definitions use JSON. Review the translated definition and its issues in the import preview before confirming it.

## File denylists

Some community exporters serialize a filtered `file_denylist` as an object with gaps in its numeric keys. Halvo imports these entries in numeric key order. For example, `{"10":"c","0":"a","2":"b"}` becomes `["a","b","c"]`. Each key must be a decimal integer that fits in an int, without a sign or leading zeros except `0`. Empty objects become empty lists.

The preview adds one informational `field_ignored` issue for each converted non-empty object: the numeric keys are replaced by array positions. Empty objects produce no denylist issue. Invalid entries are dropped with a `field_invalid` warning. Their issue pointers retain the original key, such as `/file_denylist/10`. Halvo keeps up to 128 valid entries, each at most 255 bytes long; entries must be non-empty strings without NUL or control characters. Further valid entries produce a `limit_exceeded` warning.

An object with any non-canonical key is dropped as a whole with `field_invalid`. Duplicate keys in JSON or YAML reject the entire source with `egg_source_invalid`. Native `halvo.egg/v1` definitions require a denylist array.

## Halvo's egg catalog

The source **Halvo index** (**Halvo-Index**) under **Egg index sources** (**Quellen des Egg-Index**) is the default source: Halvo's own signed egg catalog. It lists Halvo's bundled eggs and curated community eggs, all as `halvo.egg/v1`. Every egg still goes through the normal import preview before anything is installed.

The panel accepts the Halvo index only with a valid signature from Halvo's catalog key, which is built into the panel; it never accepts it unsigned and never with any other key. The catalog key is a separate key from the one that signs Halvo releases. **Until a Halvo release ships with the catalog key, the Halvo index stays refused** and shows **Not valid** (**Ungültig**). The bundled eggs in the setup wizard, import by URL or file and your own index sources work regardless.

An index is valid for at most 30 days. Halvo re-signs its catalog before then; if it ever expires, the Halvo index shows **Expired** (**Abgelaufen**) and its eggs are not listed until a fresh index is published. Eggs you already imported stay installed.

Your own index sources are fetched the same way. They show as **Unsigned** (**Unsigniert**) unless they are a copy of Halvo's catalog signed with the catalog key.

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

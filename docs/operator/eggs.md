# Importing eggs

Halvo accepts community eggs in PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2 and PLCN_v3 format as JSON or YAML. Native `halvo.egg/v1` definitions use JSON. Review the translated definition and its issues in the import preview before confirming it.

## File denylists

Some community exporters serialize a filtered `file_denylist` as an object with gaps in its numeric keys. Halvo imports these entries in numeric key order. For example, `{"10":"c","0":"a","2":"b"}` becomes `["a","b","c"]`. Each key must be a decimal integer that fits in an int, without a sign or leading zeros except `0`. Empty objects become empty lists.

The preview adds one informational `field_ignored` issue for each converted non-empty object: the numeric keys are replaced by array positions. Empty objects produce no denylist issue. Invalid entries are dropped with a `field_invalid` warning. Their issue pointers retain the original key, such as `/file_denylist/10`. Halvo keeps up to 128 valid entries, each at most 255 bytes long; entries must be non-empty strings without NUL or control characters. Further valid entries produce a `limit_exceeded` warning.

An object with any non-canonical key is dropped as a whole with `field_invalid`. Duplicate keys in JSON or YAML reject the entire source with `egg_source_invalid`. Native `halvo.egg/v1` definitions require a denylist array.


# Archives for the extraction tests

Test-only, never part of a build. None of them holds anybody's personal
content.

`generate.sh` writes the zip and tar archives from one tree of synthetic files,
`7z/generate.sh` writes the 7z archives from the same tree with 7-Zip 25.01.
The password of the encrypted ones is "secret".
`xz/generate.sh` and `zip/generate.sh` write the archives next to them from
content of their own.

No free tool writes rar. The files in `rar/` come unchanged from the test suite
of [libarchive](https://github.com/libarchive/libarchive) v3.8.12
(`libarchive/test`, decoded with uudecode), license `BSD-2-Clause`, see below.

| File | Origin | SHA-256 |
|---|---|---|
| `7z/bcj2.7z` | 7z/generate.sh | `9d2ac0bdd0dfc3168dbc2ce052a3deb0abea158083fa52a2146b50b9ebddcd7a` |
| `7z/bzip2.7z` | 7z/generate.sh | `477b7544aa2270514c50046667c92430f803a3e267fb1f1d2a4d9f7a49dfe111` |
| `7z/copy.7z` | 7z/generate.sh | `d3bbd1b21c89ddbd32405e9791960d90ee833db5d3512cbe4ef0d73fc9f0bf98` |
| `7z/deflate.7z` | 7z/generate.sh | `8408e4e72c7572ad4214f04bab35746c83a2288a13c1ac398e07bc600b521dad` |
| `7z/encrypted-names.7z` | 7z/generate.sh | `88c25c9a0bc60fbdc180329af1006ccb82fd801c5955d3f1547d040ccd17e532` |
| `7z/encrypted.7z` | 7z/generate.sh | `8dd85c15ac67b90faa55f3723687ea2d690570213742929bd3c3221bff8e9c81` |
| `7z/files.7z` | 7z/generate.sh | `05c71871dd292d7f7da576ed088a31bee4eface07d80fea92571a7fb6b2f1ebd` |
| `7z/links.7z` | 7z/generate.sh | `71b1cf6426419e2cd696099c0cd8f18d34099c40d5c64a5d1bb1e24590c5291d` |
| `7z/lzma.7z` | 7z/generate.sh | `c9bfe1a7c9e84ab0d0108e10af8c8976ca318d3a2e176acd2fda935d9cb089bb` |
| `7z/lzma2.7z` | 7z/generate.sh | `c57dfdae9aedfe1ece69b4cbd8aca5e1a34a3d6eb01e2876b382eef545623d8f` |
| `7z/ppmd.7z` | 7z/generate.sh | `6d86f0fa578af232f0e7664e3449e0cfeb261e1acbae2e8454bf8eab0197cf5e` |
| `7z/volume.7z.001` | 7z/generate.sh | `9c23fdafc5c63f1b0f7b3c8a32de7ed781b879c0ffd0a4d5cc1a913b328617db` |
| `rar/rar4-compressed.rar` | test_read_format_rar3_lowdist_reset.rar.uu | `45ca17d52b91a6f24c48fe5d79b04cb26052f7e1d732d8bf8e459c433540f916` |
| `rar/rar4-encrypted-names.rar` | test_read_format_rar_encryption_header.rar.uu | `67fa99d6f1d07d6dce56da85d22cd6271c16fbc7aad5efc6046b30425cc799b0` |
| `rar/rar4-encrypted.rar` | test_read_format_rar_encryption_data.rar.uu | `84ba9afcf0673aab0d1421d931e76a19294b12117483879c4b58598d3d71e83e` |
| `rar/rar4-volume.part1.rar` | test_read_format_rar_multivolume_single_file.part1.rar.uu | `54769cdaa6aeac494b9ba580804598369ba240f61550620434e08350e4428ec2` |
| `rar/rar4.rar` | test_read_format_rar.rar.uu | `d421b86f6290aefad61b2a36737253b2b30fe27c156bd95abfc230f24fe0307e` |
| `rar/rar5-compressed.rar` | test_read_format_rar5_compressed.rar.uu | `68f9d7e2662cd5bc5607ba9c6bf1edbf121cf3b08011a7d8643091791750a7c8` |
| `rar/rar5-encrypted-names.rar` | test_read_format_rar5_encrypted_filenames.rar.uu | `b2b98004c9cbf4f2a4000380ad47a16dea99f2d50835b1602c40d724eb82c300` |
| `rar/rar5-encrypted.rar` | test_read_format_rar5_encrypted.rar.uu | `72b69a1d5f5757511e683a9207166c60e91ce0846ae446b8b332b085f9e0ba48` |
| `rar/rar5-hardlink.rar` | test_read_format_rar5_hardlink.rar.uu | `2a0494afad63dcf7a5522afd593bde0cb42f53744888397febf112c00853f3d0` |
| `rar/rar5-solid.rar` | test_read_format_rar5_solid.rar.uu | `1149dda288494ab6c954d0e3f2a8831318aaf9c69e7da741729bb0c681f924b5` |
| `rar/rar5-symlink.rar` | test_read_format_rar5_symlink.rar.uu | `a7336968564786ea5ff106fff2f6ef8dfd8ad5ecca86fbd1db3d63ba42bcd29a` |

## License of the files in rar/

```text
Copyright (c) 2003-2018 <author(s)>
All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:
1. Redistributions of source code must retain the above copyright
   notice, this list of conditions and the following disclaimer
   in this position and unchanged.
2. Redistributions in binary form must reproduce the above copyright
   notice, this list of conditions and the following disclaimer in the
   documentation and/or other materials provided with the distribution.

THIS SOFTWARE IS PROVIDED BY THE AUTHOR(S) ``AS IS'' AND ANY EXPRESS OR
IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES
OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE DISCLAIMED.
IN NO EVENT SHALL THE AUTHOR(S) BE LIABLE FOR ANY DIRECT, INDIRECT,
INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT
NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF
THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

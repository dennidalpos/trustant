# Third-party licensing review

Review date: 2026-11-12; updated 2026-11-19 (acp and pi-acp are vendored in
the repository and listed in their own DEPS section; see also
[CREDITS.md](../CREDITS.md)). Scope: source checkout and the declared Linux container
build inputs. This is a technical inventory, not a legal opinion or clearance
of a published image.

## Registers and evidence

- [DEPS](../DEPS) lists the build, runtime and development inputs by component,
  version, declared SPDX expression and upstream homepage.
- [COMPONENTS.json](COMPONENTS.json) records each input's source selector,
  evidence status, normalized-text SHA-256 hashes of collected legal files,
  and obligations to review. Vendored records name the source directory.
- [NOTICE](../NOTICE) preserves collected component license and NOTICE texts,
  including component-specific conditions and multiline attributions.
- [LICENSE](../LICENSE) starts with Trustant's AGPL text and includes the 32
  SPDX/license-reference texts named in DEPS. An SPDX text does not replace a
  component's own copyright notice.

The counts below are those of COMPONENTS.json at its last regeneration
(2026-12-08) and change with every `./scripts/deps.sh` run; recompute them from
the `status` and `section` fields of `components` in COMPONENTS.json:

```sh
python -c "import json,collections; c=json.load(open('legal/COMPONENTS.json'))['components']; print(len(c), collections.Counter(x['status'] for x in c), collections.Counter(x['section'] for x in c))"
```

COMPONENTS.json holds 501 entries. The generator collected license files for
459 of them. Another 26 entries have only declared metadata: the 25 direct
Ubuntu/build-stage entries and the Windows-only zip helper. Sixteen entries are
development-only. These are inventory entries, not unique installed packages;
dependencies may occur in several trees. `license-files-collected` means the
source file was retrieved, not that every upstream licensing statement was
legally validated.

The 297 npm production-tree entries (sections `npm-acp`, `npm-piacp`,
`npm-mcp` and `npm-reactmcp`) come from the four committed lockfiles.
The 87 pinned Python application packages were checked against PyPI release
metadata: 45 supplied SPDX expressions, all matching the declared expressions;
the other 42 need their legacy metadata and original files to be interpreted.
This comparison does not cover every dependency of global tools or binaries.

## Corrections to the registers

| Component | Version/source | SPDX expression | Status and obligation |
|---|---|---|---|
| Trustant | Repository source; headers and NOTICE.head | AGPL-3.0-or-later | Declaration agrees with LICENSE and .licenserc.yaml; review source delivery for binaries and modified network deployments. |
| skills | Commit recorded in COMPONENTS.json | Apache-2.0 | The checked-out LICENSE is Apache-2.0 (an earlier note here wrongly said AGPL; corrected 2026-11-26). Preserve the license; review any copied skills separately. |
| 7-Zip / 7zz | 2407; upstream 24.07 source license | LGPL-2.1-or-later AND BSD-3-Clause AND BSD-2-Clause AND LicenseRef-unRAR | Added the BSD-2-Clause portion and used the release-specific text. Review the unRAR restriction and source obligations; do not infer compatibility from the LGPL identifier alone. |
| Work Sans | Unpinned Google Fonts response | OFL-1.1 | Added the browser-fetched font and upstream copyright/license. Font binaries are not stored in the image. |
| JetBrains Mono | Unpinned Google Fonts response | OFL-1.1 | Added the browser-fetched font and upstream copyright/license. Font binaries are not stored in the image. |
| packages / openserverless-packages | Absent from .gitmodules and image staging | Previously Apache-2.0 | Removed the stale submodule entry. This says nothing about application-level packages downloaded independently. |
| zip helper | Windows-only ops prerequisite | Info-ZIP | Separated from the prerequisites used by the Linux image. |

The complete package/version/license/status/obligation list is in
[COMPONENTS.json](COMPONENTS.json). The hand-maintained selectors are in
[deps.manual.txt](deps.manual.txt); regenerate rather than editing output texts.

## Compatibility and attribution review

Permissive declarations in the Go and npm trees do not by themselves identify a
conflict with the project's AGPL declaration. Preserve the applicable MIT, ISC,
BSD and Apache notices and license terms. Apache-2.0 also specifies preservation
of relevant NOTICE attributions and notices of modifications. This review does
not establish the legal boundary of any combined work.

| Components | Review required before distributing a resolved image |
|---|---|
| Trustant, ACP and installer plugin (AGPL) | Determine and provide the corresponding source matching the actual artifacts, including relevant build/install inputs. |
| pglast (GPL), psycopg/psycopg-binary (LGPL), GPL/LGPL Ubuntu packages | Review the particular library/executable boundaries, source delivery, installation information and any replacement/relinking requirements. Merely installing an unmodified package does not prove completion of these obligations. |
| certifi, orjson, tqdm and other MPL-covered files | Identify the covered files and provide the applicable source availability notices for the distributed versions. |
| 7-Zip with unRAR restriction | Review the additional restriction separately; keep it distinct from permissive or LGPL-only components. |
| Node.js, Ollama and other downloaded runtimes | Inspect their bundled libraries and original notices; the top-level license is not an exhaustive license statement for the binary archive. |
| Font families and provider imagery | Keep font licenses separate from software licensing, and verify artwork ownership and trademark permissions independently. |

Primary texts consulted:
[AGPL-3.0-or-later](https://spdx.org/licenses/AGPL-3.0-or-later.html),
[LGPL-3.0-only](https://spdx.org/licenses/LGPL-3.0-only.html),
[Apache-2.0 section 4](https://www.apache.org/licenses/LICENSE-2.0),
[7-Zip 24.07](https://raw.githubusercontent.com/ip7z/7zip/24.07/DOC/License.txt),
[Work Sans](https://raw.githubusercontent.com/google/fonts/main/ofl/worksans/OFL.txt),
[JetBrains Mono](https://raw.githubusercontent.com/google/fonts/main/ofl/jetbrainsmono/OFL.txt),
and [pglast 7.21 metadata](https://pypi.org/pypi/pglast/7.21/json).
The component files in NOTICE are the evidence for component-specific notices;
the generic license texts are not a general compliance determination.

## Open coverage

No container digest, resolved image package list or complete transitive image
SBOM is asserted by this review. The following remain unresolved:

- Exact Ubuntu package versions, inherited base-image components and indirect
  apt dependencies. DEPS's Ubuntu expressions are declarations, not verified
  replacements for the installed `/usr/share/doc/<package>/copyright` files.
- Floating Node.js, ops, global npm and Python-tool versions and their
  transitive dependency trees. Inspect both Linux architectures and the actual
  artifacts retained in every final image layer.
- Extra libraries in downloaded binaries, including Ollama's shared libraries
  and platform-specific agent packages. Their complete redistribution notices
  and corresponding source have not been established here.
- Evidence of source delivery or a source offer covering the exact image. A
  homepage link or the existence of `apt-get source` alone is not proof of it.
- Whether every production lockfile dependency contributes to the bundled ACP
  output. A bundle manifest is needed to remove unused entries safely.
- The pglast aggregate entry collects libpg_query's license; its GPL declaration
  is also documented in PyPI metadata. A complete release-level attribution
  check for pglast and all statically bundled libraries remains open.
- Upstream provenance and permission for raster artwork and inline SVG icons.
  Repository-wide AGPL headers do not establish ownership of third-party logos.
  `web/js/xterm.css` also carries the repository's header before the upstream
  MIT notice; do not treat that as evidence of relicensing upstream code.

## Artwork without per-file provenance

Inline SVG icons in `web/app.html`, `web/applist.html` and `web/index.html`
(55 `<svg>` elements, 24x24 viewBox, 2px round-capped strokes) were compared on
2026-11-26 with the outline icons of Heroicons 0.4.2, 1.0.0 and 1.0.6, Feather
4.29.2 and Lucide 0.468.0 (path data, numbers rounded):

- 17 match Heroicons v1 outline paths (distinct icons: book-open, check, chevron-down,
  chevron-left, desktop-computer, document-text, duplicate, globe, light-bulb,
  pencil-alt, plus and trash). Heroicons is MIT, Copyright (c) 2020 Refactoring
  UI Inc. (Tailwind Labs).
- 12 are the animated loading spinner (circle plus `M4 12a8 8 0 018-8V0C5.373 0
  0 5.373 0 12h4z`), the common Tailwind CSS `animate-spin` example (MIT). Not
  compared with the upstream text.
- 26 are not byte-identical to any of these sets. At least two (terminal, home)
  are Heroicons v1 shapes with changed corner radii, so they are adapted
  Heroicons; the others were not individually traced and may be adapted or
  hand-drawn.

The Heroicons MIT notice is recorded in `legal/deps.manual.txt`, `CREDITS.md`
and the generated `NOTICE`. The owner confirmed on 2026-11-26 that the 26
non-identical icons are either first-party or adapted from Heroicons; no other
third-party source is known. Their individual authorship was not traced.

## Artwork reviewed on 2026-11-26

Decisions of the provenance review (task GOV02-ASSET-PROVENANCE). First-party
means confirmed by the repository owner, not inferred from the repository
history or its headers. `intro.png` and `web/wa-trustant.jpeg`, listed earlier
in this register, are no longer tracked and were removed from it. So are
`web/logo-trustant.png`, `web/trustant.png` (identical copies of
`web/trustant-head.png`), `web/trustant-logo.png` and
`web/trustant-logo-small.png`, which nothing referenced.

| Asset | SHA-256 | Decision |
|---|---|---|
| `web/trustant-head.png` | `6843d0682cbfb3deee6439bdb8211adb24b2a61b5b7e82a5c4eb7643c77a0540` | First-party Trustant mark (hexagon with a T). Confirmed by the owner. |
| `web/trustant-logo.svg` | `4634c3087e71f577325131fab2dd4faa285f1d6a679d66bd563b982c93a4990b` | First-party Trustant artwork, confirmed by the owner. |
| `web/favicon.ico` | `2fbe24d9549c597d3ef7bd777bce12d27043a7e99cc40db3ef827643b8241424` | First-party project asset, confirmed by the owner. Re-encoded on 2026-12-09 (favicon: 16/32/48 px; logos: 256-colour PNG, visually identical) to shrink the page; content and use unchanged. |
| `spec/git-pull-flow.svg` | `e565c6ced55777c900e0705d05e965b78aa2062ff9ce22fb055d3f9f116c270e` | First-party diagram of the project, confirmed by the owner. |
| `spec/trustant-auth-flow.svg` | `d3fd788f4551af8551fecca55f87692253633d07143f01a84aae6cb1a5000b55` | First-party diagram of the project, confirmed by the owner. |
| `spec/trustant-code-integration.svg` | `82ec9ac5cefd329ecb1994147da56cc2314b754ae473fa4e7c66705584ef22f4` | First-party diagram of the project, confirmed by the owner. |
| `web/ollama-head.png` | `a7924537e2887706baeba1556fa976d72576cc7f90265ff66ed2bb4cf6583825` | Logo of Ollama. Third-party mark of its owner; shown only to identify the Ollama Cloud option. No rights over it are granted by this project's license. Re-encoded on 2026-12-09 (favicon: 16/32/48 px; logos: 256-colour PNG, visually identical) to shrink the page; content and use unchanged. |
| `web/regolo-head.png` | `d134adfc9f3361d8780394d13ff4e010f3bc6b3f5f88670f86cbaeae31a05beb` | Logo of Regolo.AI. Third-party mark of its owner; shown only to identify the Regolo.AI option. No rights over it are granted by this project's license. Re-encoded on 2026-12-09 (favicon: 16/32/48 px; logos: 256-colour PNG, visually identical) to shrink the page; content and use unchanged. |
| `web/privateai-head.png` | `91abf5bdcfe2230ed51f267c49d5164f343f3c00d53fa803605e9fccb46c35b8` | Wordmark "Private AI" with a drawing of a device. Shown to identify the Private AI option. The author and source are not recorded in the repository; treated as a third-party mark, with no rights granted by this project's license, until the owner records its author. Re-encoded on 2026-12-09 (favicon: 16/32/48 px; logos: 256-colour PNG, visually identical) to shrink the page; content and use unchanged. |

## Artwork reviewed on 2026-11-25

Binary-review findings of the publication check were resolved as follows.

| Asset | SHA-256 | Decision |
|---|---|---|
| `splash.png` | `ff78f0950e3486108fd1324bb3c4846878750df88e6b4ec1ef7527e9a70e536c` | First-party artwork of the project (mascot and Trustant interface mock-up); provenance confirmed by the owner; losslessly recompressed with oxipng on 2026-12-02 (identical pixels, 2.1 MB to 1.7 MB). Removed from the repository on 2026-12-02 as unused. |
| `oplugins/setup/openserverless/web/os-logo-full-vertical-bg-white.png` | `2c59df59d2b700a5c7807a00832a48a2da0ad94dadc10ac0344716e08822cde0` | Logo of the Apache OpenServerless project, shipped with the vendored `oplugins` sources. It is a third-party mark: the Apache-2.0 license of those sources does not grant trademark rights (Apache-2.0 section 6), and Trustant does not use it as its own branding. |

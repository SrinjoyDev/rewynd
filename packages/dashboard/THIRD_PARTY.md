# Third-party code embedded in the dashboard

The dashboard is built into `core/internal/ui/static/` and embedded in the `rewynd` binary. This is
everything in it that rewynd did not write (NFR-018). The build strips licence comments from the
bundle (`legalComments: 'none'`), so this file is where the notices live. `pnpm --filter
@rewynd/dashboard check:third-party` fails when the embedded packages change and this file does not.

## Runtime packages

The three runtime dependencies in `package.json`, pinned exactly, and what they depend on, as the
frozen lockfile installs them.

| Package | Version | Licence | Copyright | Source |
| --- | --- | --- | --- | --- |
| preact | 10.29.8 | MIT | Copyright (c) 2015-present Jason Miller | https://github.com/preactjs/preact |
| @preact/signals | 2.11.4 | MIT | Copyright (c) 2022-present Preact Team | https://github.com/preactjs/signals |
| @preact/signals-core | 1.14.5 | MIT | Copyright (c) 2022-present Preact Team | https://github.com/preactjs/signals (a dependency of @preact/signals) |
| preact-iso | 2.12.2 | MIT | Copyright (c) 2020 The Preact Authors | https://github.com/preactjs/preact-iso (only its router is bundled) |

Each is distributed under the MIT License: permission is granted, free of charge, to any person
obtaining a copy of the software to deal in it without restriction, provided the copyright notice
and the permission notice are included; the software is provided "as is", without warranty of any
kind. The full text is in each package's `LICENSE` file.

## Fonts

IBM Plex Sans (400, 600) and IBM Plex Mono (400, 500), latin subsets in WOFF2, are served by the
core itself, never from a font service (NFR-007). They are licensed under the SIL Open Font License
1.1; the copyright notices and the licence text are in `src/fonts/OFL.txt`.

| File | SHA-256 |
| --- | --- |
| `ibm-plex-sans-latin-400-normal.woff2` | `3b646991d30055a93a4ecc499713d4347953a74a947ecab435ab72070cbdab0e` |
| `ibm-plex-sans-latin-600-normal.woff2` | `8960851d691c054ed38e259bdcf1a6190d157b4203ed5bb32c632a863fb8ec2f` |
| `ibm-plex-mono-latin-400-normal.woff2` | `08949f728dc52d528e69b1667d15c89a5686a4ee9a296ff90983985f99c380f7` |
| `ibm-plex-mono-latin-500-normal.woff2` | `01d285447409c8a588692162439a038b8cbd7871309ee20267b0d2d91c6e8e22` |

They are the files of the same names under `files/` in the npm packages `@fontsource/ibm-plex-sans`
5.3.0 (`sha512-CbE4CbbEEZJX860XyUiRpsksXIQR8Rp2XDva2VO53NJox9tVNtusrysd2x5YkUEY3ErQ66W1IiiQL8/wihhw5w==`)
and `@fontsource/ibm-plex-mono` 5.3.0
(`sha512-eTgnZjZEGk1QtD3ZstF+Vclo2HLAni8YMy34/DxllwZvyz1lR/1RF/xTiAquOBO7MvqBx8D2Ig2WCPMVfdZu7Q==`),
copied unchanged. Those packages are not dependencies: the files are committed here.

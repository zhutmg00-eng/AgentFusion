# Vendored preview parsers

These third-party browser bundles are served locally from `/static/vendor/`
and lazy-loaded by `web/js/preview.js` only when a file of that type is
previewed. Nothing here talks to the network at runtime.

| Path | Project | Version | License | Source |
| --- | --- | --- | --- | --- |
| `pdfjs/` | [pdf.js](https://github.com/mozilla/pdf.js) | 6.5.438 | Apache-2.0 (`pdfjs/LICENSE`) | `pdfjs-dist` npm package `build/pdf.min.mjs`, `build/pdf.worker.min.mjs`, `cmaps/`, `standard_fonts/`, `wasm/`, `iccs/` |
| `mammoth.browser.min.js` | [Mammoth.js](https://github.com/mwilliamson/mammoth.js) | 1.13.1 | BSD-2-Clause (`LICENSE-mammoth.txt`) | `mammoth` npm package |
| `pptx-preview.umd.js` | [pptx-preview](https://www.npmjs.com/package/pptx-preview) | 1.0.7 | ISC | `pptx-preview` npm package `dist/pptx-preview.umd.js` |
| `xlsx.full.min.js` | [SheetJS Community Edition](https://sheetjs.com/) | 0.18.5 | Apache-2.0 (`LICENSE-xlsx.txt`) | `xlsx` npm package `dist/xlsx.full.min.js` |

`web/vendor` is excluded from the zero-emoji UI scan in
`tests/no_emoji_ui.test.mjs` because these are upstream bundles, not UI copy.

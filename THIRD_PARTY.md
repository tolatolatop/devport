# Third-party components

## Bundled browser assets

| Component | Version | Files and license |
| --- | --- | --- |
| [xterm.js](https://github.com/xtermjs/xterm.js) | `@xterm/xterm` 6.0.0 | `web/vendor/xterm.mjs`, `xterm.css`, [MIT license](web/vendor/xterm.LICENSE) |
| xterm.js FitAddon | `@xterm/addon-fit` 0.11.0 | `web/vendor/addon-fit.mjs`, [MIT license](web/vendor/fit.LICENSE) |
| [Lucide](https://github.com/lucide-icons/lucide) | `lucide-static` 1.96.0 | A selection of icons combined into `web/vendor/icons.svg`. [License notices](web/vendor/lucide.LICENSE) |
| [Space Grotesk](https://github.com/floriankarsten/space-grotesk) | `@fontsource-variable/space-grotesk` 5.3.1 | Latin variable font, `web/vendor/space.woff2`, [SIL OFL 1.1](web/vendor/space.LICENSE) |
| [IBM Plex Mono](https://github.com/IBM/plex) | `@fontsource/ibm-plex-mono` 5.3.2 | Latin medium font, `web/vendor/plex.woff2`, [SIL OFL 1.1](web/vendor/plex.LICENSE) |

## Go modules and external programs

[go.mod](go.mod) and [go.sum](go.sum) identify Go modules and pinned versions. The source tree contains no vendored Go module code. Use `go version -m bin/devport` and `go list -m all` to inspect dependencies. Anyone distributing a compiled build should retain the relevant license notices for linked dependencies.

Docker, workspace images, OpenSSH, PostgreSQL, MySQL, Git, Chromium and the optional Coder comparison executable are separate programs provided by the operator. No Coder server, enterprise package, product key, workspace image or model is distributed here. Third-party project and product names identify integrations and compatibility targets.

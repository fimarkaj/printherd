# Vendored browser libraries

Embedded into the binary with `go:embed` (see `internal/web/server.go`) and served under
`/static/vendor/`. No npm, no build step: each file is copied unchanged from a pinned release.
Exactly one library is vendored, for the 3D G-code view only.
Bump by downloading a new version into a new versioned folder, recording it here, and
changing the import in `../gcode-view.js`.

| Library | Version | License | Source | Files |
|---|---|---|---|---|
| three.js | 0.170.0 (r170) | MIT (`three-0.170.0/LICENSE`) | https://registry.npmjs.org/three/-/three-0.170.0.tgz (https://github.com/mrdoob/three.js/releases/tag/r170) | `package/build/three.module.min.js`, `package/LICENSE` |

sha256:

```
4a608a355dcaba72e0e5383cdc814303f5b6060b43c238cdf6932dceb699238d  three-0.170.0.tgz (npm shasum 6087f97aab79e9e9312f9c89fcef6808642dfbb7, matches the registry)
08fd7545d13d2c7fb65ab691530a802dafefd638596501854f267d0fb13c39e7  three-0.170.0/three.module.min.js
4c40a1ef62450b857c3b2aaf294936304cd552d965fbcd9d32d4c5bcf4ba4454  three-0.170.0/LICENSE
```

Why not gcode-preview: it was evaluated first (MIT, v2.18.0). It depends on three.js and
lil-gui (two more libraries), parses on the main thread, and steps progress by layer, not by
byte. printherd's own `../gcode-worker.js` parses in a Web Worker and maps every line segment
to its byte offset, which is what "printed so far = bytes acknowledged" needs.

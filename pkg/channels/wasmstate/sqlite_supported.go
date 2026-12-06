//go:build (windows && (386 || amd64 || arm64)) || (darwin && (amd64 || arm64)) || (linux && !android && (386 || amd64 || arm || arm64 || loong64 || ppc64le || riscv64 || s390x)) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64)) || (illumos && amd64)

package wasmstate

import _ "modernc.org/sqlite"

const sqliteAvailable = true

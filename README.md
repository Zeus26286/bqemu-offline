# bqemu-offline

Monorepo of three modified Go modules that depend on each other:

```
go-googlesql  ->  googlesqlite  ->  bigquery-emulator
```

| Folder               | Module path                        |
|----------------------|------------------------------------|
| `go-googlesql/`      | `github.com/goccy/go-googlesql`    |
| `googlesqlite/`      | `github.com/goccy/googlesqlite`    |
| `bigquery-emulator/` | `github.com/goccy/bigquery-emulator` |

Each folder was imported with its full git history (`git subtree`).

## Why this exists

The modified modules are wired together by relative path, so a build
never fetches them from GitHub. Every other dependency is an ordinary
public module and comes from whatever `GOPROXY` is configured (for
example a Nexus proxy of the public Go module mirror).

- `go.work` at the root links the three folders.
- `googlesqlite/go.mod` and `bigquery-emulator/go.mod` also `replace`
  the sibling modules with `../<folder>`, so a folder still builds on its
  own (`GOWORK=off`).

## Requirements

- Go 1.25 or newer. If the local Go is older, Go downloads the
  `golang.org/toolchain` module through `GOPROXY`; if the proxy does
  not serve it, install Go 1.25 directly.
- A `GOPROXY` that serves public modules. If `sum.golang.org` is not
  reachable, set `GOSUMDB` to a mirror or `GOSUMDB=off`.

## Build

```sh
go build ./go-googlesql/... ./googlesqlite/... ./bigquery-emulator/...
go build -o bin/bigquery-emulator ./bigquery-emulator/cmd/bigquery-emulator
```

## Notes

- The `.github/` folders inside each module are kept from the original
  repositories; GitHub Actions only runs workflows from the root
  `.github/`, so they are inactive here.

# Nothing goes around the ports

Combine's core reaches Git, files, processes, the network, SQL, settings files
and other services only through ports. `internal/domain/port_imports_test.go`
checks this for all Go code outside tests.

## The rule

| Code | May use of Combine | I/O |
|---|---|---|
| `internal/domain` | `internal/domain` only | none; standard library only |
| `internal/pure` | `internal/domain` only | none |
| `internal/app` | `internal/domain`, `internal/app`, `internal/pure` | none |
| Adapters that call the core: `httpapi`, `ssh`, `ssh/cmd`, `jobs`, `stats` | `internal/domain`, `internal/app`, shared packages | their own transport; no processes, SQL, files or outgoing HTTP |
| Adapters that the core calls: the rest of `internal/infra`, and `internal/config` | `internal/domain`, shared packages | yes, that is their job |
| Commands: `cmd/...`, and the Git hooks in `internal/githook` | `internal/domain`, `internal/app`, `cmd/...`, `internal/githook`, `internal/runtime`, `internal/infra/apiclient`, shared packages | the user's files, terminal and variables, and HTTP to a running Combine; no processes or SQL |
| Where the server starts: `cmd` itself, `internal/runtime` and `pkg/embed` | everything, to create and connect adapters | the server's own process, files and HTTP; no other processes or SQL |

- An adapter never uses another adapter, except in the decided cases below. What
  two of them need is an action of the core, a port, or a pure helper in the
  domain.
- `internal/pure` may be used by everything except the domain and the adapters
  of the app state module.
- **The domain imports only Go's standard library** and other packages in
  `internal/domain`. There are no exceptions, also not for a pure library or for
  generated Proto types. Tests may import more.
- Pure helpers (checks of names, IDs and formats) belong in the domain, not
  behind a port. If one needs a library, it belongs in the package in
  `internal/app` that uses it, or in `internal/pure` if adapters need it too.
  Don't write the library again to keep the helper in the domain.
- `net/http` and `os` are refused in the core even for a status constant or an
  error value. Use a domain type or error, or `io/fs` for `fs.ErrNotExist`.
- A library's type doesn't appear in a port. Use a domain type instead and
  translate it outside the domain: `domain.AuthorizedKey` for an SSH key, the
  canonical string for a UUID, `domain.ProxySettings` for proxies.
- A module or standard package that the core doesn't use yet is refused until
  somebody decides whether it does I/O and adds it to `coreNames`.

### Decided cases

- **Shared packages** are technical, and decide and do nothing for Combine:
  - `accesslog`: the fields of the access log. The API and the SSH server write
    the same kind of entry, and logging isn't behind a port.
  - `version`: the build's version.
  - `clienttls`: TLS settings and HTTP clients made from certificate files. The
    adapters for Hive, webhooks, OIDC and Combine's own API need the same ones.
    The core never sees a connection, so there is nothing for a port to describe.
  - `certexpiry`: ends a TLS connection when the client's certificate expires.
    The API's listener and the check of certificates both need it. It belongs to
    the transport; who a certificate stands for is decided in the core.
- **`internal/pure`** has the helpers without I/O that need a library and that
  both the core and adapters use:
  - `sshkey`: parses SSH public keys and makes their fingerprints.
  - `sanitize`: strips terminal escape codes from names and descriptions.
- **`internal/infra` itself** picks SQLite or Postgres for an address, so it
  uses those two adapters.
- **`sqlite` and `postgres` use `forgecreds`,** the SQL for stored forge
  credentials that both databases share. Nothing else may use it except the
  code that starts the server.
- **`httpapi` uses `web`,** the built web UI that it serves.
- **`internal/app/appstate` has its ports itself,** and its adapters in
  `internal/app/appstate/adapters`, because it will move to a service of its own.
  They use nothing else of Combine, and only the code that starts the
  server connects them.
- **Logging and Prometheus counters** stay usable in the core. A logger is
  passed in, and counters live in memory until the `stats` adapter serves them.
- **The clock and random numbers** aren't behind ports either.

## The check

There are no exceptions, and no list to add one to. New code needs a port.

The test reads the source without type information. It sees `git.Open`, but not
a method called on a Git repository that another function returned. Reviews must
catch those until the core stops returning types of adapters.

## Add a port

1. **Look for an existing one** in `internal/domain` first.
2. **Define the interface in `internal/domain`,** in terms of what Combine needs
   ("the changed files between two commits"), not of the library. Give it only
   the methods that are used today, with domain types and domain errors.
3. **Implement it in an adapter** in `internal/infra/<name>`, with a compile-time
   check: `var _ domain.Thing = (*Adapter)(nil)`. Translate the library's errors
   to domain errors there.
4. **Take it as an argument** in the constructor of the code in `internal/app`
   that uses it. Don't put it in the context.
5. **Create and connect the adapter in `internal/runtime`,** which `cmd` and
   `pkg/embed` both start the server with.
6. **Test the core with a fake,** and the adapter against the real thing. If a
   port has several adapters, share their tests, as `forge/forgetest` and
   `storetest` do.

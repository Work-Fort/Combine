# Nothing goes around the ports

Combine's core reaches Git, files, processes, the network, SQL, settings files
and other services only through ports. `internal/domain/port_imports_test.go`
checks this for all Go code outside tests.

## The rule

| Code | May use of Combine | I/O |
|---|---|---|
| `internal/domain` | `internal/domain` only | none |
| `internal/app` | `internal/domain`, `internal/app` | none |
| Adapters that call the core: `httpapi`, `ssh`, `ssh/cmd`, `jobs`, `stats` | `internal/domain`, `internal/app`, shared packages | their own transport; no processes, SQL, files or outgoing HTTP |
| Adapters that the core calls: the rest of `internal/infra`, and `internal/config` | `internal/domain`, shared packages | yes, that is their job |
| Commands: `cmd/...` | `internal/domain`, `internal/app`, `cmd/...`, `internal/infra/apiclient`, shared packages | the user's files, terminal and variables, and HTTP to a running Combine; no processes or SQL |
| `cmd` itself, where the server starts | everything, to create and connect adapters | the server's own process, files and HTTP; no other processes or SQL |

- An adapter never uses another adapter, except in the decided cases below. What
  two of them need is an action of the core, a port, or a pure helper in the
  domain.
- Pure helpers (checks of names, IDs and formats) belong in the domain, not
  behind a port.
- `net/http` and `os` are refused in the core even for a status constant or an
  error value. Use a domain type or error, or `io/fs` for `fs.ErrNotExist`.
- A module or standard package that the core doesn't use yet is refused until
  somebody decides whether it does I/O and adds it to `coreNames`.

### Decided cases

- **Shared packages:** `accesslog` (fields of the access log) and `version`
  (the build's version) are technical, and decide and do nothing for Combine.
- **`internal/infra` itself** picks SQLite or Postgres for an address, so it
  uses those two adapters.
- **`sqlite` and `postgres` use `forgecreds`,** the SQL for stored forge
  credentials that both databases share. Nothing else may use it except `cmd`.
- **`httpapi` uses `web`,** the built web UI that it serves.
- **`internal/app/appstate` has its ports itself,** and its adapters in
  `internal/app/appstate/adapters`, because it will move to a service of its own.
  They use nothing else of Combine, and only `cmd` connects them.
- **Logging and Prometheus counters** stay usable in the core. A logger is
  passed in, and counters live in memory until the `stats` adapter serves them.
- **The clock and random numbers** aren't behind ports either.

## The list of old cases

`internal/domain/port_exceptions_test.go` has every use that existed when the
rule came in, under the work item that removes it. A line is a file, the
package it uses, and the names it uses of it, with how often:

```
internal/app/settings/definitions.go internal/infra/git RefFormatFiles RefFormatReftable*2 ValidateRefFormat
```

- A listed import excuses nothing else: another name, one more use of the same
  name, or another file fails the test.
- An entry that isn't needed any more fails too, so remove it with the use. If
  you move or rename a file, change its path.
- Don't add entries. New code needs a port.

`wi_efee2aba` removes the last entries and then the list.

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
5. **Create and connect the adapter in `cmd`,** where the server starts.
6. **Test the core with a fake,** and the adapter against the real thing. If a
   port has several adapters, share their tests, as `forge/forgetest` and
   `storetest` do.
7. **Remove the entries** you fixed from the list.

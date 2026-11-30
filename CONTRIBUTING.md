# Contributing

Thanks for helping. Bug reports, corrections of a price or a resource type, new collectors and docs fixes are all
welcome.

## Before you start

- **Small fix** (typo, docs, a clear bug): open a pull request directly.
- **Anything bigger** (a new provider, a new resource type, a change of the page): open an issue first so that we can
  agree on the approach.
- **Security issue**: do not open a public issue; see [SECURITY.md](SECURITY.md).

## Setup

```sh
git clone https://github.com/moveinfra/costmap
cd costmap
make check          # gofmt, go vet, go test, go test -race
bin/costmap demo    # after make build: the page with made-up data, no cloud account needed
```

No test calls a real cloud unless `COSTMAP_LIVE=1` is set. The JavaScript tests of the page run inside `go test` when
Node is installed.

## Pull requests

- One topic per pull request, with a short description of what changes for users.
- `gofmt -l .` prints nothing; `go vet ./...`, `go test ./...` and `go test -race ./...` pass. CI checks all of this.
- New behaviour has a table test that runs offline (fakes of the interfaces, `httptest` servers, fixtures in
  `testdata/`).
- No new module dependencies: standard library plus what `go.mod` already requires.
- The README is tested against the code (`docs/readme_test.go`): when a number, a command or a flag changes, the README
  changes in the same pull request.

## Ground rules for the tool

These keep it safe to point at anyone's cloud account:

1. **Read-only.** Only List, Describe and Get calls on AWS, only GET requests on UpCloud. Never Cost Explorer, never
   anything that enrols, enables or writes. `docs/iam-policy.json` holds the actions the code calls and no other; a
   test derives them from the source.
2. **Never a silent zero.** A resource without a usable price is "not priced" with a reason; a failed or denied call
   is "not scanned". Estimates are labelled with their basis, formula and source.
3. **No secrets where they can leak.** Not in logs, files, URLs, errors or structs that get printed.
4. **No network calls of its own** besides the cloud APIs, the price lists and the ECB rate: no telemetry, no update
   check.

## Commit messages

Short imperative subject (`Price EFS One Zone storage`), a body when the reason is not obvious.

## Licence

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE).

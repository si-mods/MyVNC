# Contributing to MyVNC

Bug reports and ideas go to [GitHub issues](https://github.com/si-mods/MyVNC/issues). For a larger change, open an issue first, so that the approach is agreed before you write the code.

By taking part you agree to the [code of conduct](CODE_OF_CONDUCT.md).

## Build and test

You need Go 1.27 or later. The Mac Companion host in `companion/macos` also needs macOS 14 or later and Swift 5.9 or later.

```sh
go tool mygo dev     # run with live reload
go tool mygo build   # build the app into build/
```

Before you open a pull request, run what CI runs:

```sh
gofmt -l .           # must print nothing
go vet ./...         # CI sets CGO_ENABLED=0
go test ./...
```

For a change of the Mac Companion host, also run `swift test` in `companion/macos`.

The tests render the UI offscreen and open no windows.

## Text in the app

Every text is in both `locales/en.json` and `locales/zh-Hans.json`. Change both, then run:

```sh
go tool mygo generate
```

## Source files and dependencies

- Every Go, Swift, Objective-C and header file starts with `// SPDX-License-Identifier: GPL-2.0-or-later`, with a blank line before the package clause or its documentation. A test checks this.
- Code taken from another project keeps its copyright notice in the file's header, and the project is listed in [README.third-party.md](README.third-party.md). Its license must be compatible with GPLv3.
- After a change of the dependencies, run `go run ./tools/notices` and update the list in README.third-party.md. A test fails when a linked module is missing.

## Pull requests

- Title: `type(scope): what changes`, such as `fix(rdp): keep the size after a reconnect`.
- Say what changes for the user and why, and how you checked it: what you ran, on which systems, and what you did not check. Add pictures for UI changes.
- Leave `CHANGELOG.md` and the version in `mygo.json` alone; release pull requests change them.
- No passwords, keys or private addresses in code, logs or pictures.

## License of contributions

MyVNC is licensed under GPL-2.0-or-later. By contributing, you agree that your contribution is licensed under the same terms, and you confirm that you have the right to submit it.

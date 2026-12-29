# Releasing MyVNC

A release has a Windows build (amd64) and a macOS build (arm64). Both come from
the same tag.

## Workflows

| File | Runs on | Does |
|---|---|---|
| `.github/workflows/build.yml` | called by the other two | checks, tests and builds both platforms |
| `.github/workflows/ci.yml` | pushes to `main`, PRs to `main` | `build.yml` |
| `.github/workflows/release.yml` | `v*` tags, or by hand | `build.yml`; on a tag it also publishes the release and tells the package repos |

`build.yml` has two jobs:

- `build` (Windows): gofmt, `go vet` and `go test`, then
  `go tool mygo build -platform windows/amd64`. The run summary lists skipped
  tests.
- `build-macos`: `swift test` and a release build of the Mac Companion host in
  `companion/macos`, then `go tool mygo build -platform darwin/arm64`, which puts
  `myvnc-host` into the app.

Each job uploads its files as an artifact that is kept for 7 days.

Pushes, PRs from this repo and tags build on self-hosted Windows and Mac runners.
PRs from forks build on GitHub's runners, because code from a fork must never run
on a self-hosted machine.

## Cut a release

1. Set `version` in `mygo.json` and add a `## <version>` section to
   `CHANGELOG.md`. The build fails without that section; it becomes the release
   notes in the update window. Merge to `main`.
2. Run the [installer test](#installer-test) by hand. The release build skips it.
3. `git tag vX.Y.Z && git push origin vX.Y.Z`. The build fails if the tag differs
   from `mygo.json`, or if a platform has no update manifest.
4. `release.yml` creates a draft, uploads every file, then publishes it as the
   latest release. So `releases/latest` never lacks a manifest.

The release then has these files:

| | Windows | macOS |
|---|---|---|
| Download | `MyVNC-Setup-<ver>-amd64.exe` (installer), `MyVNC-<ver>-amd64.exe` | `MyVNC-<ver>-arm64.dmg` |
| Update manifest | `update-windows-amd64.json` | `update-darwin-arm64.json` |
| Update archive | `myvnc-<ver>-windows-amd64.tar.gz` | `myvnc-<ver>-darwin-arm64.tar.gz` |
| Delta updates | `myvnc-<old>-to-<ver>-windows-amd64.delta` | `myvnc-<old>-to-<ver>-darwin-arm64.delta` |

`SHA256SUMS.txt` covers all of them.

### Betas

A version with a hyphen, such as `1.0.0-beta.1`, is a beta; the steps are the same.
It is published as a GitHub prerelease, so `releases/latest` stays at the newest
stable version: stable copies, the Homebrew tap and the Scoop bucket do not get it.
Copies whose update channel is Beta (Settings → Updates, and the default of an
installed beta) get it, and the stable version that follows it. Copies older than
1.0.0-beta.1 have no channel setting: their users install the first beta by hand.

### Package managers

`si-mods/homebrew-tap` and `si-mods/scoop-bucket` read the latest release and
`SHA256SUMS.txt` every 6 hours. With the repository secret `PACKAGE_REPOS_TOKEN` (a
fine-grained token with `contents: write` on both repos), `release.yml` starts them
right after a stable release.

## Signing on macOS

The `build-macos` job signs when these repository secrets are set:

- `MACOS_DEVELOPER_ID_P12` and `MACOS_DEVELOPER_ID_P12_PASSWORD`: the Developer ID
  certificate, the P12 file in base64. The app and `myvnc-host` are signed with it.
- `ASC_KEY_P8`: an App Store Connect key. On tags it also has Apple notarize the
  build.

The job imports the certificate into a temporary keychain and changes `mygo.json`
only for that build. Then it checks the signatures of the app and of `myvnc-host`,
and on tags the notarization ticket of the disk image. The signing identity, the key
ID and the issuer ID stand in `build.yml`; change them there with the certificate or
the key.

Without the certificate the app is signed ad hoc, and Gatekeeper accepts it only on
the Mac that built it. Builds of fork PRs are like that.

## Signing on Windows

Windows builds are unsigned at present, so SmartScreen warns. The workflow is ready
for a PFX certificate. When the secret `WINDOWS_CERTIFICATE` exists, CI adds the
certificate to `mygo.json` for that build:

```sh
base64 -w0 code-signing.pfx | gh secret set WINDOWS_CERTIFICATE -R si-mods/MyVNC
gh secret set WINDOWS_CERTIFICATE_PASSWORD -R si-mods/MyVNC
```

mygo then signs `MyVNC.exe`, the installer and the uninstaller with `signtool` from
the Windows SDK, which the runner needs. CI fails when an exe has no signature. Never
commit the PFX.

A cloud service such as Azure Trusted Signing has no PFX. It needs another "Enable
code signing" step, which sets `windows.signCommand` in `mygo.json` to a command with
`%1` as the file. `certificate` and `signCommand` exclude each other. See
`docs/distribution.md` (Code signing) in mygo.

## Installer test

`.github/scripts/test-installer.ps1 -Installer <Setup.exe>` installs silently into a
temporary folder, starts `MyVNC.exe`, checks that it still runs after 3 seconds, ends
it, uninstalls silently, and checks that the exe and the uninstall entry in the
registry are gone. It refuses to run for a Windows user who has MyVNC installed.

CI runs it only on GitHub's runners, so only for PRs from forks. Before a release, run
it by hand as a Windows user without MyVNC. It does not test an upgrade over an older
version.

## Automatic updates

Installed copies on both platforms update themselves from the signed releases of this
repo (`updates.github` in `mygo.json`). They look for a new version soon after the app
starts and then once a day, unless the user turned that off.

- Tag builds sign the updates with the secret `MYGO_UPDATER_PRIVATE_KEY`. Other builds
  get no key and write no update files. The public key is `updates.publicKey` in
  `mygo.json`.
- mygo writes delta updates from up to three earlier published versions of the same
  platform. Prereleases do not count.
- Losing the private key strands installed copies: they accept only updates signed with
  it. Keep a backup in a password manager. The local copy is in `mygo/update-keys` in
  your configuration directory.
- Versions before 0.0.26 have no updater. Their users install a newer version by hand.

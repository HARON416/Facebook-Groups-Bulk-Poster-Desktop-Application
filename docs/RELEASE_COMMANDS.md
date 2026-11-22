# Release command reference

### Local releases from Linux

GitHub can be used only for source control. `make release-local` builds Linux
x64, Windows x64, macOS Apple Silicon, and macOS Intel on this Linux computer.
It does not use GitHub Actions, artifact storage, `gh`, commits, or pushes.
It includes current local source edits. Frontend, tour, release, and Go checks
run before building. Builds run sequentially because platform tasks share the
frontend and `bin` outputs.

Install Docker Engine, NSIS (`makensis`), the Go/Node/Wails toolchain, and the
GTK4/WebKit development dependencies listed by `make doctor` and the [development setup](../README.md#development-setup). Also install
[Apple Codesign's `rcodesign`](https://gregoryszorc.com/docs/apple-codesign/stable/apple_codesign_getting_started.html)
on your PATH (or in `.tools/bin`) for portable ad-hoc Mac app signing. With Rust
installed, `cargo install --locked apple-codesign --version 0.29.0` installs the
pinned signer. Prebuilt Linux binaries are also available from that project's
releases.

On Ubuntu, install and start Docker once:

```sh
sudo apt-get install -y docker.io docker-buildx
sudo systemctl enable --now docker
sudo usermod -aG docker "$USER"
```

Log out and back in after adding yourself to the Docker group. `docker info`
must succeed as your normal user before continuing. Then, from the repository
root:

```sh
make setup-cross                    # One-time Docker image setup
make release-local-check            # Check tools without bumping or building
make release-local                  # Bump patch locally and build all targets
```

The Dockerfile uses heredocs and requires BuildKit. `make setup-cross` invokes
`docker buildx build --load` so the resulting `wails-cross` image is available to
the packaging tasks. If setup reports `COPY failed: no source files were specified`
at a `COPY <<...` step, install `docker-buildx` and rerun setup; the legacy Docker
builder cannot parse that syntax.

Choose the next command according to what you need; each new release command
bumps the patch version unless `BUMP=none` is supplied:

```sh
make release-local PUBLISH=1          # New release: build and publish to Bunny
make publish-local                   # Publish the release already built locally
make release-local BUMP=none PUBLISH=1 # Resume a failed build of unchanged source
```

`BUMP=minor`, `BUMP=major`, and `VERSION=X.Y.Z` select the version policy.
Version metadata is updated locally; commit it with your changes when ready.
Failures preserve the selected version and completed, checksum-verified targets.
Retries require unchanged source. After edits, use a new, unused version higher
than every previously built or published version; preserve the old build records. Completed releases stay in
`bin/releases/<version>/`. After successful publication, older local releases
and generated staging copies up to that version are removed. The current
release's packages, update feeds, and build record remain for retries. Build-only
runs and failed publications preserve previous packages. Small build records
and feed manifests from older versions may remain. Bunny keeps the latest two
completed versioned releases, as described under publishing below.
Local build records
and staging live in `bin/local-release/<version>/` and
`bin/releases/ci-local-<version>/`. Release and publish locks prevent concurrent
local release commands.

Mac downloads use **`.app.zip` instead of `.dmg`** because the pinned Wails
version's DMG task requires macOS. Extract the ZIP and move Postika.app to
Applications. Both architectures are ad-hoc signed with `rcodesign`; these are
not Apple Developer ID signatures or notarization. Gatekeeper first-launch
approval is still required, as with the current unsigned distribution. Signed
update feeds continue using the existing `.app.zip` payloads and existing
`.update-keys/updater.key`. The website metadata automatically links to the ZIPs.
The existing Homebrew cask template assumes DMGs and must be adapted separately
before using it for a ZIP-based release.

`PUBLISH=1` reads the existing ignored `.env` Bunny settings and checks the
signing key and storage connection before changing the version or building.
Use `make publish-local` to retry uploading a completed release without rebuilding.
Publishing uploads to Bunny and updates local website metadata; deploying the
website remains a separate step. Docker cross-compilation uses the macOS SDK;
review Apple's SDK terms as described in the
[Wails cross-platform guide](https://v3.wails.io/guides/build/cross-platform/).

### Artifact locations for hosting

The local release download set is:

| OS | Downloads to host |
| --- | --- |
| Windows x64 | Installer `.exe` and portable `.zip` |
| macOS Apple Silicon | arm64 `.app.zip` |
| macOS Intel | amd64 `.app.zip` |
| Linux x64 | `.AppImage`, `.deb`, `.rpm`, and Arch `.pkg.tar.zst` |

Optional native/CI releases also include macOS DMGs. The existing Homebrew cask
template uses those DMGs and needs adapting before publishing a ZIP-based cask.
For automatic updates, also host the raw Windows application `.exe` and the JSON
update manifests. The same architecture-specific macOS app ZIPs serve downloads
and automatic updates.
Linux updates use the same packages as the public downloads. Include release
checksums and the license alongside the artifacts.

MSIX, universal macOS builds, and standalone Linux ELF downloads are outside
the initial public release set.

The paths below are relative to the repository root, using the default `bin/`
output directory. They describe build outputs; a file's presence alone does not
mean it is the latest build or has passed release testing.

| Target | Format | Local build output | Hosting use |
| --- | --- | --- | --- |
| Windows x64 | NSIS setup EXE | `bin/postika-amd64-installer.exe` | First-install download |
| Windows x64 | Portable ZIP | `bin/postika-windows-amd64-portable.zip` | First-install download |
| Windows x64 | Raw application EXE | `bin/postika.exe` | In-app update payload for both Windows distributions |
| macOS Apple Silicon | DMG | `bin/postika.dmg` | Optional macOS/CI output; used by the existing Homebrew cask template |
| macOS Apple Silicon | App bundle | `bin/postika.app/` | Input to app ZIP packaging; also DMG packaging on macOS |
| macOS Apple Silicon | App-bundle ZIP | `bin/postika-darwin-arm64.app.zip` | Local release download and in-app update payload |
| macOS Intel | DMG | `bin/postika.dmg` | Optional macOS/CI output; used by the existing Homebrew cask template |
| macOS Intel | App bundle | `bin/postika.app/` | Input to app ZIP packaging; also DMG packaging on macOS |
| macOS Intel | App-bundle ZIP | `bin/postika-darwin-amd64.app.zip` | Local release download and in-app update payload |
| Linux x64 | AppImage | `bin/postika-x86_64.AppImage` | First-install download and in-app update payload |
| Linux x64 | DEB | `bin/postika.deb` | First-install download and in-app update payload |
| Linux x64 | RPM | `bin/postika.rpm` | First-install download and in-app update payload |
| Linux x64 | Arch package | `bin/postika.pkg.tar.zst` | First-install download and in-app update payload |
| Linux x64 | Standalone ELF | `bin/postika` | Optional raw-binary download and its separate update feed |

Additional targets are separate from the unsigned release set:

- **Windows MSIX:** `wails3 task windows:create:msix:package ARCH=amd64`
  produces `bin/postika-amd64.msix`. It is excluded from `package:all` and the
  current public hosting plan because normal distribution requires signing.
- **macOS universal app:** `wails3 task darwin:package:universal` produces
  `bin/postika.app/` containing both architectures. The current download/update
  plan uses separate arm64 and amd64 builds.
- **Homebrew:** `build/homebrew/postika.rb.tmpl` is the release template, not a
  generated installer. Fill its version and DMG checksums, then publish it as
  `Casks/postika.rb` in a tap. It points to the same hosted, architecture-specific
  DMGs listed above.

For distribution, use the verified, versioned files in `bin/releases/<version>/`
created by `make release-local` (or downloaded by the optional `make release-all`
path). The raw build outputs above can be overwritten by the next architecture
or platform build. `make package-all` packages only the
current OS; it is not needed again after a successful all-OS release.

### Publishing a release to Bunny

The main release flow is **local Linux build → Bunny**. The computer builds all
four targets, verifies checksums, signs update feeds with the existing key, and
uploads directly to Bunny. GitHub is only needed if you choose the optional
Actions workflow above.

#### First-time publishing setup

1. Complete the Docker and signer setup in [Local releases from Linux](#local-releases-from-linux).
2. If `.env` does not exist, copy `.env.example` to `.env`. Keep an existing `.env`;
   do not overwrite its credentials. Configure the Frankfurt Storage HTTP API:

   ```dotenv
   BUNNY_STORAGE_ZONE=postika-desktop-application
   BUNNY_STORAGE_HOST=storage.bunnycdn.com
   BUNNY_STORAGE_PASSWORD=your-storage-zone-password
   ```

   Use the Storage Zone password. `de-s3.storage.bunnycdn.com` is the separate S3
   endpoint; this uploader uses the HTTP endpoint without an `https://` prefix.
3. Restore and privately back up the existing `.update-keys/updater.key`. Keep
   `internal/updateauth/public-key.pem` paired with it. Do not generate a
   replacement key for already-distributed apps. `.env`, `.update-keys/`, and
   local build outputs remain ignored by Git.
4. Run `make release-local-check`. It checks build prerequisites without
   changing a version, building packages, or uploading. Publishing commands also
   check the local signing files and Bunny connection. `make configure-publishing`
   is only for GitHub Actions; local publishing does not require it.

#### Which command to use

Run these commands from the **repository root**:

| Situation | Command |
| --- | --- |
| New release: bump patch, build all targets locally, and publish | `make release-local PUBLISH=1` |
| Build all targets locally for testing without uploading | `make release-local` |
| Publish or retry uploading an already-completed local release | `make publish-local` |
| Resume a failed local build with the same version and unchanged source, then publish | `make release-local BUMP=none PUBLISH=1` |
| Start a minor or major release | `make release-local BUMP=minor PUBLISH=1` or `BUMP=major` |
| Select an explicit higher version | `make release-local VERSION=0.3.2 PUBLISH=1` |
| Inspect the local release plan without building | `node scripts/release-local.mjs --plan` |

For a normal release:

```sh
make release-local PUBLISH=1
```

Local edits are included; pushing to GitHub is not required. The command checks
tools and publishing credentials, runs validation, updates version metadata
locally, and builds all four targets. It verifies and combines their packages
in `bin/releases/<version>/`, generates website metadata, signs the five update
feeds, and uploads directly to Bunny. Commit version and website metadata with
your source changes when ready.

A local build stops if its terminal or computer stops. Keep the computer running
and connected. A failed build preserves its version and verified targets; retry
with `BUMP=none` and unchanged source. Source changes are rejected when resuming
so packages from different code cannot be combined. A completed package set does
not need rebuilding to retry an upload: use `make publish-local`.

#### Optional GitHub publishing

To use Actions instead, authenticate with `gh auth login`, commit and push your
changes, then run `make configure-publishing` once. It validates the existing
signing key and saves the Bunny credentials and signing key as repository secrets.
`make release-all PUBLISH=1` builds and publishes from GitHub, then syncs the small
website metadata file locally. No GitHub Release is created.

| GitHub situation | Command |
| --- | --- |
| New release through Actions | `make release-all PUBLISH=1` |
| Retry publication of the last recorded Actions build | `make publish-release` |
| Publish a specific successful build | `make publish-release RUN_ID=<distribution-run-id>` |
| Retry a failed Actions build without another version bump | `make release-all BUMP=none PUBLISH=1` |
| Download packages from an existing successful build | `make release-resume RUN_ID=<distribution-run-id>` |

GitHub jobs continue if the local monitoring terminal disconnects. Check the run
before starting another one. The last build is recorded in ignored
`bin/release-build.json`. Publishing requires successful packages from all four
targets; if the checkout has advanced, `SOURCE_COMMIT=<full-sha>` explicitly
acknowledges the older built source. GitHub artifacts are retained for 30 days,
and its artifact quota can block these builds. This limit does not affect the
local release path.

#### What gets published

The publisher uploads packages to `downloads/<version>/`, using the same
versioned filenames as before. It supplies SHA-256 checksums to Bunny and fetches
every public package URL to verify its bytes. Only after all packages pass does
it replace the five stable update JSON files. It refuses downgrades and different
payloads under a published version.

After the new packages and all five stable feeds pass public verification, the
publisher keeps the latest two completed releases on Bunny: the current version
and the newest older completed version. It deletes older completed
`downloads/<version>/` folders, including their packages, checksums, and release
metadata. It rechecks the stable feeds before each deletion and skips cleanup if
they changed or a newer remote version appeared. Missing or malformed completion
metadata leaves a folder untouched. Legacy flat downloads, unrelated directories,
and `/updates/` files are preserved.

This retention policy runs automatically with both `make release-local PUBLISH=1`
and `make publish-local`, as well as the optional GitHub publisher. Failed
publications do not run cleanup. Cleanup errors are reported separately and do
not invalidate an already verified publication; retry `make publish-local` for
the same version to retry cleanup. Deploy the updated website metadata so its
download buttons point to the current retained release.

The Bunny base URL is `https://postika-desktop-application.b-cdn.net`:

| Hosted path | Contents |
| --- | --- |
| `/downloads/<version>/` | Packages, `SHA256SUMS`, `LICENSE.txt` and `release.json` |
| `/updates/stable.json` | Windows raw EXE, both macOS app ZIPs and Linux AppImage |
| `/updates/stable-deb.json` | Linux DEB |
| `/updates/stable-rpm.json` | Linux RPM |
| `/updates/stable-arch.json` | Linux Arch package |
| `/updates/stable-binary.json` | Standalone Linux ELF |

For example, a `0.1.8` Windows installer is
`https://postika-desktop-application.b-cdn.net/downloads/0.1.8/postika-0.1.8-windows-amd64-installer.exe`.
Feed URLs stay constant; their version, payload URLs, hashes and signatures change.
Keep legacy `0.1.2` files at their already-published flat `/downloads/` paths.

Bunny's `/updates/*.json` rule must continue serving `application/json` with
`Cache-Control: no-cache` or `no-store` and bypassing caching. The publisher verifies
these headers. Once bypass is configured, replacing feeds needs no cache-purge
API key. Uploads and public verification retry interrupted requests; a partial
feed failure may briefly leave platforms on different versions. Retry the same
build to complete publication.

#### Local packages and update feeds

`make update-feeds` signs and verifies a complete local package set without
uploading. `make website-release` regenerates website metadata from those
packages. `make publish-local` loads `.env` and the existing signing key, verifies
packages and feeds, and retries publishing the current version without a build
or bump.

Windows first-install downloads and updater payloads differ: the update feed
uses the raw application EXE, not the NSIS installer. macOS uses the app ZIP for
updates in both local and native/CI releases. Paid OS publisher signing and
notarization remain deferred; ad-hoc Mac signing is separate from the Ed25519
signatures on update feeds.

### Website downloads and update routing

Already-built apps request feeds at
`https://postika.softwrhq.com/updates/postika/stable*.json`. The website has five
exact GET/HEAD routes that issue temporary HTTPS redirects to Bunny's
`/updates/stable*.json`, preserving the query string. The app follows these
redirects. Deploy the website handler behind HTTPS and configure DNS for
`postika.softwrhq.com` before expecting installed apps to reach the feeds.
These routes remain the same for future releases; only Bunny's JSON contents
need replacing.

Download-page metadata is separate from the signed update feeds. The website
embeds `website/releases/current.json`, so download buttons work without
environment variables:

```sh
cd website
make run
```

`make release-local` generates `website/releases/<version>.json` and
`website/releases/current.json` with all eight versioned Bunny download URLs.
Mac URLs use `.app.zip` for local Linux releases. The optional
`make release-all PUBLISH=1` path syncs equivalent metadata from Bunny after
GitHub publishes its DMG-based release. No source-code embed path or URLs need
editing.
Release notes start empty; add actual notes to the version JSON and
`current.json` together before rebuilding the website. Existing release
dates and notes are preserved when regenerating metadata. Commit generated
metadata with your next source changes; the GitHub workflow requires a clean,
pushed checkout.

After publishing the packages and feeds, rebuild and deploy the website binary
so it embeds the new metadata. This automation does not deploy to the VPS;
the running website keeps its embedded release until replaced. The published
`downloads/<version>/release.json` is uploaded by the publisher and is also used
by the optional GitHub launcher to sync metadata. The running website uses its
embedded copy. Release notes appear when the metadata includes notes.

An optional `RELEASE_FILE` overrides the embedded metadata at startup. Use a path
relative to the website process's working directory, or an absolute path. When
using an override, deploy that JSON file alongside the executable and restart
the website to load changes. For example:

```sh
RELEASE_FILE=releases/0.1.2.json make run
```

After a successful publication, build the website for your Linux x64 VPS from
the repository root:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 make -C website build
```

Upload `website/postika-website` to the VPS, replace the deployed binary, and
restart its website service. The binary includes the generated download links;
there is no separate JSON file to upload unless you explicitly use `RELEASE_FILE`.
Check `/downloads` for the new version after restarting. The existing update
redirect routes and DNS do not need changing for each release.

Configure the server's address using `ADDR` (default `127.0.0.1:8080`) behind
your HTTPS reverse proxy.

Before declaring auto updates available, verify the deployed website routes,
Bunny feeds, and native old-to-new installation flows. An app already running
the published version correctly reports no newer update.
See [Releasing](RELEASING.md#signing-and-payloads) for verification and
release acceptance requirements.

macOS DMG packaging requires macOS. Preserve each architecture's output before
building the next, because some output paths are reused. Windows NSIS packaging
requires `makensis`, which also runs on Linux. macOS cross-compilation uses the
Docker toolchain; Linux x64 builds natively on Linux x64. For other hosts or
architectures, see [Wails cross-platform builds](https://v3.wails.io/guides/build/cross-platform/).

To create only a Linux DEB and install it after packaging succeeds:

```sh
wails3 task linux:create:deb ARCH=amd64
sudo apt install ./bin/postika.deb
```

Stop posting queues and fully restart Postika after a manual installation.
Building or installing a package does not replace an already running process.

Publisher signing and notarization are deferred. macOS bundles retain local
ad-hoc signing, which needs no paid certificate. MSIX is a separate build target
and is excluded from unsigned release packaging. A Homebrew cask template exists
in `build/homebrew/`; no public tap or working install command is published yet.

Optional obfuscation uses `make install-garble` to install Garble v0.16.0, followed
by `wails3 build --obfuscated`. Keep `wails_obfuscated.gen.go` in source control
and add explicit JSON tags to serialized Go fields. See the
[release guide](RELEASING.md#development-and-validation) for the Go toolchain
setup required by Garble.


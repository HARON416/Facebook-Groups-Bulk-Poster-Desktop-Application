# Postika

Postika is a desktop app for composing posts and sharing them across Facebook
groups with separate accounts, saved drafts, scheduling, and posting controls.
It uses an installed Chrome or Chromium browser for Facebook sessions and is
built with **Wails v3, Go, Svelte 5, TypeScript, and Lexical**.

The project is under active development. The website and update routes are
deployed at `https://postika.softwrhq.com/`. Windows, macOS, and Linux release
assets and signed update feeds are hosted on Bunny CDN at
`https://postika-desktop-application.b-cdn.net`.

## Features

- **Compose posts:** bold, italic, headings, quotes, lists, and Markdown
  shortcuts. Attach JPG, PNG, WebP, or GIF images, preview them, and reorder them
  by dragging or with Alt + Left / Right.
- **Import Facebook page posts:** enter a page URL and the number of posts to
  fetch using the number field with up/down arrows and a “posts” suffix.
  Review the results, edit text, remove images, or delete posts before
  adding them to your posting queue. Fetching depends on what the signed-in
  Facebook account can access.
- **Manage accounts:** use the default account or choose **Add account** in the
  top bar to open a popup, enter a name, and choose **Create & sign in**. Each
  account has its own Facebook browser session, groups, drafts, posting
  preferences, and queue. Switch accounts while other queues run.
- **Choose groups:** load your groups, search them, and select individual groups
  or all matching results. Loaded groups are saved between sessions.
- **Control posting:** post now or schedule a queue, configure minimum and
  maximum delays, and pause, resume, or stop from the shared Posting logs window.
  Queues wait while offline and resume when connectivity returns.
- **Personalize the interface:** 33 languages, including right-to-left layouts,
  and 213 themes. Language and theme choices sync across windows. App-generated
  log messages are translated, with original diagnostics under Debug details.

On first launch, Postika offers a guided tour with spotlights on the real app
controls. Choose **Start guided tour** or **Skip**; the choice is remembered on
this device. Reopen it with **Guide** in the top menu or **How to use → Start guided tour**, or choose
**Read the guide** for the existing written instructions. The tour has Previous,
Next, Close and Finish controls, supports Escape and keyboard navigation, and
preserves the account's draft, workflow step and scroll position. It does not
fetch data, create accounts or start posting. Start it when no posting or group
loading operation is active. Tour copy follows the selected interface language.
Marketplace has separate tours for saved listings, choosing a listing type, and
the item, vehicle, or home editor. Select **Guide** in the top menu of the
current Marketplace window to replay its tour. The groups tour also introduces
the Marketplace button in the header.

## Using the app

Start with the default account or select an existing account from the top bar.
Adding another account is optional: choose **Add account**, enter its name in
the popup, and select **Create & sign in**. Finish Facebook login in the new
account’s Chrome/Chromium window. Cancel, Escape, the close button, or clicking
outside dismisses the popup before creation starts; errors appear inside it.

To rename a profile, open the account selector, hover over its row, and choose
the pen icon. Edit the account name in the popup and select **Save changes**.
You can also highlight a profile with the arrow keys and press **F2**. Renaming
is available in the main window and Posting logs, and keeps the account’s login,
drafts, groups, and running queue intact.

The account selector also has **Add account** below the profile list; the top-bar
button opens the same popup. To delete a profile, hover over its row and choose
the trash icon, then confirm **Delete profile**. This stops its queue, closes its
browser, and permanently removes its saved Facebook login, groups, drafts,
images, preferences, and logs. Existing Facebook posts stay on Facebook. Deleting
the last profile leaves the list empty; choose **Add account** for a fresh login.

The main workspace has three steps:

1. **Create post:** write your message and add at least one image, or fetch
   posts from a Facebook page and review the imported content.
2. **Select groups:** choose **Load groups**, finish Facebook login if prompted,
   then search and select the destinations.
3. **Post or schedule:** set the minimum and maximum interval between posts
   (60–86400 seconds), then choose **Post now** or **Schedule**. Equal values
   give a fixed interval. Posting preferences stay with each account’s draft.

Follow progress in **Posting logs**. Switch its account selector to inspect
another queue without interrupting the current one. Language and theme controls
are in the top bar and apply across windows. Popups use the same theme, fields,
and button styles as the rest of the app.

If Facebook requests login or verification while opening a group for posting,
finish it in Chrome. Postika keeps the queue active, waits for login, and
continues automatically with the selected group and draft. **Stop** cancels the
wait; closing the Facebook tab stops preparation.

Page imports also wait for login and show a prompt in the import popup. If the
session expires while fetching posts or photos, Postika reopens Chrome and
continues the same import after you sign back into the same Facebook account.
Use **Cancel** in the import popup to stop waiting.

Keep Postika open and the computer awake for scheduled or active queues.
**Queues and posting logs are not restored after quitting.**

Results distinguish published, pending approval, failed, skipped, and
unconfirmed submissions. Check an unconfirmed submission on Facebook before
retrying: a lost response can leave the result uncertain, and retrying can
produce duplicates. Facebook changes can require updates to Postika's browser
automation.

## Saved data and privacy

Account metadata, browser sessions, group caches, and settings live under
`postika/` in the OS configuration directory. The default account uses that root;
additional accounts use `profiles/<profile-id>/`.

Drafts are stored per account in the app webview's IndexedDB, including editor
content, selected groups, posting preferences, imported post data, and independent
copies of locally attached image bytes. Imported images retain Facebook CDN
URLs and may need to be fetched again if those URLs expire. Drafts survive
updates when the app's data and webview storage are retained.

Marketplace item listings use **Save draft** to store one draft per account,
including the form fields and photo bytes in a separate IndexedDB database.
Reopening the item editor restores that account's saved draft. Unsaved edits
remain in memory when returning to the listing-type choices in the same window.
Meetup preferences, promotion preference, friend visibility, and up to 20 product
tags are included in the saved draft. This editor currently provides local
drafts and previews; listing publication, paid promotion, and phone photo
transfer are not connected.

## Automatic updates

The updater checks **10 seconds after launch**, then **every minute** while
Postika is open. It downloads and verifies a newer release in the background,
then shows an orange **Restart to update** button. Clicking it installs the
update and relaunches the app, after draft saves finish and all posting queues
are stopped or complete. Scheduled and paused queues also block the restart.

Windows executables, macOS app bundles, and Linux AppImages use Wails v3's
built-in updater. DEB, RPM, and Arch installations use a package-installed
verification helper and the native package manager; they may request
administrator authorization. Updates stay inside the app.

Payloads require SHA-512 checksums and Ed25519ph signatures. These authenticate
updates independently of OS publisher code signing. Signed `0.1.2` feeds have
been generated and verified against the embedded public key. Live website
redirects and all five feeds have been checked, including CDN cache bypass.
**Native old-to-new installation tests remain necessary for release acceptance.**
See [Releasing](docs/RELEASING.md) for artifact formats, signing keys, feeds,
and release acceptance checks.

## Development setup

The Go SDK, project-local Wails CLI, and frontend runtime use
**Wails v3.0.0-beta.34**. Install the CLI version pinned in `go.mod`; keep all
three versions aligned when upgrading.

Requirements:

| Dependency | Requirement |
| --- | --- |
| Go | 1.26.2 or newer |
| Node.js | 24 LTS, with npm |
| Browser | Installed Chrome or Chromium |
| Linux | C compiler, `pkg-config`, GTK4 and WebKitGTK 6.0 development libraries |
| macOS | Xcode Command Line Tools |
| Windows | WebView2 runtime; NSIS on PATH when creating installers |

Linux uses the current GTK4 backend. No legacy GTK3 build is configured. On
Ubuntu 24.04 or newer, install the native development dependencies:

```sh
sudo apt-get update
sudo apt-get install -y build-essential pkg-config libgtk-4-dev libwebkitgtk-6.0-dev
```

From the repository root on Linux or macOS, with Make installed:

```sh
make install-cli
export PATH="$PWD/.tools/bin:$PATH"
npm ci --prefix frontend
make doctor
make dev
```

`make install-cli` installs the pinned CLI in `.tools/bin`. Make adds that
directory to PATH for its tasks; the export also makes it available to direct
`wails3` commands and their child tasks. `make run` is an alias for `make dev`.

`make dev` can run alongside installed Postika, including while posting queues
are active. Development builds run as **Postika Dev** with a separate
single-instance ID and account storage under `postika-dev` in the user's config
directory (`~/.config/postika-dev` on Linux). Sign in separately in dev; installed
accounts, browser sessions, groups, settings, and queues are not copied or shared.
Linux development webviews also use separate XDG data/cache directories; Windows
uses a separate WebView2 data directory. The dev frontend uses its own local
development origin. Updates are disabled in development builds, including manual
checks and installation. Reopening dev focuses its own existing instance.

The `production` Go build tag selects the installed app identity and storage;
normal release tasks already set it. A successful build alone does not replace
or restart an installed app.

On Windows, use PowerShell to install and run the same CLI without Make:

```powershell
$env:GOBIN = Join-Path $PWD '.tools\bin'
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.0.0-beta.34
$env:Path = "$env:GOBIN;$env:Path"
npm ci --prefix frontend
wails3 doctor
wails3 dev
```

Wails handles frontend development and Go rebuilds through `build/config.yml`
and the Taskfiles. For frontend-only work, `npm --prefix frontend run dev`
starts Vite; native service calls require the Wails runtime.

## Validation

Run from the repository root with the pinned CLI on PATH. Generate bindings
first on a clean checkout, then build the frontend before running Go tests
because `main.go` embeds `frontend/dist`:

```sh
wails3 generate bindings -f '-tags server' -ts -i -obfuscated
npm --prefix frontend run check
npm --prefix frontend run i18n:check
npm --prefix frontend run i18n:test
npm --prefix frontend run themes:test
npm --prefix frontend run logs:test
npm --prefix frontend run build
go test -tags server ./...
```

The `server` tag lets backend tests run without a desktop display or GTK
integration. For race checks with a C compiler available, use
`go test -race -tags server ./...`.

Browser integration tests require Chrome/Chromium and the built frontend. They
use local fixtures and do not publish Facebook posts:

```sh
go test -tags server . -args -browser-integration
```

Release readiness also requires native installation, browser login, and
old-to-new update tests for each distributed platform and format.

## Build and release

For everyday development, use `make dev`. Use `make build` for a desktop
executable or `make package-all` for this OS's packages. Outputs go to `bin/`.

For a release, complete the [one-time Linux setup](docs/RELEASE_COMMANDS.md#local-releases-from-linux)
and [Bunny credentials/signing setup](docs/RELEASE_COMMANDS.md#first-time-publishing-setup),
then run from the repository root:

```sh
make release-local PUBLISH=1
```

This bumps the patch version, validates the current local source, builds Linux,
Windows, and both Mac targets, signs update feeds, and publishes to Bunny.
Local edits are included. Packages go to `bin/releases/<version>/`; version
metadata stays in your checkout to commit with your changes.

Use these alternatives only when needed:

| Situation | Command |
| --- | --- |
| Build a new release without publishing | `make release-local` |
| Retry a failed build **without any source edits** | `make release-local BUMP=none PUBLISH=1` |
| Retry uploading a completed release | `make publish-local` |
| Source changed, or a version was already used | `make release-local VERSION=X.Y.Z PUBLISH=1` with an unused higher version |

If you see **“Source changed since … was started”**, choose a fresh version.
`BUMP=none` reuses the current version and cannot resolve that error. For example,
if build records or published releases already reach `0.1.21`, choose `0.1.22`
or higher, even if `build/config.yml` still says `0.1.20`. Keep old build records;
packages from different source must not be combined.

After publishing, rebuild and deploy the website to update its download links;
the release command generates website metadata but does not deploy the VPS.
See the [website deployment steps](docs/RELEASE_COMMANDS.md#website-downloads-and-update-routing).

The [release command reference](docs/RELEASE_COMMANDS.md) covers prerequisites,
version options, package formats, retry behavior, and the optional GitHub Actions
workflow. [Release acceptance](docs/RELEASING.md#release-gates) covers native
installation and update testing.

## Server deployment

Build and upload the executable:

```sh
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o build . && rsync -a --progress build kibet@159.203.32.238:/home/kibet/postika
```

In an existing server session, find the systemd service name, then restart it
and check its status. Replace `<service-name>` with the name shown by the first
command:

```sh
sudo systemctl daemon-reload && sudo systemctl enable postika && sudo systemctl restart postika && systemctl status postika --no-pager && journalctl -u postika -f -q
```

## Project layout

| Path | Purpose |
| --- | --- |
| `main.go`, `profiles.go`, `profile_operations.go` | Wails app setup and account service bindings |
| `groups_*.go`, `facebook_page_*.go` | Facebook browser sessions, groups, and page imports |
| `posting*.go`, `post_*.go` | Posting queues, request capture/replay, and formatting |
| `updates*.go`, `internal/updateauth/` | Update polling, verification, and platform installation |
| `frontend/src/` | Svelte interface, editor, drafts, themes, and localization |
| `frontend/bindings/` | Generated Wails service bindings and models |
| `build/`, `Taskfile.yml` | Native resources, platform packaging, and build tasks |
| `scripts/` | Release packaging, versioning, artifact verification, and signed feed generation |
| `website/` | Go website, download metadata, and update-feed redirects |
| `docs/` | Release instructions, translation guidance, and Wails v3 review |

## Ubuntu sandbox troubleshooting

If WebKit exits with `bwrap: setting up uid map: Permission denied`, Ubuntu's
AppArmor policy may be blocking user namespaces. The development profile grants
permission to this checkout's executable without disabling the WebKit sandbox:

```sh
sudo nano /etc/systemd/system/postika.service

sudo install -m 644 build/linux/postika-dev.apparmor /etc/apparmor.d/postika-dev
sudo apparmor_parser -r /etc/apparmor.d/postika-dev
```

Check the executable path inside the profile before loading it; update it if
the checkout has moved, then restart the app. Installed system packages include
a separate profile for the installed executable. AppImage installations may
need their own path-specific profile on affected systems.

## Documentation and license

- [Release and update guide](docs/RELEASING.md)
- [Wails v3 implementation review](docs/WAILS_V3_REVIEW.md)
- [Translation guide](docs/I18N.md)
- [Wails v3 build guide](https://v3.wails.io/guides/build/building/)

Postika is distributed under the [MIT License](LICENSE).

<p align="center">
  <img src="static/koffan-logo.webp" alt="Yuzu Logo" width="400">
</p>

<h1 align="center">Yuzu</h1>

<p align="center">
  <strong>Free shopping assistant</strong><br>
  A fast and simple app for managing your shopping list together
</p>

<p align="center">
  <a href="https://railway.app/new/template?template=https://github.com/SouSouleBarbu/Yuzu"><img src="https://railway.app/button.svg" alt="Deploy on Railway" height="32"></a>
  &nbsp;
  <a href="https://render.com/deploy?repo=https://github.com/SouSouleBarbu/Yuzu"><img src="https://render.com/images/deploy-to-render-button.svg" alt="Deploy to Render" height="32"></a>
  &nbsp;
  <a href="https://cloud.digitalocean.com/apps/new?repo=https://github.com/SouSouleBarbu/Yuzu/tree/mes-modifs"><img src="https://www.deploytodo.com/do-btn-blue.svg" alt="Deploy to DigitalOcean" height="32"></a>
  &nbsp;
  <a href="https://heroku.com/deploy?template=https://github.com/SouSouleBarbu/Yuzu"><img src="https://www.herokucdn.com/deploy/button.svg" alt="Deploy to Heroku" height="32"></a>
</p>

---

## Screenshots

<p align="center">
  <img src="screenshots/yuzu-desktop.png" alt="Yuzu on desktop, showing a grocery list organized by section" width="760">
</p>

<p align="center">
  <img src="screenshots/yuzu-mobile-light.png" alt="Yuzu on mobile, showing a grocery list in light mode" width="31%">
  <img src="screenshots/yuzu-mobile.png" alt="Yuzu on mobile, showing the same grocery list in dark mode" width="31%">
  <img src="screenshots/yuzu-mobile-history.png" alt="Yuzu on mobile, adding a product with suggestions from product history" width="31%">
</p>

---

## What is Yuzu?

Yuzu is a lightweight web application for managing shopping lists, designed for couples and families. It allows real-time synchronization between multiple devices, so everyone knows what to buy and what's already in the cart.

The app works in any browser on both mobile and desktop. Just one password to log in - no complicated registration required. If several households share one server, you can optionally give everyone their own login and keep separate lists for each household.

## Features

- **Ultra-lightweight** - ~16 MB on disk, ~2.5 MB RAM
- **Multiple lists** - Create separate lists for different stores or purposes, with custom icons
- **Default list** - Choose “Set as default” in a list’s ⋮ menu, or use Settings to open a specific list, the last list you visited, or all lists at startup. Each browser or device remembers its own choice for each workspace.
- **Accounts and workspaces (optional)** - Personal logins and separate lists for several households on one server ([details](#accounts-and-workspaces-optional))
- **PWA** - Install on your phone like a native app
- **Offline mode** - Create, edit and delete lists, sections and products without internet, with automatic synchronization when the connection returns
- **Auto-completion** - Fuzzy search suggestions from your history, remembers sections
- Organize products into sections (e.g., Dairy, Vegetables, Cleaning)
- Mark products as purchased
- Mark products as "uncertain" (can't find it in the store)
- Real-time synchronization via WebSocket, with automatic HTTP refresh when the connection is unavailable
- Responsive interface (mobile-first)
- **Dark mode** - Automatic theme based on system preferences
- Support for [18 languages](i18n/README.md#supported-languages), including all offline and synchronization messages
- Simple login - one shared password, or personal accounts with `MULTI_USER=true`
- Rate limiting protection against brute-force attacks
- **REST API** - Programmatic access for integrations and migrations ([docs](https://github.com/PanSalut/Koffan/wiki/REST-API))
- **Outbound webhooks** - Signed item events for automation tools such as n8n, Node-RED, and Zapier ([docs](https://github.com/PanSalut/Koffan/wiki/Webhooks))

## Shopping Offline

Open Yuzu online and sign in once so the app and shopping data can be saved on your device. For offline page loads and the installed PWA, serve Yuzu over HTTPS; `localhost` also works for development. A plain HTTP address on your home network does not provide the same offline support.

| What you can manage offline | Supported actions |
|-----------------------------|-------------------|
| Lists | Create, rename, change icons, reorder and delete |
| Sections | Create, rename, reorder, change sorting and delete |
| Products | Add, edit names and notes, change quantities, check/uncheck, mark as uncertain, move (to another section or another list), reorder and delete |
| Bulk actions | Check/uncheck an entire section, delete purchased products and delete selected sections |

You can create a new list with new sections and products entirely offline. Changes are saved on the device before the view updates and remain available after a page reload or reopening the app. Yuzu sends pending changes when you reconnect or return to the app with a connection. The service worker tries to send pending changes for up to ten minutes while the browser keeps it running. Browsers with Background Sync, such as Chrome for Android, can also schedule background attempts. Retrying a request after a lost response does not duplicate the same operation.

Other shoppers see your offline changes after they reach the server. Changes to different products are combined. For overlapping edits, the last value accepted by the server for each updated field wins. Saving product details sends its name, note and quantity together.

If a change cannot be applied, for example because another shopper deleted the edited product, it stays pending and the app offers retry and discard controls. Discarding a failed change can also remove local changes that depend on it.

Initial setup and login, imports, history management and switching workspaces require a connection. Clearing site data removes unsynchronized changes, and browser or operating-system storage cleanup can also remove offline data. With [accounts](#accounts-and-workspaces-optional), the offline copy belongs to one account and workspace: switching to another workspace, or signing in with another account in the same browser, removes it, including changes that have not been synchronized yet. Let pending changes synchronize (or retry or discard failed ones) before you switch.

## Tech Stack

- **Backend:** Go + Fiber
- **Frontend:** HTMX + Alpine.js + Tailwind CSS
- **Database:** SQLite

## Local Setup (without Docker)

Yuzu builds from source on macOS, Linux, and Windows. Install Git, a Go toolchain that meets the requirements in [go.mod](go.mod), and a C compiler for the SQLite driver.

### 1. Install Go and a C compiler

**macOS (Homebrew):**
```bash
brew install go
xcode-select --install
```

**Linux (Debian/Ubuntu):**
```bash
sudo apt install golang-go build-essential
```

If the distribution package is too old for `go.mod`, install Go from [go.dev/dl](https://go.dev/dl/).

**Windows:** Install [Go](https://go.dev/dl/) and a MinGW-w64 toolchain that matches your Go architecture. Add the compiler's `bin` directory to `PATH` and check `gcc --version` in PowerShell. On Windows ARM64, LLVM-MinGW provides a compatible toolchain.

### 2. Clone and Run

```bash
git clone https://github.com/SouSouleBarbu/Yuzu.git
cd Yuzu
```

**macOS and Linux:**
```bash
export CGO_ENABLED=1
go run .
```

**Windows PowerShell:**
```powershell
$env:CGO_ENABLED = "1"
go run .
```

Open http://localhost:3000 and sign in with `shopping123`. To choose another password, set `APP_PASSWORD` before starting Yuzu.

**macOS and Linux:**
```bash
APP_PASSWORD=yourpassword go run .
```

**Windows PowerShell:**
```powershell
$env:APP_PASSWORD = "yourpassword"
go run .
```

To build an executable with CGO enabled, run `go build -o yuzu .` on macOS or Linux, or `go build -o yuzu.exe .` on Windows. Start it with `./yuzu` or `.\yuzu.exe`, respectively.

The repository includes the prebuilt stylesheet. After changing Tailwind classes in `templates/` or `static/*.js`, use Node.js to rebuild it:
```bash
npm ci
npm run build:css
```

## Docker

### Build from source

Run this from the cloned Yuzu directory with Docker and Docker Compose installed.

```bash
docker compose -f docker-compose.local.yaml up -d --build
# App available at http://localhost:8080
```

Yuzu listens on port `8080` inside both containers. `docker-compose.local.yaml` publishes that port on the host. `docker-compose.yaml` leaves it available on the Docker network for Coolify and other reverse proxies. To set a custom password for either file, add `APP_PASSWORD=yourpassword` to a `.env` file next to it.

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `APP_ENV` | `production` (Docker) / development mode (local) | `production` disables template reloading. The session cookie uses `Secure` on HTTPS requests, including when a reverse proxy sets `X-Forwarded-Proto: https`. |
| `APP_PASSWORD` | `shopping123` | Shared login password; with `MULTI_USER`, the password of the first administrator |
| `DISABLE_AUTH` | `false` | Set to `true` to disable authentication (for reverse proxy setups) |
| `SESSION_DURATION` | `7d` | Lifetime of new login sessions, for example `30m`, `12h`, or `7d`. Invalid or non-positive values use the default. |
| `PORT` | `8080` (Docker) / `3000` (local) | Server port |
| `HTTP_READ_BUFFER_SIZE` | `16384` | Max size in bytes for request headers (raise if you see HTTP 431 behind an SSO proxy) |
| `DB_PATH` | `/data/shopping.db` (Docker) / `./shopping.db` (local) | Database file path |
| `DEFAULT_LANG` | `en` | Default UI language ([supported codes](i18n/README.md#supported-languages)) |
| `LOGIN_MAX_ATTEMPTS` | `5` | Max failed login attempts before lockout; set to `0` to disable login rate limiting |
| `LOGIN_WINDOW_MINUTES` | `15` | Time window for counting attempts |
| `LOGIN_LOCKOUT_MINUTES` | `30` | Lockout duration after exceeding limit |
| `API_TOKEN` | *(disabled)* | Enable REST API with this token ([docs](https://github.com/PanSalut/Koffan/wiki/REST-API)) |
| `MULTI_USER` | `false` | Set to exactly `true` to enable accounts and workspaces ([see below](#accounts-and-workspaces-optional)); ignored when `DISABLE_AUTH=true` |
| `ADMIN_USER` | `admin` | With `MULTI_USER`: username of the first administrator, created on the first start with accounts enabled, using `APP_PASSWORD` |
| `API_WORKSPACE_ID` | `1` | With `MULTI_USER`: id of the workspace the REST API token works on ([details](#rest-api-and-webhooks-with-accounts)); ignored without `MULTI_USER` |
| `WEBHOOK_URL` | *(disabled)* | HTTP or HTTPS endpoint for outbound item events |
| `WEBHOOK_SECRET` | *(none)* | Secret used to sign webhook payloads with HMAC-SHA256 |
| `WEBHOOK_EVENTS` | *(all item events)* | Comma-separated filter: `item.created`, `item.updated`, `item.completed`, `item.deleted` |

### Accounts and Workspaces (optional)

By default Yuzu has one shared password and behaves exactly as before. Set `MULTI_USER=true` (exactly that value) to give every person their own login and to keep separate lists for several households on one server.

#### Turning accounts on

1. Back up your database file.
2. Set `MULTI_USER=true` and your own `APP_PASSWORD` (at least 8 characters). Optionally set `ADMIN_USER` (default `admin`). If `APP_PASSWORD` is still the built-in default `shopping123`, the administrator gets that password and the log shows a warning: change it right after signing in.
3. Restart Yuzu and look for `Created administrator "admin"` in the log. Everyone signed in with the shared password is signed out.
4. Sign in as the administrator and open *Manage workspaces* from the workspace menu in the header. Create an account for each person and keep *Add to the current workspace* ticked to put them in "Home", the default workspace that holds all your existing lists.

With Docker Compose, put the settings in a `.env` file next to the compose file:

```bash
MULTI_USER=true
APP_PASSWORD=choose-a-long-password
ADMIN_USER=admin
```

#### How it works

- A **workspace** is a group of lists, templates and autocomplete history shared by the people in it (a household, the in-laws, a parent), with a name and an icon. One person can belong to several workspaces and switch between them from the header.
- Everyone in a workspace sees its lists; people outside it cannot.
- Anyone signed in can create a workspace and becomes its owner. Owners rename it, change its icon, add and remove people, clear its data and delete it. Members use its lists and can leave it. "Home" cannot be deleted.
- **Administrators** create and delete accounts and set new passwords. They can also manage any workspace (rename it, delete it, add or remove people), even one they are not in, but they only see its lists after adding themselves to it, which shows them in its member list. The first administrator is created from `ADMIN_USER` and `APP_PASSWORD`; the last administrator cannot be deleted.
- There is no e-mail or self-service sign-up: an administrator creates the account and hands over the username and password. Usernames have up to 40 characters, no spaces or commas, and are not case-sensitive.
- Everyone can change their own password under *Your account* on the *Workspaces* page. The current password is required, wrong guesses count against the login rate limit, and the change signs you out on your other devices. A password set by an administrator (for someone who forgot theirs) signs that account out everywhere.
- Export, import and *Clear database* work on the current workspace only. Only its owners and administrators can clear it.
- Real-time updates only reach the people in the workspace that changed. Someone who is removed from a workspace, deleted, signed out or given a new password stops receiving them at once.
- `APP_PASSWORD` is only used to create the first administrator; changing it later changes no one's password. Keep it set anyway: if you turn accounts off again, it becomes the shared password again (without it, the built-in default `shopping123` applies).
- Turning accounts off again brings back the shared password. Nothing is deleted, but only "Home" is reachable (the other workspaces return when you turn accounts on again), and account sessions stop working.
- `DISABLE_AUTH=true` (for example with forward-auth at a proxy) turns accounts off.

#### REST API and webhooks with accounts

- The REST API token works on one workspace, `API_WORKSPACE_ID` (default `1`, "Home"). Anything in other workspaces behaves as if it did not exist. Find workspace ids with `sqlite3 /path/to/shopping.db "SELECT id, name FROM workspaces;"`. While the API is enabled, that workspace cannot be deleted; if it is missing, the API answers `503`.
- **Outbound webhooks are not per workspace.** `WEBHOOK_URL` receives the item events of every workspace, including list and section names, and the payload carries no workspace id. On an instance shared by several households, leave webhooks disabled unless everyone trusts the receiver.

#### Behind a reverse proxy

- Login rate limiting counts attempts per client IP, and Yuzu does not read forwarded IP headers. Behind a reverse proxy all accounts therefore share one limit, and one person's wrong passwords can lock everyone out for `LOGIN_LOCKOUT_MINUTES`. Set `LOGIN_MAX_ATTEMPTS=0` and limit login attempts at the proxy instead (see [Login Rate Limiting](#login-rate-limiting)).
- With accounts, Yuzu refuses changes and live updates requested by pages from other origins. Over HTTPS the browser reports where a request comes from. Over plain HTTP, Yuzu compares the request's `Origin` with its `Host`, so a proxy serving Yuzu over plain HTTP must pass the original `Host` header or set `X-Forwarded-Host`. Caddy and Traefik do this by default; with nginx add `proxy_set_header Host $host;`.

#### Forgotten administrator password

With a second administrator, they can simply set a new password. If the only administrator forgot theirs:

1. Back up the database file and stop Yuzu.
2. Delete all accounts: `sqlite3 /path/to/shopping.db "PRAGMA foreign_keys=ON; DELETE FROM users;"`. For the Docker volume from the [deployment example](#deploy-to-your-server): `docker run --rm -v koffan-data:/data alpine sh -c 'apk add --no-cache sqlite >/dev/null && sqlite3 /data/shopping.db "PRAGMA foreign_keys=ON; DELETE FROM users;"'`
3. Start Yuzu again with `MULTI_USER=true` and a new `APP_PASSWORD`. The administrator is created again and owns "Home". All other accounts are removed as well, so create them again. Their workspaces and lists are kept: add yourself to each workspace as administrator and add the people back.

### Login Rate Limiting

If your reverse proxy already handles rate limiting (for example, Traefik with CrowdSec), set `LOGIN_MAX_ATTEMPTS=0` in the container environment and restart Yuzu. This disables the built-in login limiter while keeping password authentication enabled. `LOGIN_WINDOW_MINUTES` and `LOGIN_LOCKOUT_MINUTES` have no effect when the limiter is disabled.

### Outbound Webhooks

Set `WEBHOOK_URL` to receive signed, asynchronous item events. Yuzu supports event filtering, HMAC-SHA256 signatures, and durable SQLite-backed retries that survive restarts.

```bash
WEBHOOK_URL=https://automation.example.com/webhook/yuzu \
WEBHOOK_SECRET=replace-with-a-random-secret \
WEBHOOK_EVENTS=item.created,item.completed,item.deleted \
go run .
```

See the [Webhook documentation](https://github.com/PanSalut/Koffan/wiki/Webhooks) for events, payloads, signature verification, retry behavior, and integration guidance.

## Deploy to Your Server

### Docker

```bash
git clone https://github.com/SouSouleBarbu/Yuzu.git
cd Yuzu
docker build -t yuzu .
docker run -d -p 80:8080 -e APP_PASSWORD=your-password -v koffan-data:/data yuzu
```

### Coolify

1. Add a **Docker Compose** application from `https://github.com/SouSouleBarbu/Yuzu`. Select the `mes-modifs` branch and `docker-compose.yaml`.
2. In **Domains**, configure an HTTPS domain for the `shopping-list` service and target container port `8080`.
3. Add the `APP_PASSWORD` environment variable and deploy.

Enable **Connect to Predefined Network** if Yuzu needs to communicate with other resources on that Coolify network.

### Persistent Storage

Data is stored in `/data/shopping.db`. The volume ensures your data persists across deployments.

## Documentation

- [Offline behavior](#shopping-offline) - Capabilities, synchronization and limitations
- [Accounts and workspaces](#accounts-and-workspaces-optional) - Personal logins and separate lists for several households
- [Translation guide](i18n/README.md) - Supported languages and updating translations

For more information, check the **[Wiki](https://github.com/PanSalut/Koffan/wiki)**:

- [REST API](https://github.com/PanSalut/Koffan/wiki/REST-API) - Programmatic access, migrations, integrations
- [Webhooks](https://github.com/PanSalut/Koffan/wiki/Webhooks) - Outbound item events for automation and notifications
- [Multiple Instances](https://github.com/PanSalut/Koffan/wiki/Multiple-Instances) - Running separate instances for different households (or use [accounts and workspaces](#accounts-and-workspaces-optional) on one instance)

## Feature Requests

Have an idea? Check [open feature requests](https://github.com/SouSouleBarbu/Yuzu/issues?q=is%3Aissue+is%3Aopen+label%3Aenhancement) and vote with 👍 on the ones you want most.

Want to suggest something new? [Create an issue](https://github.com/SouSouleBarbu/Yuzu/issues/new).

## Credits

Yuzu is based on [Koffan by PanSalut](https://github.com/PanSalut/Koffan).

The original project is supported by its [sponsors](https://github.com/sponsors/PanSalut):

- [@chip-well](https://github.com/chip-well)
- [@Pffeffi](https://github.com/Pffeffi)
- [@nathan-synfo](https://github.com/nathan-synfo)
- [@van-nutno](https://github.com/van-nutno)
- [@kazoob](https://github.com/kazoob)
- [@monkyOfTheSCC](https://github.com/monkyOfTheSCC)

## License

MIT License with [Commons Clause](https://commonsclause.com/).

You are free to use, modify, and share this software for any purpose, including commercial use within your organization. However, you may not sell the software or offer it as a paid service.

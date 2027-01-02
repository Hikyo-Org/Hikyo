<a href="https://hikyo.app/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/hero-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/readme/hero-light.svg">
    <img alt="Hikyo. Secrets and configuration you can reason about. A fully open-source, self-hosted control plane for explicit values across development, staging, and production. Tags: self-hosted, one Go binary, SQLite or PostgreSQL, no /ee, ever." src="./docs/assets/readme/hero-light.svg" width="100%">
  </picture>
</a>

<p align="center">
  <a href="https://github.com/Hikyo-Org/Hikyo/releases/latest"><img alt="Latest stable release" src="https://img.shields.io/github/v/release/Hikyo-Org/Hikyo?label=stable&color=f2611f" /></a>
  <a href="https://github.com/Hikyo-Org/Hikyo/actions/workflows/ci.yml"><img alt="CI status" src="https://github.com/Hikyo-Org/Hikyo/actions/workflows/ci.yml/badge.svg?branch=main" /></a>
  <a href="./LICENSE"><img alt="Mozilla Public License 2.0" src="https://img.shields.io/badge/license-MPL--2.0-3b82f6" /></a>
  <a href="https://app.codspeed.io/Hikyo-Org/Hikyo?utm_source=badge"><img src="https://img.shields.io/endpoint?url=https://codspeed.io/badge.json" alt="CodSpeed"/></a>
</p>

<p align="center">
  <a href="https://hikyo.app/docs/installation/"><strong>Install</strong></a> ·
  <a href="https://hikyo.app/docs/getting-started/">Get started</a> ·
  <a href="https://hikyo.app/docs/">Documentation</a> ·
  <a href="https://hikyo.app/docs/self-hosting/">Self-host</a> ·
  <a href="https://hikyo.app/docs/cli-reference/">CLI</a> ·
  <a href="./CONTRIBUTING.md">Contribute</a>
</p>

<table>
  <tr><th align="left">Model</th><td>Every environment records each value as <code>set</code> or <code>absent</code>; nothing is inherited</td></tr>
  <tr><th align="left">Server</th><td>One Go binary with an embedded web UI, CLI and API</td></tr>
  <tr><th align="left">Storage</th><td>SQLite or PostgreSQL, encrypted under your own root key</td></tr>
  <tr><th align="left">Clients</th><td>Web UI, CLI, API, and a macOS <a href="https://hikyo.app/docs/desktop-app/">desktop app</a></td></tr>
  <tr><th align="left">Delivery</th><td><code>hikyo run</code>, Compose, Kubernetes operator, Forgejo, GitHub Actions, GitLab, Vault/OpenBao, encrypted webhook; Cloudflare and AWS Secrets Manager are implemented but not production-qualified (<a href="https://hikyo.app/docs/deployment-adapters/#release-qualification">details</a>)</td></tr>
  <tr><th align="left">License</th><td><a href="./LICENSE">MPL-2.0</a>, with no enterprise edition</td></tr>
</table>

**Contents:** [Why Hikyo](#why-hikyo) · [Quick start](#quick-start) ·
[Run in production](#run-in-production) · [CLI](#cli-at-a-glance) ·
[Fully open](#fully-open-one-product) · [Status](#implementation-status)

## Why Hikyo

<picture>
  <source media="(prefers-color-scheme: dark) and (max-width: 700px)" srcset="./docs/assets/readme/matrix-compact-dark.svg">
  <source media="(max-width: 700px)" srcset="./docs/assets/readme/matrix-compact-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/readme/matrix-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="./docs/assets/readme/matrix-light.svg">
  <img alt="The Hikyo environment matrix for a payments-api project, with development, staging and production columns. DATABASE_URL is a secret set in every environment. LOG_LEVEL is debug in development and info in production, with a draft changing staging to warn. SENTRY_DSN is absent in development and set in staging and production. The checkout feature flag is true in development and staging and absent in production. Absent is a value: development never borrows staging's DSN." src="./docs/assets/readme/matrix-light.svg" width="100%">
</picture>

1. **Explicit state.** Empty never means “inherited,” “unknown,” or “use a
   default.” Production never silently borrows a development value.
2. **Declarations before values.** Define config vs. secret, validation and
   presence rules first. Edits are staged as drafts, validated, then published.
3. **Deliberate secret disclosure.** Normal reads return metadata and presence.
   Reveal and copy require reauthentication and create audit events.
4. **One authorization chokepoint.** Humans, machine identities and local
   break-glass use the same capability-and-scope decision.
5. **Self-hosting is the product.** One binary, an embedded UI, your database
   and your root key.

## Quick start

### Try a published release

On macOS, install the latest stable release with Homebrew:

```bash
brew install --cask hikyo-org/tap/hikyo
```

Homebrew checks the download against the cask's SHA-256, not against Hikyo's
signing root. On Linux and Windows, or when you need that guarantee, use the
[stable downloads and verification](https://hikyo.app/docs/installation/#stable-downloads).

Start a local evaluation server on macOS or Linux:

```bash
mkdir -m 700 .hikyo-runtime
hikyo server --dev --cli-socket "$PWD/.hikyo-runtime/hikyo.sock"
```

In another terminal, from the same directory, create the first administrator.
`hikyo account establish-credential` asks you to record trust in the local
socket, then for the printed single-use authority and a new password of at least
12 characters:

```bash
hikyo admin --dev create --username admin --output-file ./hikyo-admin-authority
cat ./hikyo-admin-authority
hikyo account establish-credential --instance http://localhost:8080 --as admin \
  --socket "$PWD/.hikyo-runtime/hikyo.sock"
rm ./hikyo-admin-authority
```

Sign in at <http://localhost:8080/login>, or log in from the CLI over the same-user socket:

```bash
hikyo login http://localhost:8080 --local --as admin \
  --socket "$PWD/.hikyo-runtime/hikyo.sock"
```

Once you enrol an authenticator, the same command also asks for its code. With
only a passkey, sign in with `hikyo login http://localhost:8080 --device`. Sign in
again whenever a command you run ends your session.

Then continue with [Getting started](https://hikyo.app/docs/getting-started/) and
[Your first project](https://hikyo.app/docs/first-project/).

> [!NOTE]
> `--dev` is loopback-only and creates `hikyo-dev.db` plus a permission-`0600`
> root key in the current directory. WebAuthn needs a hostname origin, so use
> `localhost`, not an IP.

### Build from source

Requires Go 1.27.5+, Node.js 26.12.1
([`.nvmrc`](./.nvmrc)), Corepack 0.35.0 and pnpm 12.21.0.

```bash
git clone https://github.com/Hikyo-Org/Hikyo.git && cd Hikyo

npm install --global --ignore-scripts corepack@0.35.0
corepack enable
corepack install --global pnpm@12.21.0
pnpm --dir clients/ts install --frozen-lockfile
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build -tags ui -o ./bin/hikyo ./cmd/hikyo
```

Then run the evaluation commands above with `./bin/hikyo` in place of `hikyo`.

> [!NOTE]
> Without `-tags ui`, `go build` produces an API-only binary.

## Run in production

Outside `--dev`, provide a datastore, native TLS certificate, external origin,
root key and the release inputs below. A binary without the authenticated
release bundle, the operator public key and the installation state directory
refuses to serve (`HIKYO_UPGRADE_BUNDLE must name the authenticated offline
release bundle`), and a source build is refused for production serving. Follow
[Installation](https://hikyo.app/docs/installation/) to verify a release first:

```bash
HIKYO_DB=sqlite:/var/lib/hikyo/hikyo.db \
HIKYO_EXTERNAL_ORIGIN=https://hikyo.example.com \
HIKYO_UPGRADE_BUNDLE=/srv/hikyo-public/bundle \
HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY=/srv/hikyo-public/operator.pub \
HIKYO_UPGRADE_STATE_DIR=/var/lib/hikyo-installation \
./hikyo server --listen 0.0.0.0:8443 \
  --operational-listen 127.0.0.1:8081 \
  --tls-cert-file /etc/hikyo/tls.crt \
  --tls-key-file /etc/hikyo/tls.key \
  --root-key-file /etc/hikyo/root.key
```

- `HIKYO_DB` accepts `sqlite:PATH` or a PostgreSQL DSN; PostgreSQL must be version 18 or later.
- The TLS pair is imported once at startup; renew it through [managed configuration](https://hikyo.app/docs/managed-configuration/), not by replacing files.
- Reverse-proxy mode needs exact trusted proxy CIDRs; never expose its plaintext listener.
- `HIKYO_EXTERNAL_ORIGIN` must be an HTTPS hostname; IP-address origins are rejected.

Read [Self-hosting](https://hikyo.app/docs/self-hosting/) and
[Configuration](https://hikyo.app/docs/configuration/) before deploying.

## CLI at a glance

Against a hosted instance, no local server is needed:
`hikyo login <instance-url> --tls-mode system-ca`.

<details>
<summary>Show common commands</summary>

```bash
# Operate the instance
hikyo server [--dev] [--listen ADDR] [--cli-socket PATH] [--root-key-file PATH]
hikyo migrate [--dev]
hikyo admin [--dev] create --username admin
hikyo backup [--dev] export --out <dir> --recipient <age-recipient>
hikyo restore [--dev] run --from <archive> --identity-file <path>
sudo hikyo upgrade [--target VERSION]   # newest nightly by default, one systemd host, SQLite only
hikyo update channel stable|nightly|off
hikyo update check

# Create a scoped environment
hikyo login <instance-url> --tls-mode system-ca --local --as <user>
hikyo org create --name <name>
hikyo project create --name <name> --org <org-name-or-id>
hikyo env create --name <name> --org <org-name-or-id> --project <project-name-or-id>
hikyo context create <name> --instance <url> --org <name-or-id> --project <name-or-id> --env <name-or-id>

# Declare and manage values
hikyo key create --context <ctx> --name NAME --classification config|secret \
  --declaration '{"rule":{"type":"string"}}'
hikyo values set NAME --context <ctx> --value-file PATH
hikyo values get NAME --context <ctx>
hikyo values get NAME --context <ctx> --reveal --output-file PATH
hikyo values list --context <ctx>
hikyo values diff --context <ctx> --left <env-id> --right <env-id>
hikyo values copy --context <ctx> --from <env-id> --to <env-id> --keys NAME
```

</details>

> [!IMPORTANT]
> Secret values never belong in command-line arguments: use `--value-file` or
> `--stdin`. New HTTPS trust needs an explicit `--tls-mode system-ca` or
> `--tls-mode spki`. Every command answers `--help`; see the
> [CLI reference](https://hikyo.app/docs/cli-reference/).

## Fully open. One product.

Every capability required to run Hikyo in production is and will remain open
source; there is no `/ee` directory and there will never be one.

The enforceable commitment and amendment process live in
[GOVERNANCE.md](./GOVERNANCE.md#fully-open-pledge).

<!-- implementation-status:start -->
## Implementation status

<details>
<summary>Show fully implemented, partially implemented, and open features</summary>

“Implemented” means the feature and its acceptance evidence are present in the
repository. The machine-checked [implementation-status ledger](./docs/status/README.md)
is the only current-status authority; ADRs/specs define obligations and handoffs
remain immutable evidence.

### Fully implemented

| Feature | Included |
| --- | --- |
| [`CAP-RUNTIME-STORAGE`](./docs/status/README.md#cap-runtime-storage) Runtime and storage | Single multicall binary, SQLite and PostgreSQL stores, migrations, and CI |
| [`CAP-SECURITY-FOUNDATIONS`](./docs/status/README.md#cap-security-foundations) Security foundations | Envelope encryption, authorization chokepoint, append-only audit trails, and gap-free PostgreSQL audit export |
| [`CAP-CORE-API-CLI`](./docs/status/README.md#cap-core-api-cli) Core API and CLI | Bootstrap administration, local login, hierarchy CRUD, key declarations, validation, encrypted values, copy, clone, and bulk apply |
| [`CAP-HUMAN-ACCESS`](./docs/status/README.md#cap-human-access) Human identity and access | OIDC including Google and tenant-specific Microsoft Entra, GitHub OAuth2, policy-controlled federated and verified local email signup, explicit identity linking and invitation claims, browser and device CLI login, WebAuthn, TOTP, recovery, sessions, grants, role templates, protected environments, and org/instance member invitations |
| [`CAP-PRIVACY-OPERATIONS`](./docs/status/README.md#cap-privacy-operations) Self-hosted privacy operations | Host-local subject export, correction, restriction, release, identity erasure and restore receipt replay; bounded audited audit retention; doctor evidence collection and operator privacy documentation |
| [`CAP-MATRIX-DISCLOSURE`](./docs/status/README.md#cap-matrix-disclosure) Matrix and disclosure UI | Embedded app shell, environment matrix, row editor, problems filter, reveal/copy ceremonies, protected publish flows, key declaration from the matrix, catalogue declaration detail and editing, and key rename/reclassify/delete |
| [`CAP-MACHINE-ACCESS`](./docs/status/README.md#cap-machine-access) Machine access | Service accounts with browser create/delete, display-once credentials, OIDC workload federation with browser issuer and binding administration, receiving-side connection credentials, and machine-access UI |
| [`CAP-MULTI-INSTANCE`](./docs/status/README.md#cap-multi-instance) Multi-instance workspaces | Directory-tier remotes and browser-direct workspace sessions |
| [`CAP-ENTERPRISE-IDENTITY`](./docs/status/README.md#cap-enterprise-identity) Enterprise identity protocols | SAML service-provider support and SCIM provisioning, fully open-source |
| [`CAP-BACKUP-RESTORE`](./docs/status/README.md#cap-backup-restore) Backup and restore | Encrypted export/restore plus the cross-engine recovery drill |
| [`CAP-REVISION-LIFECYCLE`](./docs/status/README.md#cap-revision-lifecycle) Revision lifecycle | Drafts, snapshots, selective publish, rollback, durable pins, retention, GC, and history restore/pin lifecycle |
| [`CAP-ADMINISTRATION-UI`](./docs/status/README.md#cap-administration-ui) Administration UI | Members at organisation, project and instance scope, registration policy editing, organisation rename and origin filtering, organisation/project/instance settings, account security and credential establishment, browser step-up, OIDC/OAuth2/SAML/SCIM provider administration, active-mailer status and test send, organisation, project and environment audit query and export, and remote cryptographic maintenance |
| [`CAP-IMPORTS-ONBOARDING`](./docs/status/README.md#cap-imports-onboarding) Imports and onboarding | Kubernetes, SOPS, and Infisical file imports; live Kubernetes and Vault/OpenBao connectors; import wizard; dotenv scaffolding; browser imports of .env, Kubernetes, Infisical, and Vault/OpenBao sources |
| [`CAP-DELIVERY`](./docs/status/README.md#cap-delivery) Delivery | Compose delivery and `hikyo run`, Kubernetes operator/CRDs, Forgejo, GitHub Actions, GitLab CI/CD variables, Cloudflare Workers/Pages, AWS Secrets Manager, Vault/OpenBao KV v2, and encrypted webhook adapters with multi-target synchronization and a browser-operated adapter lifecycle, and machine-reveal opt-in |
| [`CAP-KEY-ROTATION`](./docs/status/README.md#cap-key-rotation) Key rotation | Root, master, DEK, token, and scanning-key rotation plus resumable re-encryption |
| [`CAP-SECRET-SCANNING`](./docs/status/README.md#cap-secret-scanning) Secret scanning | Surface-1 warnings and Surface-2 blocks on every CLI/API value ingress |
| [`CAP-REPOSITORY-SCANNING`](./docs/status/README.md#cap-repository-scanning) Repository and CI secret scanning | Local `hikyo scan` over files, staged and unstaged changes, Git history and commit ranges with the value-entry ruleset, redacted table/JSON/SARIF output, reviewed suppressions, bounded budgets, and stable CI exit codes |
| [`CAP-PRODUCTION-OPS`](./docs/status/README.md#cap-production-ops) Production operations | All registered operational bounds, doctor, upgrade path, no-egress posture, pinned operator resource limits, and native arm64 operator and floor acceptance |
| [`CAP-SUPPLY-CHAIN-SITE`](./docs/status/README.md#cap-supply-chain-site) Supply chain and project site | Signed release pipeline, SBOMs, documentation/governance site, matching icons, and offline-capable PWA |
| [`CAP-BROWSER-SCANNING`](./docs/status/README.md#cap-browser-scanning) Secret scanning in the browser | Surface-1 warn dialog on matrix editing and the Surface-2 block dialog on the declaration editor |
| [`CAP-WEBUI-PARITY`](./docs/status/README.md#cap-webui-parity) WebUI parity | Executable parity registry over every public operation with closed exception classes, browser-only lifecycle acceptance from an empty organisation to Kubernetes-ready delivery, recovery-code sign-in, project and environment audit, browser administration of identity providers, adapters, and remote crypto, and dynamic-secret provider and lease management |

### Partially implemented

| Feature | What works now | Needed for complete implementation |
| --- | --- | --- |
| [`CAP-MEMBER-ACCESS-RULES`](./docs/status/README.md#cap-member-access-rules) Member access rules | Operative human access rules with project, environment and key/folder selectors; rule-local exceptions and widening confirmation; selector-bound delegation and atomic replacement; per-key publish/history and definition checks; unified Members cards; Who can...? from the chokepoint's own evaluation through the `rule.resolve` API, the `hikyo access who-can` CLI verb and both Members surfaces, with machines marked and environments matched by name, pinned by shared server answer fixtures (#1474); workload and automation rules in the API, the CLI and the Machine access rule editor under the machine allowlists, depth and widening gate; all-projects human rules covering every project, later ones included, with environments selected by name and folder-only key narrowing, read-time project expansion, creation against the exact current project list and a kept last project (#1446); environment selection by name across a rule's projects, including all-projects rules, with confirmed and audited widening on environment rename, create, clone, delete and definitions apply, a delete that fails closed until its widening is confirmed, the machine widening gate, and the schema 104 upgrade that converts or splits id-bound rules and disables, with an audited reason, those it cannot keep exactly or that were invalid before it for a defect a split or conversion could remove (#1447) | A manager without See cannot name environments for an Only selector (#1712); whether folder selectors bind to a path or an identified folder is still open in the ADR. For #15 only, the owner accepted Astra-high verification plus independent Sol 6.1-high source review; the reconciliation preserves the skipped quota-gated pass and its limitations. |
| [`CAP-PUBLIC-RELEASE`](./docs/status/README.md#cap-public-release) Public release and distribution | Latest stable v1.2.0 published 2027-01-02 from source 8ce89999d682a4d6333fa5abc3bf9a85db647bba with 80 public assets, signed manifest, SBOMs, published image and chart, trust sync recorded in release/trust and a Homebrew cask. The macOS desktop app desktop-v1.2.0 was published the same day from the same source. Stable v1.1.0 (2026-11-08, source c56b8b44820a6e088920759f974aabc456d737ef) came before it. Immutable stable v1.0.0 (2026-11-01, source 2ac7bb36633d3ae0a99d7724968ca8c3cbf18334) established the API/CLI freeze; its canonical publication and public-manifest readback passed within the bounded software claim. | Wider normative acceptance remains partial: separate clean-Mac/Intel/Homebrew qualification; the 15 desktop checks by hand, waived by the owner for 1.2.0 only and not run; GitHub #1116 and owner-skipped GitLab #1119; MCP #651, collector #1037, alerts #1038 and per-installation #1055; PVR/acknowledgment receipts #1117. Each stable trust sync updates this entry. Existing result levels and future targets remain; publication alone marks none of these as passed. |

</details>
<!-- implementation-status:end -->

## Project

| Read | For |
| --- | --- |
| [Core concepts](https://hikyo.app/docs/core-concepts/) | The model in depth |
| [Architecture decision records](./docs/adr/README.md) · [Specifications](./docs/spec/README.md) | Why it works this way |
| [Contributing](./CONTRIBUTING.md) · [Governance](./GOVERNANCE.md) · [Public notices](./docs/governance-notices.md) | How to take part |
| [Security](./SECURITY.md) · [Support](./SUPPORT.md) · [Trademark](./TRADEMARK.md) | Policies |

Hikyo is licensed under the [Mozilla Public License 2.0](./LICENSE).

## Sponsors

<p align="center">
  <a href="https://vu.nl/en">
    <img alt="Vrije Universiteit Amsterdam logo" src="./docs/assets/sponsors/vu-amsterdam.png" width="240">
  </a>
  <br><br>
</p>

<p align="center">
  <a href="https://codspeed.io/?utm_source=oss-sponsorship&utm_medium=hikyo-org">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="https://codspeed.io/codspeed-logo-dark.svg">
      <source media="(prefers-color-scheme: light)" srcset="https://codspeed.io/codspeed-logo-light.svg">
      <img alt="CodSpeed logo" src="https://codspeed.io/codspeed-logo-light.svg" width="150">
    </picture>
  </a>
  &emsp;&emsp;
  <a href="https://www.coderabbit.ai/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="https://www.coderabbit.ai/content/assets/white-typemark.svg">
      <source media="(prefers-color-scheme: light)" srcset="https://www.coderabbit.ai/content/assets/orange-typemark.svg">
      <img alt="CodeRabbit logo" src="https://www.coderabbit.ai/content/assets/orange-typemark.svg" width="150">
    </picture>
  </a>
</p>

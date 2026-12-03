<div align="center">
  <a href="https://hikyo.app/">
    <img src="./docs/site/public/favicon.svg" alt="Hikyo" width="128" />
  </a>

  <h1>Hikyo</h1>

  <p><strong>Secrets and configuration you can reason about.</strong></p>

  <p>
    A fully open-source, self-hosted control plane for explicit values across
    development, staging, and production.
  </p>

  <p>
    <a href="https://hikyo.app/docs/"><strong>Documentation</strong></a> ·
    <a href="https://hikyo.app/docs/getting-started/">Getting started</a> ·
    <a href="https://hikyo.app/docs/self-hosting/">Self-hosting</a> ·
    <a href="./CONTRIBUTING.md">Contributing</a> ·
    <a href="./docs/security-testing.md">Security checks</a>
  </p>

  <p>
    <a href="https://github.com/Hikyo-Org/Hikyo/actions/workflows/ci.yml"><img alt="CI status" src="https://github.com/Hikyo-Org/Hikyo/actions/workflows/ci.yml/badge.svg?branch=main" /></a>
    <a href="./LICENSE"><img alt="Mozilla Public License 2.0" src="https://img.shields.io/badge/license-MPL--2.0-3b82f6" /></a>
    <a href="https://app.codspeed.io/Hikyo-Org/Hikyo?utm_source=badge"><img src="https://img.shields.io/endpoint?url=https://codspeed.io/badge.json" alt="CodSpeed"/></a>
  </p>
</div>

> [!IMPORTANT]
> [The latest stable Hikyo release](https://github.com/Hikyo-Org/Hikyo/releases/latest) is published.
> Use the [installation guide](https://hikyo.app/docs/installation/) for verified
> downloads. Distribution status and remaining qualification are recorded under
> [`CAP-PUBLIC-RELEASE`](./docs/status/README.md#cap-public-release).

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
| [`CAP-DELIVERY`](./docs/status/README.md#cap-delivery) Delivery | Compose delivery and `hikyo run`, Kubernetes operator/CRDs, Forgejo, GitHub Actions, GitLab CI/CD variables, Cloudflare Workers/Pages, AWS Secrets Manager, and Vault/OpenBao KV v2 adapters with multi-target synchronization and a browser-operated adapter lifecycle, and machine-reveal opt-in |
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
| [`CAP-MEMBER-ACCESS-RULES`](./docs/status/README.md#cap-member-access-rules) Member access rules | Operative human access rules with project, environment and key/folder selectors; rule-local exceptions and widening confirmation; selector-bound delegation and atomic replacement; per-key publish/history and definition checks; unified Members cards and client-side Who can...? over disclosed grants and rules, with machines marked, and the server-side `rule.resolve` API; workload and automation rules in the API, the CLI and the Machine access rule editor under the machine allowlists, depth and widening gate; all-projects human rules covering every project, later ones included, with environments selected by name and folder-only key narrowing, read-time project expansion, creation against the exact current project list and a kept last project (#1446); environment selection by name across a rule's projects, including all-projects rules, with confirmed and audited widening on environment rename, create, clone, delete and definitions apply, a delete that fails closed until its widening is confirmed, the machine widening gate, and the schema 102 upgrade that converts or splits id-bound rules and disables, with an audited reason, those it cannot keep exactly or that were invalid before it for a defect a split or conversion could remove (#1447) | The `hikyo access who-can` CLI verb (decided 2026-11-20; its name matching added 2026-11-28), its tests, and parity tests between the web resolver and `rule.resolve`, all in #1474. For #15 only, the owner accepted Astra-high verification plus independent Sol 6.1-high source review; the reconciliation preserves the skipped quota-gated pass and its limitations. |
| [`CAP-PUBLIC-RELEASE`](./docs/status/README.md#cap-public-release) Public release and distribution | Latest stable v1.1.0 published 2026-11-08 from source c56b8b44820a6e088920759f974aabc456d737ef with 80 public assets, signed manifest, SBOMs, published image and chart, trust sync recorded in release/trust and a Homebrew cask. Immutable stable v1.0.0 (2026-11-01, source 2ac7bb36633d3ae0a99d7724968ca8c3cbf18334) established the API/CLI freeze; its canonical publication and public-manifest readback passed within the bounded software claim. | Wider normative acceptance remains partial: separate clean-Mac/Intel/Homebrew qualification; GitHub #1116 and owner-skipped GitLab #1119; MCP #651, collector #1037, alerts #1038 and per-installation #1055; PVR/acknowledgment receipts #1117. Each stable trust sync updates this entry. Existing result levels and future targets remain; publication alone does not close #79. |

</details>
<!-- implementation-status:end -->

## One matrix. No hidden inheritance.

Hikyo makes every environment answer for itself. A value is explicitly `set`
or `absent`; production never silently borrows a development default.

| Key | development | staging | production |
| --- | :---: | :---: | :---: |
| `DATABASE_URL` | ● secret set | ● secret set | ● secret set |
| `LOG_LEVEL` | `debug` | `info` | `info` |
| `SENTRY_DSN` | ○ absent | ● secret set | ● secret set |

The same model is available through the embedded web UI, CLI, API, and the
macOS [desktop app](https://hikyo.app/docs/desktop-app/) (not published yet). The Hikyo server ships
as one Go binary and supports both SQLite and PostgreSQL. The desktop app is a
separate client for hosted instances and contains no server.

## What makes Hikyo different

- **Explicit state.** Empty never means “inherited,” “unknown,” or “use a
  default.” Each environment records `set` or `absent`.
- **Declarations before values.** Define config vs. secret, validation, and
  presence rules first. Stage edits as drafts, then validate and publish them
  before they change the delivered snapshot.
- **Deliberate secret disclosure.** Normal reads return metadata and presence.
  Reveal and copy require reauthentication and create dedicated audit events.
- **One authorization chokepoint.** Humans, machine identities, and local
  break-glass use the same capability-and-scope decision model.
- **Self-hosting is the product.** One server binary, an embedded UI, your
  database, your root key, and no enterprise-only implementation.

## Quick start

For a published binary, start with the
[installation guide](https://hikyo.app/docs/installation/). The source-build
steps below run a local evaluation instance.

Requires Go 1.27.4+, Node.js 26.12.1 (see [`.nvmrc`](./.nvmrc)), Corepack 0.35.0,
and pnpm 12.21.0.

```bash
git clone https://github.com/Hikyo-Org/Hikyo.git
cd Hikyo

npm install --global --ignore-scripts corepack@0.35.0
corepack enable
corepack install --global pnpm@12.21.0
pnpm --dir clients/ts install --frozen-lockfile
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build -tags ui -o ./bin/hikyo ./cmd/hikyo

mkdir -m 700 .hikyo-runtime
./bin/hikyo server --dev --cli-socket "$PWD/.hikyo-runtime/cli.sock"
```

Open <http://localhost:8080>. The command creates `hikyo-dev.db` and a
permission-`0600` root key in the current directory.

Local CLI authentication uses the same-user Unix socket, not the browser's
plaintext loopback TCP listener:

```bash
./bin/hikyo login http://localhost:8080 --local --as admin \
  --socket "$PWD/.hikyo-runtime/cli.sock"
```

`--dev` is loopback-only and intended for evaluation. A `-tags ui` build embeds
the browser app; a plain `go build` produces an API-only binary.

WebAuthn requires a hostname in the public origin. Local development uses
`localhost` even when the server binds a loopback IP. For a configured server,
set `HIKYO_EXTERNAL_ORIGIN` to its HTTPS hostname; an explicit IP-address origin
is rejected at startup.

Next, follow [Getting started](https://hikyo.app/docs/getting-started/) to create
the first administrator, then [Your first project](https://hikyo.app/docs/first-project/)
to declare a key and set its first value.

## CLI at a glance

The `hikyo` binary handles both operator and day-to-day client workflows. Against
a hosted instance the CLI needs no server on your Mac: run
`hikyo login <instance-url> --tls-mode system-ca` (for a publicly trusted
certificate) and go.

```bash
# Operate the instance
hikyo server [--dev] [--listen ADDR] [--cli-socket PATH] [--root-key-file PATH]
hikyo migrate [--dev]
hikyo admin [--dev] create --username admin
hikyo backup [--dev] export --out <dir> --recipient <age-recipient>
hikyo restore [--dev] run --from <archive> --identity-file <path>
sudo hikyo upgrade [--target VERSION]
hikyo update channel stable|nightly|off
hikyo update check

# Create a scoped environment
hikyo login <instance-url> --tls-mode system-ca --local --as <user>
hikyo org create --name <name>
hikyo project create --name <name> --org <org-id>
hikyo env create --name <name> --org <org-id> --project <project-id>
hikyo context create <name> --instance <url> --org <id> --project <id> --env <id>

# Declare and manage values
hikyo key create --context <ctx> --name NAME --classification config|secret \
  --declaration '{"rule":{"type":"string"}}'
hikyo values set NAME --context <ctx> --value-file PATH
hikyo values get NAME --context <ctx>
hikyo values get NAME --context <ctx> --reveal --output-file PATH
hikyo values list --context <ctx>
hikyo values diff --context <ctx> --left development --right production
hikyo values copy --context <ctx> --from staging --to production --keys NAME
```

New HTTPS trust requires an explicit `--tls-mode system-ca` or `--tls-mode spki`
choice before connecting. Existing stored and provisioned pins retain their
behavior; a missing pin never enables CA verification.

Secret values never belong in command-line arguments. Use `--value-file` or
`--stdin`. Every command answers `--help` at any depth (`hikyo values set --help`,
`hikyo help adapter target`). See the complete
[CLI reference](https://hikyo.app/docs/cli-reference/).

## Run in production

Outside `--dev`, provide a datastore, native TLS certificate, external origin,
and root key:

```bash
HIKYO_DB=sqlite:/var/lib/hikyo/hikyo.db \
HIKYO_EXTERNAL_ORIGIN=https://hikyo.example.com \
./hikyo server --listen 0.0.0.0:8443 \
  --operational-listen 127.0.0.1:8081 \
  --tls-cert-file /etc/hikyo/tls.crt \
  --tls-key-file /etc/hikyo/tls.key \
  --root-key-file /etc/hikyo/root.key
```

`HIKYO_DB` accepts `sqlite:PATH` or a PostgreSQL DSN. Native TLS reloads renewed
files without restart. Reverse-proxy mode remains available when exact trusted
proxy CIDRs are configured; never expose that plaintext listener directly.

Read [Self-hosting](https://hikyo.app/docs/self-hosting/) before deployment and
[Configuration](https://hikyo.app/docs/configuration/) for every flag and
environment variable.

## Fully open. One product.

Every capability required to run Hikyo in production is and will remain open
source; there is no `/ee` directory and there will never be one.

The enforceable commitment and amendment process live in
[GOVERNANCE.md](./GOVERNANCE.md#fully-open-pledge).

## Explore the project

| Goal | Start here |
| --- | --- |
| Learn the model | [Core concepts](https://hikyo.app/docs/core-concepts/) |
| Build from source | [Installation](https://hikyo.app/docs/installation/) |
| Operate an instance | [Self-hosting](https://hikyo.app/docs/self-hosting/) |
| Use the terminal | [CLI reference](https://hikyo.app/docs/cli-reference/) |
| Contribute code | [Contributing guide](./CONTRIBUTING.md) |
| Read the design decisions | [Architecture decision records](./docs/adr/README.md) and [specification set](./docs/spec/README.md) |

[Security](./SECURITY.md) · [Support](./SUPPORT.md) ·
[Governance](./GOVERNANCE.md) · [Trademark](./TRADEMARK.md)

## License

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

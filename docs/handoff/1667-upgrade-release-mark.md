# #1667: `sudo hikyo upgrade` records the installed release

## Done

- `RunAutomaticUpgrade` (manual and native security maintenance) calls the same
  `ReleasePolicy.RecordInstall` gate as `hikyo update`, writing
  `/root/.local/state/hikyo/release-trust-installed.json`, which
  `install/upgrade-nightly.sh` always reads.
- All three call sites go through `recordUpgradeInstall`, or `RecordInstall`
  below it, so #1668 can put one lock around check, record and replace.

## Not changed

- Compat trust writes no mark, as for `hikyo update`; the bridge reads none there.
- Container and unattended upgrades: the native bridge does not apply to them.
- Security rollback keeps the higher mark.

## Not verified

- No real systemd root host run.

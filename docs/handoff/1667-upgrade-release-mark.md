# #1667 and #1668: installed-release mark written and serialized

## Done

- `RunAutomaticUpgrade` (manual and native security maintenance) calls the same
  `ReleasePolicy.RecordInstall` gate as `hikyo update`, writing
  `/root/.local/state/hikyo/release-trust-installed.json`, which
  `install/upgrade-nightly.sh` always reads.
- #1668: `ReleasePolicy.LockInstall` (flock on `release-trust-installed.lock`)
  is held over check, record and replace by `hikyo upgrade`, `hikyo update`,
  `ReplaceWithPrepared` and `install.sh`. The PQ floor read-modify-write holds
  `release-trust-pq.json.lock`.
- At the PQ floor sequence `RecordInstall` accepts only the installed release or
  the one in `release-trust-pq-release.json`, written by PQ verification. The
  floor format is unchanged, so older binaries still read it.
- `RecordInstall` syncs the state directory's ancestors; an unreadable one is
  covered by flushing every filesystem, any other failure fails the record.
- As root on Linux, `LockInstall` and `install.sh` also take root's lock first.
- A floor written without the verified-release file is settled by
  `RecordAdmittedInstall`: PQ verification of the upgrade target.
- Both upgrade branches stop the service only through `lockRecordAndFence`.
- Under `compat`, `hikyo update` takes no lock, even beside a strict upgrade.
- `install/upgrade-nightly.sh` only reads the mark; the coordinator it starts
  records under the lock, so the script takes none.

## Not changed

- Compat trust writes no mark, as for `hikyo update`; the bridge reads none there.
- Container and unattended upgrades: the native bridge does not apply to them.
- Security rollback keeps the higher mark.

## Not verified

- No real systemd root host run.

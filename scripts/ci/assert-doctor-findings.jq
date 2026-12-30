# Authenticated instance doctor acceptance for a fresh deployment. These are
# measured server findings, not a replacement health response. $engine names
# the deployment under test so remote PostgreSQL capacity cannot pass as local.
def expected_codes:
  ["adapter-targets", "admin-channel", "argon2-floor", "backup-retention", "backup-rpo", "data-volume",
   "database-durability", "instance-step-up", "pairing-protocol", "pin-expiry", "pki", "project-storage", "reencrypt",
   "remote-pairing-protocol",
   "restore-drill", "retention-prune", "root-escrow", "root-rotation", "rotation"] | sort;

(.status == (if $volume_severity == "error" then "error" else "warning" end)) and
# $listener is "tls" or "plaintext": listener-tls-profile is required exactly
# where the native listener serves TLS.
([.findings[].code] | sort == (expected_codes + (if $listener == "tls" then ["listener-tls-profile"] else [] end) | sort)) and
all(.findings[];
  (.provider == "-") and
  (.message | type == "string" and length > 0) and
  (if .code == "retention-prune" then (.severity == "ok" or .severity == "warn")
   elif .code == "backup-retention" or .code == "backup-rpo" or .code == "restore-drill" then .severity == "warn"
   elif .code == "root-escrow" then .severity == "warn"
   # A fresh deployment accepts public web PKI (exception E-23).
   elif .code == "admin-channel" then .severity == "warn"
   elif .code == "data-volume" then
     if $engine == "postgres" then .severity == "unknown" and $volume_severity == "unknown"
     elif $engine == "sqlite" then
       (.severity == $volume_severity) and
       (["ok", "warn", "error"] | index($volume_severity) != null) and
       (if .severity == "error" then
         (.message | capture("volume (?<used>[0-9]+[.][0-9]+)%").used | tonumber >= 90)
        else true end)
     else false end
   else .severity == "ok" end))

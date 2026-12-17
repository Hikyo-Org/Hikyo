# Trust list for fork pull requests (#813).
#
# CI validates a fork pull request only when its author is vouched here or has
# write access to the repository (collaborators need no entry). Both pr-validation
# and pr-gate read this file from the default branch, so a pull request
# cannot vouch for itself: vouching takes a merged change to this file.
#
# A maintainer with write access can also vouch by adding the `vouched` label to
# one of the author's pull requests. pr-gate then admits that pull request, and
# vouch-sync (.github/workflows/vouch-sync.yml) keeps one pull request from
# automation/vouched that adds the labeled authors here. A denouncement below
# overrides the label. Review and merge that pull request like any other change.
#
# vouch also passes, without consulting this file, any login ending in "[bot]"
# and any account with write access. Every fork workflow run still needs a
# maintainer's approval.
#
# Syntax (https://github.com/mitchellh/vouch):
#   github:username
#   -github:username reason for denouncement
#
# Keep entries sorted alphabetically.
github:flaviomartil
github:oleg-koval
github:valentinhl

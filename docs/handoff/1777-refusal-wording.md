# #1777: refusal reasons, accepted wording

**Decided by the owner, 2026-12-30:** the wording shipped in
[#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) is accepted. A Forgejo
federation issuer registers; creating a binding on it is refused, and the
refusal names the reason (Forgejo Actions tokens expose no immutable repository
identity). Help text, the machine identities guide and the server agree. No code
or documentation change follows.

Issue #1777 asked for the registration itself to be refused. That is not built:
the [machine identities ADR](../adr/machine-identities.md) lists Forgejo as an
issuer type.

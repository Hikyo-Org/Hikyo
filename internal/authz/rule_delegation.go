package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// AuthorizeRule proves a member-management operation against the complete
// selector being changed, rather than a single representative key. It shares
// all caller, assurance, denial and proof checks with Authorize.
func (a *TxAuthorizer) AuthorizeRule(ctx context.Context, caller Identity, op Operation, scope domain.Scope, target domain.Rule) (Proof, error) {
	if op != OpRuleCreate && op != OpRuleRevoke && op != OpRuleListProject {
		return nil, fmt.Errorf("authz: operation %q does not address a rule selector", op)
	}
	if caller.Principal == "" || target.Org != scope.Org || !target.Where.Names(scope.Project) {
		return nil, fmt.Errorf("authz: invalid rule authorization target")
	}
	if caller.Class == domain.ClassInstanceConn {
		return a.Authorize(ctx, caller, op, scope)
	}
	spec, ok := registry.authorizationSpec(op)
	if !ok {
		return nil, fmt.Errorf("authz: operation %q is not in the operation registry", op)
	}
	return a.authorizeTenant(ctx, caller, op, spec, scope, nil, &target)
}

// AuthorizeRuleList admits a project membership read through any live Manage
// access selector. The service must filter the listing with RulesManageable
// once, before resolving principal names or rendering selector metadata.
func (a *TxAuthorizer) AuthorizeRuleList(ctx context.Context, caller Identity, scope domain.Scope) (Proof, error) {
	grants, err := a.callerGrants(ctx, caller)
	if err != nil {
		return nil, err
	}
	if evaluate(Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}}, scope, grants) {
		return a.Authorize(ctx, caller, OpRuleListProject, scope)
	}
	if rulesApply(caller) {
		rules, err := a.r.RulesWithin(ctx, caller.Principal, scope.Org, scope.Project)
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			if rule.Org == scope.Org && rule.Capability == domain.CapManageMembers && rule.Validate() == nil && rule.Where.Names(scope.Project) {
				return a.AuthorizeRule(ctx, caller, OpRuleListProject, scope, rule)
			}
		}
	}
	return a.Authorize(ctx, caller, OpRuleListProject, scope)
}

// RulesManageable evaluates a listing against one live authorization snapshot.
// Key metadata is shared only inside this call, never across later mutations.
// Every target belongs to scope's project, and the caller's rules are bound
// within it, so rules of other organisations cost no environment read (#1656).
func (a *TxAuthorizer) RulesManageable(ctx context.Context, caller Identity, targets []domain.Rule, scope domain.Scope) ([]bool, error) {
	project := scope.Project
	for _, target := range targets {
		if target.Org != scope.Org {
			return nil, fmt.Errorf("authz: invalid rule authorization target")
		}
	}
	grants, err := a.callerGrants(ctx, caller)
	if err != nil {
		return nil, err
	}
	var rules []domain.Rule
	if rulesApply(caller) {
		rules, err = a.r.RulesWithin(ctx, caller.Principal, scope.Org, project)
		if err != nil {
			return nil, err
		}
	}
	type keyAddress struct {
		org domain.OrgID
		id  string
	}
	folders := map[keyAddress]domain.RuleKey{}
	// One environment read per org and project for every target, as for key metadata:
	// the same transaction, so no row can change between targets.
	envRefs := map[domain.Scope][]domain.EnvRef{}
	// The held rules' keys are the same for every target: prepared once.
	ruleKeys, holdsRule := heldKeyIDs(rules, domain.CapManageMembers, scope.Org)
	held := make([]bool, len(targets))
	for i, target := range targets {
		target.Where = delegatedWhere(target)
		resolve := func(id string) (domain.RuleKey, error) {
			address := keyAddress{org: target.Org, id: id}
			if key, ok := folders[address]; ok {
				if key.ID == "" {
					return key, domain.ErrNotFound
				}
				return key, nil
			}
			key, err := a.r.ResolveRuleKey(ctx, string(target.Org), string(project), id, "")
			// An absent key is remembered as the zero key: rules of other
			// projects name keys this one does not have, for every target.
			if err == nil || errors.Is(err, domain.ErrNotFound) {
				folders[address] = key
			}
			return key, err
		}
		refs := func() ([]domain.EnvRef, error) {
			at := domain.Scope{Org: target.Org, Project: project}
			if got, ok := envRefs[at]; ok {
				return got, nil
			}
			got, err := a.r.RuleEnvRefs(ctx, string(target.Org), string(project))
			if err == nil {
				envRefs[at] = got
			}
			return got, err
		}
		held[i], err = a.ruleSelectorHeldResolving(ctx, domain.Scope{Org: target.Org, Project: project}, grants, rules, domain.CapManageMembers, target.Where, withTargetKeyIDs(ruleKeys, holdsRule, target.Where.KeysIn(project)), resolve, refs)
		if err != nil {
			return nil, err
		}
	}
	return held, nil
}

func (a *TxAuthorizer) ruleDelegationHeld(ctx context.Context, f Formula, chain domain.Scope, grants []domain.Grant, rules []domain.Rule, target domain.Rule) (bool, error) {
	target.Where = delegatedWhere(target)
	for _, atom := range f {
		if evaluate(Formula{atom}, chain, grants) {
			continue
		}
		if atom.Cap != domain.CapManageMembers {
			return false, nil
		}
		held, err := a.ruleSelectorHeld(ctx, chain, grants, rules, domain.CapManageMembers, target.Where)
		if err != nil || !held {
			return false, err
		}
	}
	return true, nil
}

// RuleFutureProjectsHeld is the future-project half of the authority over an
// all-projects rule (ADR D7, #1446). AuthorizeRule and RuleCapabilityHeld
// prove the caller in every current project; a rule over all projects also
// reaches every project created later, so the caller's management and the
// conferred capability must cover domain.FutureProjectWitness as well. Only an
// org- or instance-scope grant, or another all-projects rule, names it: a
// list of today's projects never covers tomorrow's.
func (a *TxAuthorizer) RuleFutureProjectsHeld(ctx context.Context, caller Identity, target domain.Rule) (manage, capability bool, err error) {
	if !target.Where.AllProjects {
		return false, false, fmt.Errorf("authz: the future-project check addresses an all-projects rule")
	}
	grants, err := a.callerGrants(ctx, caller)
	if err != nil {
		return false, false, err
	}
	// Containment reads only each rule's names and keys, which only the
	// witness project's all-projects rules reach, so binding within the
	// witness changes no answer and costs no per-organisation environment
	// read (#1866).
	var rules []domain.Rule
	if rulesApply(caller) {
		rules, err = a.r.RulesWithin(ctx, caller.Principal, target.Org, domain.FutureProjectWitness)
		if err != nil {
			return false, false, err
		}
	}
	chain := domain.Scope{Org: target.Org, Project: domain.FutureProjectWitness}
	manage, err = a.ruleDelegationHeld(ctx, Formula{{Cap: domain.CapManageMembers, At: domain.LevelProject}}, chain, grants, rules, target)
	if err != nil || !manage {
		return false, false, err
	}
	w := delegatedWhere(target)
	capability, err = a.ruleSelectorHeld(ctx, chain, grants, rules, target.Capability, w)
	return manage, capability, err
}

// RuleCapabilityHeld is the grantor bound. A selector may not confer a
// capability beyond the grantor's own reach, including future objects on an
// all-except axis. This is separate from the management proof: possessing
// Manage access never implies Reveal or Publish.
func (a *TxAuthorizer) RuleCapabilityHeld(ctx context.Context, caller Identity, target domain.Rule, project domain.ProjectID) (bool, error) {
	grants, err := a.callerGrants(ctx, caller)
	if err != nil {
		return false, err
	}
	var rules []domain.Rule
	if rulesApply(caller) {
		// Every selector compared lies within project of target.Org (#1866).
		rules, err = a.r.RulesWithin(ctx, caller.Principal, target.Org, project)
		if err != nil {
			return false, err
		}
	}
	w := delegatedWhere(target)
	return a.ruleSelectorHeld(ctx, domain.Scope{Org: target.Org, Project: project}, grants, rules, target.Capability, w)
}

func (a *TxAuthorizer) ruleSelectorHeld(ctx context.Context, chain domain.Scope, grants []domain.Grant, rules []domain.Rule, capability domain.Capability, target domain.Where) (bool, error) {
	resolve := func(id string) (domain.RuleKey, error) {
		return a.r.ResolveRuleKey(ctx, string(chain.Org), string(chain.Project), id, "")
	}
	refs := func() ([]domain.EnvRef, error) {
		return a.r.RuleEnvRefs(ctx, string(chain.Org), string(chain.Project))
	}
	return a.ruleSelectorHeldResolving(ctx, chain, grants, rules, capability, target, selectorKeyIDs(rules, capability, chain, target), resolve, refs)
}

func (a *TxAuthorizer) ruleSelectorHeldResolving(ctx context.Context, chain domain.Scope, grants []domain.Grant, rules []domain.Rule, capability domain.Capability, target domain.Where, keyIDs []string, resolve func(string) (domain.RuleKey, error), envRefs func() ([]domain.EnvRef, error)) (bool, error) {
	// Legacy grants still satisfy the same atom. Environment grants can cover
	// an only-environments selector, but never an all/future selector.
	if evaluate(Formula{{Cap: capability, At: domain.LevelProject}}, chain, grants) {
		return true, nil
	}
	// Environments compare by name (#1447): bind the target and name the
	// environment grants against the project's environments now.
	refs, err := envRefs()
	if err != nil {
		return false, err
	}
	// Every key is read before the first answer that depends on the project,
	// whether or not it exists, so a refusal costs the same in each (#1611).
	keys := map[string]domain.RuleKey{}
	for _, id := range keyIDs {
		key, err := resolve(id)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		keys[id] = key
	}
	target = target.BindEnvs(refs)
	// An only list naming nothing is no rule (Validate refuses it). It is
	// left when sent ids match no environment, so refusing it here keeps an
	// unknown id answering as a known one outside the caller's authority.
	if target.EnvMode == domain.AxisOnly && len(target.EnvNames) == 0 {
		return false, nil
	}
	// Environment grants hold an only-list whose every name matches an
	// environment now; a name matching none stands for an environment that
	// does not exist yet, which no grant covers.
	if target.EnvMode == domain.AxisOnly && len(target.EnvNames) > 0 && len(target.Envs[chain.Project]) == len(target.EnvNames) {
		all := true
		for _, env := range target.Envs[chain.Project] {
			s := chain
			s.Env = env
			if !evaluate(Formula{{Cap: capability, At: domain.LevelEnv}}, s, grants) {
				all = false
				break
			}
		}
		if all {
			return true, nil
		}
	}
	var selectors []domain.Where
	allFolders := map[string]string{}
	for _, grant := range grants {
		// A grant follows its environment's id while an all-environments
		// target follows names, including environments created later: a
		// grant's current name must not stand in for a future one.
		if grant.Scope.Env == "" || target.EnvMode == domain.AxisAll {
			continue
		}
		s := chain
		s.Env = grant.Scope.Env
		name, ok := domain.EnvRefName(refs, chain.Project, grant.Scope.Env)
		if ok && evaluate(Formula{{Cap: capability, At: domain.LevelEnv}}, s, []domain.Grant{grant}) {
			selectors = append(selectors, domain.Where{Projects: []domain.ProjectID{chain.Project}, EnvMode: domain.AxisOnly, EnvNames: []string{name}, KeyMode: domain.AxisAll}.BindEnvs(refs))
		}
	}
	for _, rule := range rules {
		if rule.Org != chain.Org || rule.Capability != capability || rule.Validate() != nil || !rule.Where.Names(chain.Project) {
			continue
		}
		outer := rule.Where
		if capability == domain.CapRead {
			outer.KeyMode, outer.Keys = domain.AxisAll, nil
		}
		folders := map[string]string{}
		for _, items := range [][]domain.RuleKeyItem{outer.KeysIn(chain.Project), target.KeysIn(chain.Project)} {
			for _, item := range items {
				if item.IsFolder {
					continue
				}
				key, ok := keys[item.KeyID]
				if !ok {
					return false, domain.ErrNotFound
				}
				folders[item.KeyID] = key.Folder
				allFolders[item.KeyID] = key.Folder
			}
		}
		if outer.ContainsWhereInProject(target, chain.Project, folders) {
			return true, nil
		}
		selectors = append(selectors, outer)
	}
	if len(selectors) > 0 {
		return domain.WhereUnionContainsInProject(selectors, target, chain.Project, allFolders), nil
	}
	return false, nil
}

// delegatedWhere is the selector a delegation check proves: See always confers
// the whole environment's catalogue (ADR D5), so it narrows no keys.
func delegatedWhere(target domain.Rule) domain.Where {
	w := target.Where
	if target.Capability == domain.CapRead {
		w.KeyMode, w.Keys = domain.AxisAll, nil
	}
	return w
}

// selectorKeyIDs lists the keys a rule-based selector check reads: the single
// keys of every rule held for capability in chain's org, whatever projects
// those name, and the target's in chain's project. With no such rule it reads
// none. It depends on the held rules and the requested ids alone, never on
// what exists, so missingScopeRefusalWork reads the same number (#1611).
func selectorKeyIDs(rules []domain.Rule, capability domain.Capability, chain domain.Scope, target domain.Where) []string {
	ids, held := heldKeyIDs(rules, capability, chain.Org)
	return withTargetKeyIDs(ids, held, target.KeysIn(chain.Project))
}

// heldKeyIDs is the held-rule half of selectorKeyIDs, sorted and unique, and
// whether any rule is held for capability in org.
func heldKeyIDs(rules []domain.Rule, capability domain.Capability, org domain.OrgID) (ids []string, held bool) {
	for _, rule := range rules {
		if rule.Org != org || rule.Capability != capability || rule.Validate() != nil {
			continue
		}
		held = true
		if capability == domain.CapRead {
			continue
		}
		for _, items := range rule.Where.Keys {
			for _, item := range items {
				if !item.IsFolder {
					ids = append(ids, item.KeyID)
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), held
}

// withTargetKeyIDs merges the target's single keys into the held rules' keys.
// It never writes to ids, which a batch shares between targets.
func withTargetKeyIDs(ids []string, held bool, target []domain.RuleKeyItem) []string {
	if !held {
		return nil
	}
	out := slices.Clip(ids)
	for _, item := range target {
		if item.IsFolder {
			continue
		}
		if i, found := slices.BinarySearch(out, item.KeyID); !found {
			out = slices.Insert(out, i, item.KeyID)
		}
	}
	return out
}

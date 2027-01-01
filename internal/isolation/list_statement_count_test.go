package isolation

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/definitions"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/testutil/reflectx"
)

// statementCounter counts the statements one session sends, by sqlc query name.
// It keeps no message bytes.
type statementCounter struct {
	mu    sync.Mutex
	names map[string]int
}

var sqlcNameRe = regexp.MustCompile(`-- name: (\w+)`)

func (c *statementCounter) Write(p []byte) (int, error) {
	if parts := strings.SplitN(string(p), "\t", 3); len(parts) == 3 && parts[0] == "F" && parts[1] == "Query" {
		name := "(unnamed)"
		if m := sqlcNameRe.FindStringSubmatch(parts[2]); m != nil {
			name = m[1]
		}
		c.mu.Lock()
		c.names[name]++
		c.mu.Unlock()
	}
	return len(p), nil
}

// during returns the statements call sends.
func (c *statementCounter) during(t *testing.T, call func() error) map[string]int {
	t.Helper()
	c.mu.Lock()
	c.names = map[string]int{}
	c.mu.Unlock()
	if err := call(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.names)
}

func statementTotal(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// assertFixedStatements fails when the larger read sent more statements.
func assertFixedStatements(t *testing.T, few, many map[string]int) {
	t.Helper()
	t.Logf("statements: few=%d many=%d", statementTotal(few), statementTotal(many))
	if statementTotal(few) == 0 || statementTotal(few) != statementTotal(many) {
		t.Errorf("statement count grew with the rows read: few=%d %v, many=%d %v", statementTotal(few), few, statementTotal(many), many)
	}
}

// seedListKeys declares n keys in prj_a1, alternating config and secret, every
// third one with an explicit presence rule in two other environments. env_a1
// holds a value for all but every fifth key; env_list holds a different value for
// every third one, so a read that loses its environment shows.
func seedListKeys(t *testing.T, db *store.DB, n int) []string {
	t.Helper()
	var keys, presence, names, set, elsewhere []string
	for i := range n {
		id, name := fmt.Sprintf("key_list_%03d", i), fmt.Sprintf("LIST_KEY_%03d", i)
		class, mode := "config", "none"
		if i%2 == 1 {
			class = "secret"
		}
		if i%3 == 0 {
			mode = "explicit"
			presence = append(presence,
				fmt.Sprintf("('org_a','prj_a1','%s','env_list','required')", id),
				fmt.Sprintf("('org_a','prj_a1','%s','env_prod','required')", id))
			elsewhere = append(elsewhere, name)
		}
		keys = append(keys, fmt.Sprintf(`('%s','org_a','prj_a1','%s','','%s','',FALSE,'','{"rule":{"type":"string"}}','%s','none',NULL,%s)`, id, name, class, mode, ts))
		names = append(names, name)
		if i%5 != 4 {
			set = append(set, name)
		}
	}
	execRaw(t, db, "INSERT INTO environments (id,org_id,project_id,name,note,created_at,display_order) VALUES ('env_list','org_a','prj_a1','list','',"+ts+",2)")
	execRaw(t, db, "INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,group_id,created_at) VALUES "+strings.Join(keys, ","))
	execRaw(t, db, "INSERT INTO key_presence_environments (org_id,project_id,key_id,environment_id,rule) VALUES "+strings.Join(presence, ","))
	for _, live := range []struct {
		env    domain.EnvID
		names  []string
		prefix string
	}{{envA1, set, "live-"}, {"env_list", elsewhere, "elsewhere-"}} {
		scope := scopeEnv(orgA, prjA1, live.env)
		versions := stageListDrafts(t, db, scope, live.names, live.prefix)
		if _, err := revisionSvc(t, db).PublishPlanned(t.Context(), service.LocalPrincipal(custodian), scope, service.PublishRequest{VersionIDs: versions}); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

func stageListDrafts(t *testing.T, db *store.DB, scope domain.Scope, names []string, prefix string) []string {
	t.Helper()
	values, versions := valueSvc(t, db), []string{}
	for _, name := range names {
		staged, err := values.Set(t.Context(), service.LocalPrincipal(custodian), scope, name, prefix+name, nil)
		if err != nil {
			t.Fatal(err)
		}
		versions = append(versions, staged.VersionID)
	}
	return versions
}

// TestListReadsSendAFixedNumberOfStatements pins the round trips of every list
// read that once sent one statement per row.
func TestListReadsSendAFixedNumberOfStatements(t *testing.T) {
	const few, many = 2, 12
	counter := &statementCounter{names: map[string]int{}}
	db := openObservedPostgres(t, counter)
	actor, project, env := service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), scopeEnv(orgA, prjA1, envA1)
	names := seedListKeys(t, db, many)

	// pages compares a page of few rows with a page of many.
	pages := func(t *testing.T, page func(limit int) (int, error)) {
		t.Helper()
		var counts []map[string]int
		for _, limit := range []int{few, many} {
			counts = append(counts, counter.during(t, func() error {
				rows, err := page(limit)
				if err == nil && rows != limit {
					err = fmt.Errorf("page of %d returned %d rows", limit, rows)
				}
				return err
			}))
		}
		assertFixedStatements(t, counts[0], counts[1])
	}
	t.Run("values page", func(t *testing.T) {
		pages(t, func(limit int) (int, error) {
			page, err := valueSvc(t, db).ListPage(t.Context(), actor, env, "", limit)
			return len(page), err
		})
	})
	t.Run("definitions page", func(t *testing.T) {
		pages(t, func(limit int) (int, error) {
			page, _, err := keySvc(t, db).ListPage(t.Context(), actor, project, "", limit)
			return len(page), err
		})
	})
	t.Run("pending drafts page", func(t *testing.T) {
		stageListDrafts(t, db, env, names, "draft-")
		pages(t, func(limit int) (int, error) {
			page, err := revisionSvc(t, db).PendingDraftsPage(t.Context(), actor, env, "", limit)
			return len(page), err
		})
	})

	// A listing adds one grant read for its affordances, and a fetch reads the
	// deprecated flags without the catalogue (CodSpeed regressions on main).
	t.Run("value listing affordances", func(t *testing.T) {
		got := counter.during(t, func() error {
			_, err := valueSvc(t, db).List(t.Context(), actor, env, false)
			return err
		})
		if got["ListGrantsForPrincipal"] != 0 || got["ListGrantsForPrincipalInOrg"] != 2 || got["ResolveEnvChain"] != 1 || got["ResolveProjectChain"] != 0 {
			t.Errorf("a listing re-read its chain or grants: %v", got)
		}
	})
	t.Run("delivery deprecation flags", func(t *testing.T) {
		got := counter.during(t, func() error {
			_, err := deliverySvc(t, db).FetchAs(t.Context(), actor, env, "", service.FetchOptions{})
			return err
		})
		if got["ListKeys"] != 0 || got["ListDeprecatedKeyIDs"] != 1 {
			t.Errorf("a fetch loaded the catalogue for the deprecated flag: %v", got)
		}
	})

	// The copy and clone writes grow with the keys, and so does GetPrincipalKind,
	// which every audit event they write sends. No other Get or List query may.
	reads := func(counts map[string]int) map[string]int {
		out := maps.Clone(counts)
		maps.DeleteFunc(out, func(name string, _ int) bool {
			return name == "GetPrincipalKind" || !strings.HasPrefix(name, "Get") && !strings.HasPrefix(name, "List")
		})
		return out
	}
	copyNames := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return slices.Index(names, name)%5 == 4
	})
	newEnv := func(t *testing.T, name string) string {
		t.Helper()
		created, err := cloneSvc(t, db).CreateConfirming(t.Context(), actor, project, name, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID
	}
	copySource := func(t *testing.T, label string) {
		t.Helper()
		var counts []map[string]int
		for _, selected := range [][]string{copyNames[:few], copyNames} {
			dest := newEnv(t, fmt.Sprintf("%s-%d", label, len(selected)))
			counts = append(counts, counter.during(t, func() error {
				out, err := valueSvc(t, db).Copy(t.Context(), actor, project, service.CopyRequest{
					SourceEnvironmentID: string(envA1), KeyNames: selected, DestinationEnvironmentIDs: []string{dest},
				})
				if err == nil && len(out.Copied) != len(selected) {
					err = fmt.Errorf("copied %d of %d keys", len(out.Copied), len(selected))
				}
				return err
			}))
		}
		assertFixedStatements(t, reads(counts[0]), reads(counts[1]))
	}
	t.Run("copy source", func(t *testing.T) { copySource(t, "copy") })
	t.Run("clone source", func(t *testing.T) {
		small := newEnv(t, "clone-small-source")
		if _, err := valueSvc(t, db).Copy(t.Context(), actor, project, service.CopyRequest{
			SourceEnvironmentID: string(envA1), KeyNames: copyNames[:few], DestinationEnvironmentIDs: []string{small},
		}); err != nil {
			t.Fatal(err)
		}
		var counts []map[string]int
		for _, source := range []string{small, string(envA1)} {
			counts = append(counts, counter.during(t, func() error {
				_, _, err := cloneSvc(t, db).CloneConfirming(t.Context(), actor, project, "clone-of-"+strings.ReplaceAll(source, "_", "-"), source, nil, nil)
				return err
			}))
		}
		assertFixedStatements(t, reads(counts[0]), reads(counts[1]))
	})
	t.Run("copy source with parameters", func(t *testing.T) {
		if err := cloneSvc(t, db).SetParameter(t.Context(), actor, env, "NUMBER", "[0-9]+", false); err != nil {
			t.Fatal(err)
		}
		copySource(t, "copy-parameters")
	})

	t.Run("definitions plan deleting keys", func(t *testing.T) {
		f := seedDefinitionsProject(t, db, "listplan", true)
		svc := definitionsService(t, db)
		var rows []string
		for i := range many {
			rows = append(rows, fmt.Sprintf(`('key_plan_%03d','org_a','%s','PLAN_KEY_%03d','','config','',FALSE,'','{"rule":{"type":"string"}}','none','none',NULL,%s)`, i, f.project, i, ts))
		}
		execRaw(t, db, "INSERT INTO keys (id,org_id,project_id,name,folder_path,classification,description,deprecated,deprecation_note,declaration,required_mode,forbidden_mode,group_id,created_at) VALUES "+strings.Join(rows, ","))
		full := parseDefinitions(t, exportDefinitions(t, svc, f))
		var counts []map[string]int
		for _, deleted := range []int{few, many} {
			bundle := full
			bundle.Keys = full.Keys[deleted:]
			raw := encodeDefinitions(t, bundle)
			counts = append(counts, counter.during(t, func() error {
				plan, err := svc.Plan(t.Context(), service.LocalPrincipal(alice), f.scope(), raw, nil)
				if err == nil && len(plan.Diff.KeyDeletions) != deleted {
					err = fmt.Errorf("plan deletes %d keys, want %d", len(plan.Diff.KeyDeletions), deleted)
				}
				return err
			}))
		}
		assertFixedStatements(t, counts[0], counts[1])
	})

	t.Run("adapters", func(t *testing.T) {
		seedAdapterUpdateTarget(t, db)
		adapters := &service.Adapters{DB: db, Keyring: probeKeyring(t, db)}
		inspect := service.LocalPrincipal(alice)
		list := func() error {
			_, err := adapters.List(t.Context(), inspect, project)
			return err
		}
		get := func() error {
			_, err := adapters.Get(t.Context(), inspect, project, "adp_dialect")
			return err
		}
		fewList, fewGet := counter.during(t, list), counter.during(t, get)
		seedListAdapterTargets(t, db, few, many)
		assertFixedStatements(t, fewList, counter.during(t, list))
		assertFixedStatements(t, fewGet, counter.during(t, get))
	})

	t.Run("pki profiles", func(t *testing.T) {
		pki := &service.PKI{DB: db, Keyring: probeKeyring(t, db)}
		var counts []map[string]int
		for _, total := range []int{few, many} {
			seedListProfiles(t, db, total)
			counts = append(counts, counter.during(t, func() error {
				profiles, err := pki.ListProfiles(t.Context(), service.LocalPrincipal(root))
				if err == nil && len(profiles) != total {
					err = fmt.Errorf("listed %d profiles, want %d", len(profiles), total)
				}
				return err
			}))
		}
		assertFixedStatements(t, counts[0], counts[1])
	})
}

// listTargetKey is the second key of the nth seeded target.
func listTargetKey(n int) int { return 1 + n%10 }

// seedListAdapterTargets gives adp_dialect extra targets and adds adapters with
// extra targets each. Every target selects LIST_KEY_000 and one key of its own
// number, holds one conflict and has one finding in its current generation and one
// in an older generation.
func seedListAdapterTargets(t *testing.T, db *store.DB, adapters, targets int) {
	t.Helper()
	n := 0
	for a := range adapters + 1 {
		adapterID := "adp_dialect"
		if a > 0 {
			adapterID = fmt.Sprintf("adp_list_%d", a)
			execRaw(t, db, fmt.Sprintf(`INSERT INTO adapters (id,org_id,project_id,provider,origin,authority_principal_id,state,created_at) VALUES ('%s','org_a','prj_a1','forgejo','https://git%d.example','usr_alice','active',%s)`, adapterID, a, ts))
		}
		for range targets {
			n++
			target := fmt.Sprintf("tgt_list_%03d", n)
			for _, statement := range []string{
				`INSERT INTO adapter_targets (id,org_id,project_id,environment_id,adapter_id,destination_kind,destination_owner,destination_name,destination_id,name_prefix,generation,state,sync_status,created_at) VALUES ('%[1]s','org_a','prj_a1','env_a1','%[2]s','repository','hikyo','%[1]s',%[3]d,'',2,'active','never',%[4]s)`,
				`INSERT INTO adapter_target_keys (org_id,project_id,environment_id,target_id,adapter_id,key_id) VALUES ('org_a','prj_a1','env_a1','%[1]s','%[2]s','%[5]s'),('org_a','prj_a1','env_a1','%[1]s','%[2]s','key_list_000')`,
				`INSERT INTO adapter_conflicts(id,artifact_id,org_id,project_id,environment_id,target_id,destination_id,repository_id,target_generation,surface,effective_name,created_at) VALUES ('acn_%[1]s','art_%[1]s','org_a','prj_a1','env_a1','%[1]s',%[3]d,0,2,'secret','C_%[1]s',%[4]s)`,
				`INSERT INTO adapter_outbox(id,org_id,project_id,environment_id,target_id,kind,authority_principal_id,generation,dedup_key,next_attempt_at,state,created_at) VALUES ('job1_%[1]s','org_a','prj_a1','env_a1','%[1]s','converge','usr_alice',1,'job1_%[1]s',%[4]s,'succeeded',%[4]s),('job2_%[1]s','org_a','prj_a1','env_a1','%[1]s','converge','usr_alice',2,'job2_%[1]s',%[4]s,'succeeded',%[4]s)`,
				`INSERT INTO adapter_effects(id,org_id,project_id,environment_id,target_id,job_id,surface,effective_name,disposition,intent_audit_id,outcome,created_at,finished_at,finding) VALUES ('eff1_%[1]s','org_a','prj_a1','env_a1','%[1]s','job1_%[1]s','secret','OLD_%[1]s','create','eff1_%[1]s','failure',%[4]s,%[4]s,'owned_missing'),('eff2_%[1]s','org_a','prj_a1','env_a1','%[1]s','job2_%[1]s','secret','F_%[1]s','create','eff2_%[1]s','failure',%[4]s,%[4]s,'owned_missing')`,
			} {
				execRaw(t, db, fmt.Sprintf(statement, target, adapterID, 1000+n, ts, fmt.Sprintf("key_list_%03d", listTargetKey(n))))
			}
		}
	}
	seedOrigins(t, db)
}

// seedListProfiles tops the certificate profiles up to total, each bound to one
// project and one environment.
func seedListProfiles(t *testing.T, db *store.DB, total int) {
	t.Helper()
	for i := range total {
		id := fmt.Sprintf("pkp_list_%03d", i)
		if queryInt(t, db, "SELECT COUNT(*) FROM pki_profiles WHERE id='"+id+"'") > 0 {
			continue
		}
		execRaw(t, db, fmt.Sprintf(`INSERT INTO pki_profiles (id,name,policy,created_by,created_at,updated_at) VALUES ('%[1]s','%[1]s','{}','usr_root',%[2]s,%[2]s)`, id, ts))
		execRaw(t, db, fmt.Sprintf(`INSERT INTO pki_profile_bindings (id,profile_id,org_id,project_id,environment_id,created_by,created_at) VALUES ('pkb1_%[1]s','%[1]s','org_a','prj_a1','env_a1','usr_root',%[2]s),('pkb2_%[1]s','%[1]s','org_a','prj_a1',NULL,'usr_root',%[2]s)`, id, ts))
	}
}

// TestBatchedListReadsMatchTheirPerRowReads compares every batched list with the
// read it must agree with, on both engines: the unpaged list for the MCP pages,
// and the single-object read for adapters and certificate profiles.
func TestBatchedListReadsMatchTheirPerRowReads(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		actor, project, env := service.LocalPrincipal(custodian), scopeProject(orgA, prjA1), scopeEnv(orgA, prjA1, envA1)
		names := seedListKeys(t, db, 12)
		stageListDrafts(t, db, env, names, "draft-")

		values := valueSvc(t, db)
		cells, err := values.List(t.Context(), actor, env, false)
		if err != nil {
			t.Fatal(err)
		}
		set, secrets := 0, 0
		for _, cell := range cells {
			if cell.Set {
				set++
			}
			if cell.Classification == "secret" {
				secrets++
				if cell.Value != "" || cell.Revealed {
					t.Fatalf("secret cell carried material: %+v", cell)
				}
			}
		}
		if set == 0 || set == len(cells) || secrets == 0 {
			t.Fatalf("fixture must mix set, absent and secret cells: %+v", cells)
		}
		if paged := pageAllString(t, 5, func(after string, limit int) ([]service.ValueCell, error) {
			return values.ListPage(t.Context(), actor, env, after, limit)
		}, func(c service.ValueCell) string { return c.Name }); !reflectx.Equal(paged, withoutAffordances(cells)) {
			t.Errorf("values: paged %+v, unpaged %+v", paged, withoutAffordances(cells))
		}

		keys := keySvc(t, db)
		declared, _, err := keys.List(t.Context(), actor, project)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(declared, func(k service.Key) bool { return len(k.Presence.Required.Environments) == 2 }) {
			t.Fatalf("fixture must hold explicit presence rules: %+v", declared)
		}
		// Only the unpaged list resolves personal_required_in.
		for i := range declared {
			declared[i].PersonalRequired = schema.Presence{}
		}
		if paged := pageAllString(t, 5, func(after string, limit int) ([]service.Key, error) {
			page, _, err := keys.ListPage(t.Context(), actor, project, after, limit)
			return page, err
		}, func(k service.Key) string { return k.Name }); !reflectx.Equal(paged, declared) {
			t.Errorf("definitions: paged %+v, unpaged %+v", paged, declared)
		}

		revisions := revisionSvc(t, db)
		drafts, err := revisions.PendingDrafts(t.Context(), actor, env)
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(drafts, func(a, b service.PendingDraft) int { return strings.Compare(a.KeyID, b.KeyID) })
		if paged := pageAllString(t, 5, func(after string, limit int) ([]service.PendingDraft, error) {
			return revisions.PendingDraftsPage(t.Context(), actor, env, after, limit)
		}, func(d service.PendingDraft) string { return d.KeyID }); len(paged) < len(names) || !reflectx.Equal(paged, drafts) {
			t.Errorf("pending: paged %+v, unpaged %+v", paged, drafts)
		}

		definitionsSvc := definitionsService(t, db)
		raw, err := definitionsSvc.Export(t.Context(), actor, project, false)
		if err != nil {
			t.Fatal(err)
		}
		bundle := parseDefinitions(t, raw)
		bundle.Keys = slices.DeleteFunc(slices.Clone(bundle.Keys), func(k definitions.Key) bool { return strings.HasPrefix(k.Name, "LIST_KEY_") })
		plan, err := definitionsSvc.Plan(t.Context(), actor, project, encodeDefinitions(t, bundle), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Diff.KeyDeletions) != len(names) {
			t.Fatalf("plan deletes %d keys, want %d", len(plan.Diff.KeyDeletions), len(names))
		}
		for _, deletion := range plan.Diff.KeyDeletions {
			i, want := slices.Index(names, deletion.Name), []string{}
			if i%5 != 4 {
				want = append(want, "dev")
			}
			if i%3 == 0 {
				want = append(want, "list")
			}
			if !slices.Equal(deletion.LiveIn, want) {
				t.Errorf("deleting %s: live in %v, want %v", deletion.Name, deletion.LiveIn, want)
			}
		}

		seedAdapterUpdateTarget(t, db)
		seedListAdapterTargets(t, db, 2, 3)
		adapters, inspect := &service.Adapters{DB: db, Keyring: probeKeyring(t, db)}, service.LocalPrincipal(alice)
		listed, err := adapters.List(t.Context(), inspect, project)
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) != 3 {
			t.Fatalf("listed %d adapters, want 3", len(listed))
		}
		for _, view := range listed {
			single, err := adapters.Get(t.Context(), inspect, project, view.Adapter.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflectx.Equal(single, view) {
				t.Errorf("adapter %s: listed %+v, single %+v", view.Adapter.ID, view, single)
			}
			if len(view.Targets) < 3 || len(view.TargetConflicts) != len(view.Targets) {
				t.Fatalf("adapter %s holds %d targets and %d conflict entries", view.Adapter.ID, len(view.Targets), len(view.TargetConflicts))
			}
			for _, target := range view.Targets {
				inspected, err := adapters.InspectTarget(t.Context(), inspect, project, target.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflectx.Equal(inspected.Target, target) || !reflectx.Equal(inspected.Conflicts, view.TargetConflicts[target.ID]) {
					t.Errorf("target %s: listed %+v %+v, single %+v %+v", target.ID, target, view.TargetConflicts[target.ID], inspected.Target, inspected.Conflicts)
				}
				if !strings.HasPrefix(target.ID, "tgt_list_") {
					continue
				}
				var n int
				if _, err := fmt.Sscanf(target.ID, "tgt_list_%d", &n); err != nil {
					t.Fatal(err)
				}
				if own := fmt.Sprintf("LIST_KEY_%03d", listTargetKey(n)); len(target.Keys) != 2 || target.Keys[0].Name != "LIST_KEY_000" || target.Keys[1].Name != own {
					t.Errorf("target %s keys = %+v, want LIST_KEY_000 and %s", target.ID, target.Keys, own)
				}
				if len(target.Findings) != 1 || target.Findings[0].EffectiveName != "F_"+target.ID {
					t.Errorf("target %s findings = %+v, want only its current generation", target.ID, target.Findings)
				}
				if conflicts := view.TargetConflicts[target.ID]; len(conflicts) != 1 || conflicts[0].ID != "art_"+target.ID {
					t.Errorf("target %s conflicts = %+v", target.ID, conflicts)
				}
			}
		}

		seedListProfiles(t, db, 3)
		pki := &service.PKI{DB: db, Keyring: probeKeyring(t, db)}
		profiles, err := pki.ListProfiles(t.Context(), service.LocalPrincipal(root))
		if err != nil {
			t.Fatal(err)
		}
		if len(profiles) != 3 {
			t.Fatalf("listed %d profiles, want 3", len(profiles))
		}
		for _, profile := range profiles {
			single, err := pki.ShowProfile(t.Context(), service.LocalPrincipal(root), profile.Name)
			if err != nil {
				t.Fatal(err)
			}
			if len(profile.Bindings) != 2 || !reflectx.Equal(single, profile) {
				t.Errorf("profile %s: listed %+v, single %+v", profile.Name, profile, single)
			}
		}
	})
}

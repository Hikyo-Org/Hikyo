package main

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	pullQuery    = regexp.MustCompile(`pullRequest\(number:(\d+)\)\{number`)
	refQuery     = regexp.MustCompile(` ref\(qualifiedName:"refs/heads/([^"]+)"\)\{name`)
	pullsQuery   = regexp.MustCompile(`pullRequests\(states:OPEN[^)]*?(?:,after:"page(\d+)")?\)`)
	vouchQuery   = regexp.MustCompile(`\{ref\(qualifiedName:"refs/heads/([^"]+)"\)\{target\{\.\.\.on Commit\{file\(path:"\.github/VOUCHED\.td"\)`)
	historyQuery = regexp.MustCompile(`pullRequest\(number:(\d+)\)\{timelineItems\(last:100,itemTypes:\[LABELED_EVENT,UNLABELED_EVENT\](?:,before:"page(\d+)")?\)`)
)

func isBlobQuery(path string) bool {
	return strings.HasPrefix(path, "graphql:") && strings.Contains(path, "f0:object(oid:")
}

// part is the REST response a GraphQL query stands for. Like a contents path in a blob query,
// it is counted in fileReads and seen by the read hook, so fixtures stay in REST form.
func (f *fakeAPI) part(path string, out any) error {
	if f.fileReads == nil {
		f.fileReads = map[string]int{}
	}
	f.fileReads[path]++
	if f.readHook != nil {
		f.readHook(path, f.fileReads[path])
	}
	stored := f.responses[path]
	if stored == nil {
		return fmt.Errorf("unexpected API read %s", path)
	}
	if err, ok := stored.(error); ok {
		return err
	}
	raw, err := json.Marshal(stored, stableJSON)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out, json.MatchCaseInsensitiveNames(true))
}

// identityResponse answers a PR, open-PR list, vouch or label-history query from the REST
// responses the fixtures install. It reports false for any other query.
func (f *fakeAPI) identityResponse(query string) (any, bool, error) {
	repo := blobRepository.FindStringSubmatch(query)
	if repo == nil {
		return nil, false, nil
	}
	endpoint := func(path string) string { return "repos/" + repo[1] + "/" + repo[2] + "/" + path }
	fields := map[string]any{}
	if m := pullQuery.FindStringSubmatch(query); m != nil {
		var p pull
		if err := f.part(endpoint("pulls/"+m[1]), &p); err != nil {
			return nil, true, err
		}
		fields["pullRequest"] = graphQLPullFixture(p)
		if m := refQuery.FindStringSubmatch(query); m != nil {
			ref, err := f.refFixture(endpoint("git/ref/heads/"+m[1]), m[1])
			if err != nil {
				return nil, true, err
			}
			fields["ref"] = ref
		}
	}
	if m := pullsQuery.FindStringSubmatch(query); m != nil {
		page := max(1, atoi(m[1]))
		var pulls []pull
		if err := f.part(endpoint(fmt.Sprintf("pulls?state=open&per_page=100&page=%d", page)), &pulls); err != nil {
			return nil, true, err
		}
		var nodes []any
		if pulls != nil {
			nodes = []any{}
		}
		for _, p := range pulls {
			node := graphQLPullFixture(p)
			delete(node, "mergeable") // the list query does not ask for these
			delete(node, "potentialMergeCommit")
			nodes = append(nodes, node)
		}
		fields["pullRequests"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": len(pulls) == 100, "endCursor": fmt.Sprintf("page%d", page+1)}, "nodes": nodes}
	}
	if m := vouchQuery.FindStringSubmatch(query); m != nil {
		var file struct{ Type, Path, Encoding, Content string }
		if err := f.part(endpoint("contents/.github/VOUCHED.td?ref="+m[1]), &file); err != nil {
			return nil, true, err
		}
		data, err := base64.StdEncoding.DecodeString(file.Content)
		entry := map[string]any{"mode": 0o40000, "object": map[string]any{"__typename": "Tree"}}
		if err == nil && file.Type == "file" && file.Path == vouchFile && file.Encoding == "base64" {
			entry = map[string]any{"mode": 0o100644, "object": map[string]any{"__typename": "Blob", "oid": gitBlobOID(data), "text": string(data)}}
		}
		fields["ref"] = map[string]any{"target": map[string]any{"file": entry}}
	}
	if m := historyQuery.FindStringSubmatch(query); m != nil {
		history, err := f.historyFixture(endpoint("issues/"+m[1]+"/events?per_page=100&page="), atoi(m[2]))
		if err != nil {
			return nil, true, err
		}
		fields["pullRequest"] = map[string]any{"timelineItems": history}
	}
	if strings.Contains(query, "collaborators(first:100)") {
		fields["collaborators"] = map[string]any{"edges": f.collaboratorsFixture(endpoint("collaborators/"))}
	}
	if len(fields) == 0 {
		return nil, false, nil
	}
	return map[string]any{"data": map[string]any{"repository": fields}}, true, nil
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func graphQLPullFixture(p pull) map[string]any {
	repo := func(r repository) any {
		if r == (repository{}) {
			return nil
		}
		return map[string]any{"databaseId": r.ID, "nameWithOwner": r.FullName, "defaultBranchRef": map[string]any{"name": r.DefaultBranch}}
	}
	login, bot := strings.CutSuffix(p.User.Login, "[bot]")
	kind := "User"
	if bot {
		kind = "Bot"
	}
	labels := []any{}
	for _, l := range p.Labels {
		labels = append(labels, map[string]any{"name": l.Name})
	}
	out := map[string]any{
		"number": p.Number, "state": strings.ToUpper(p.State), "headRefName": p.Head.Ref, "headRefOid": p.Head.SHA, "headRepository": repo(p.Head.Repo),
		"baseRefName": p.Base.Ref, "baseRefOid": p.Base.SHA, "baseRepository": repo(p.Base.Repo),
		"author": map[string]any{"__typename": kind, "login": login, "databaseId": p.User.ID},
		"labels": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": labels},
		"stack":  nil, "mergeable": "UNKNOWN", "potentialMergeCommit": nil, // GitHub names no merge commit while it is unknown
	}
	if p.StackInvalid || p.Stack.Base.Ref != "" {
		out["stack"] = map[string]any{"baseRefName": p.Stack.Base.Ref}
	}
	if p.Mergeable != nil {
		out["mergeable"] = map[bool]string{true: "MERGEABLE", false: "CONFLICTING"}[*p.Mergeable]
	}
	if p.MergeCommitSHA != "" && p.Mergeable != nil {
		out["potentialMergeCommit"] = map[string]any{"oid": p.MergeCommitSHA}
	}
	return out
}

// refFixture answers null for a branch without a response, as GraphQL does for a missing ref.
func (f *fakeAPI) refFixture(path, branch string) (any, error) {
	var ref struct {
		Ref    string
		Object struct{ Type, SHA string }
	}
	if err := f.part(path, &ref); err != nil {
		if f.responses[path] == nil {
			return nil, nil
		}
		return nil, err
	}
	kind := ref.Object.Type
	if kind == "commit" {
		kind = "Commit"
	}
	name, ok := strings.CutPrefix(ref.Ref, "refs/heads/")
	if !ok {
		name = branch + " is not a branch"
	}
	return map[string]any{"name": name, "prefix": "refs/heads/", "target": map[string]any{"__typename": kind, "oid": ref.Object.SHA}}, nil
}

// historyFixture turns the oldest-first REST event pages into the newest-first page chain.
func (f *fakeAPI) historyFixture(pages string, before int) (any, error) {
	last := before
	if last == 0 {
		for last = 1; f.responses[pages+strconv.Itoa(last+1)] != nil; last++ {
		}
	}
	var events []struct {
		Event string
		Label *struct{ Name string }
		Actor *struct {
			ID    int64
			Login string
		}
	}
	if err := f.part(pages+strconv.Itoa(last), &events); err != nil {
		return nil, err
	}
	nodes := []any{}
	for _, e := range events {
		kind := map[string]string{"labeled": "LabeledEvent", "unlabeled": "UnlabeledEvent"}[e.Event]
		if kind == "" {
			continue // the itemTypes filter
		}
		node := map[string]any{"__typename": kind, "label": e.Label}
		if e.Label != nil {
			node["label"] = map[string]any{"name": e.Label.Name}
		}
		if e.Actor != nil {
			login, bot := strings.CutSuffix(e.Actor.Login, "[bot]")
			node["actor"] = map[string]any{"__typename": map[bool]string{true: "Bot", false: "User"}[bot], "login": login, "databaseId": e.Actor.ID}
		}
		nodes = append(nodes, node)
	}
	return map[string]any{"pageInfo": map[string]any{"hasPreviousPage": last > 1, "startCursor": fmt.Sprintf("page%d", last-1)}, "nodes": nodes}, nil
}

func (f *fakeAPI) collaboratorsFixture(prefix string) []any {
	edges := []any{}
	for path, stored := range f.responses {
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		raw, err := json.Marshal(stored, stableJSON)
		var c struct {
			Permission string
			User       struct{ ID int64 }
		}
		if _, failed := stored.(error); failed || err != nil || json.Unmarshal(raw, &c, json.MatchCaseInsensitiveNames(true)) != nil {
			continue
		}
		edges = append(edges, map[string]any{"permission": strings.ToUpper(c.Permission), "node": map[string]any{"databaseId": c.User.ID}})
	}
	return edges
}

func jsonObject(v any) (map[string]any, error) {
	raw, err := json.Marshal(v, stableJSON)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	return object, json.Unmarshal(raw, &object)
}

// set replaces the value at a dotted path of a decoded answer; a number selects a list entry.
func set(t *testing.T, answer map[string]any, path string, value any) {
	t.Helper()
	keys := strings.Split(path, ".")
	var at any = answer
	for i, key := range keys {
		last := i == len(keys)-1
		switch node := at.(type) {
		case map[string]any:
			if last {
				node[key] = value
			}
			at = node[key]
		case []any:
			if last {
				node[atoi(key)] = value
			}
			at = node[atoi(key)]
		default:
			t.Fatalf("no %q in the answer to edit at %s", key, path)
		}
	}
}

// Every damaged or partial answer must stop a pass that otherwise succeeds, at admission and
// at the merge-group proof, and the read itself must report it: as an error, or as no vouch
// where the answer is whole and says so.
func TestDamagedIdentityAnswersNeverAdmit(t *testing.T) {
	const pr, list, vouch = "data.repository.pullRequest", "data.repository.pullRequests", "data.repository.ref.target.file"
	history := pr + ".timelineItems"
	type edits map[string]any
	notVouched := []string{"removed label", "deleted labeler", "labeler is a bot", "labeler can only triage", "labeler role is unknown"}
	unrelated := map[string]any{"__typename": "LabeledEvent", "label": map[string]any{"name": "bug"}}
	for _, kind := range []struct {
		name   string
		query  *regexp.Regexp
		read   func(*queueFixture) (bool, error)
		damage map[string]edits
	}{
		{"PR", pullQuery, func(f *queueFixture) (bool, error) {
			_, err := f.c.readPR(context.Background(), 7)
			return err == nil, err
		}, map[string]edits{
			"missing PR":              {pr: nil},
			"another PR":              {pr + ".number": 8},
			"unknown state":           {pr + ".state": "DRAFT"},
			"no labels":               {pr + ".labels": nil},
			"no label page info":      {pr + ".labels.pageInfo.hasNextPage": nil},
			"more labels than read":   {pr + ".labels.pageInfo.hasNextPage": true},
			"deleted head repository": {pr + ".headRepository": nil},
			"malformed head":          {pr + ".headRefOid": "main"},
			"another base repository": {pr + ".baseRepository.databaseId": 11},
			"another base name":       {pr + ".baseRepository.nameWithOwner": "Hikyo-Org/other"},
			"missing live base":       {"data.repository.ref": nil},
			"another live base":       {"data.repository.ref.name": "dev"},
			"live base is a tag":      {"data.repository.ref.prefix": "refs/tags/"},
			"live base is no commit":  {"data.repository.ref.target.__typename": "Tag"},
			"malformed live base":     {"data.repository.ref.target.oid": ""},
		}},
		{"list", pullsQuery, func(f *queueFixture) (bool, error) {
			_, err := f.c.openPRs(context.Background())
			return err == nil, err
		}, map[string]edits{
			"missing list":           {list: nil},
			"missing entries":        {list + ".nodes": nil},
			"null entry":             {list + ".nodes.0": nil},
			"no page info":           {list + ".pageInfo.hasNextPage": nil},
			"another page, no name":  {list + ".pageInfo.hasNextPage": true, list + ".pageInfo.endCursor": ""},
			"closed entry":           {list + ".nodes.0.state": "MERGED"},
			"entry without labels":   {list + ".nodes.0.labels": nil},
			"entry of another base":  {list + ".nodes.0.baseRepository.databaseId": 11},
			"entry without a number": {list + ".nodes.0.number": 0},
		}},
		{"vouch", vouchQuery, func(f *queueFixture) (bool, error) { return f.c.currentVouch(context.Background(), f.pr) }, map[string]edits{
			"missing branch":            {"data.repository.ref": nil},
			"missing file":              {vouch: nil},
			"no object":                 {vouch + ".object": nil},
			"symlink":                   {vouch + ".mode": 0o120000},
			"tree":                      {vouch + ".object.__typename": "Tree"},
			"no text":                   {vouch + ".object.text": nil},
			"text that is not the blob": {vouch + ".object.text": "github:valentinhl\n"},
			"missing PR":                {pr: nil},
			"missing history":           {history: nil},
			"missing events":            {history + ".nodes": nil},
			"no page info":              {history + ".pageInfo.hasPreviousPage": nil},
			"unknown event":             {history + ".nodes.0.__typename": "ClosedEvent"},
			"event without a label":     {history + ".nodes.0.label": nil},
			"removed label":             {history + ".nodes.0.__typename": "UnlabeledEvent"},
			"deleted labeler":           {history + ".nodes.0.actor": nil},
			"labeler is a bot":          {history + ".nodes.0.actor.__typename": "Bot"},
			"labeler without an ID":     {history + ".nodes.0.actor.databaseId": 0},
			"older events, no cursor":   {history + ".nodes.0": unrelated, history + ".pageInfo.hasPreviousPage": true, history + ".pageInfo.startCursor": ""},
			"labeler can only triage":   {"data.repository.collaborators.edges": []any{map[string]any{"permission": "TRIAGE", "node": map[string]any{"databaseId": 99}}}},
			"labeler role is unknown":   {"data.repository.collaborators.edges": []any{map[string]any{"permission": nil, "node": map[string]any{"databaseId": 99}}}},
		}},
	} {
		kind.damage["data beside an error"] = edits{"errors": []any{map[string]any{"type": "FORBIDDEN", "message": "partial"}}}
		kind.damage["missing repository"] = edits{"data.repository": nil}
		kind.damage["missing data"] = edits{"data": nil}
		kind.damage["nothing"] = nil
		for name, damage := range kind.damage {
			var ok bool
			read := func(f *queueFixture) (err error) {
				if err = f.c.initRepository(context.Background()); err == nil {
					ok, err = kind.read(f)
				}
				return err
			}
			for route, pass := range map[string]func(*queueFixture) error{"read": read, "admission": (*queueFixture).admit, "group": (*queueFixture).group} {
				if route == "group" && kind.name == "list" {
					continue // a group is proved from its queue entries
				}
				t.Run(kind.name+"/"+name+"/"+route, func(t *testing.T) {
					f := newQueueFixture(t)
					f.vouchByLabel()
					f.groupRefresh()
					edited := 0
					f.api.editIdentity = func(query string, answer map[string]any) {
						if kind.query.MatchString(query) {
							edited++
							for path, value := range damage {
								set(t, answer, path, value)
							}
						}
					}
					err := pass(f)
					if edited == 0 {
						t.Fatal("the pass never sent this query")
					}
					if route == "read" {
						if whole := damage == nil || slices.Contains(notVouched, name); ok != (damage == nil) || (err == nil) != whole {
							t.Fatalf("the read answered %v, %v", ok, err)
						}
						if strings.HasPrefix(name, "missing repository") && !strings.Contains(err.Error(), "without the repository") {
							t.Fatalf("a missing repository must be named: %v", err)
						}
						return
					}
					if damage == nil {
						if err != nil || f.lastConclusion() != "success" {
							t.Fatalf("the undamaged pass must succeed: %v, %q", err, f.lastConclusion())
						}
						return
					}
					f.assertNoSuccess(t)
				})
			}
		}
	}
}

func (f *queueFixture) lastConclusion() string {
	if len(f.api.writes) == 0 {
		return ""
	}
	conclusion, _ := f.api.writes[len(f.api.writes)-1]["conclusion"].(string)
	return conclusion
}

func TestGraphQLPullHasTheRESTValues(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		edit map[string]any
		want func(*pull)
	}{
		"open":        {nil, func(*pull) {}},
		"merged":      {map[string]any{"state": "MERGED"}, func(p *pull) { p.State = "closed" }},
		"conflicting": {map[string]any{"mergeable": "CONFLICTING", "potentialMergeCommit": nil}, func(p *pull) { p.Mergeable, p.MergeCommitSHA = &no, "" }},
		"unknown":     {map[string]any{"mergeable": "UNKNOWN", "potentialMergeCommit": nil}, func(p *pull) { p.Mergeable, p.MergeCommitSHA = nil, "" }},
		"bot":         {map[string]any{"author.__typename": "Bot", "author.login": "dependabot"}, func(p *pull) { p.User.Login = "dependabot[bot]" }},
		"ghost":       {map[string]any{"author": nil}, func(p *pull) { p.User.ID, p.User.Login = 10137, "ghost" }},
		"stacked":     {map[string]any{"stack": map[string]any{"baseRefName": "dev"}}, func(p *pull) { p.Stack.Base.Ref = "dev" }},
		"bad stack":   {map[string]any{"stack": map[string]any{}}, func(p *pull) { p.StackInvalid = true }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if err := f.c.initRepository(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := f.pr
			want.Mergeable = &yes
			tc.want(&want)
			f.api.editIdentity = func(_ string, answer map[string]any) {
				for path, value := range tc.edit {
					set(t, answer, "data.repository.pullRequest."+path, value)
				}
			}
			got, err := f.c.readPRMetadata(context.Background(), 7)
			if err != nil {
				t.Fatal(err)
			}
			g, _ := jsonObject(got)
			w, _ := jsonObject(want)
			if fmt.Sprint(g) != fmt.Sprint(w) || got.StackInvalid != want.StackInvalid {
				t.Fatalf("got %v\nwant %v", g, w)
			}
		})
	}
}

// A labeler the collaborator page does not list is decided by the REST permission read.
func TestUnlistedLabelerFallsBackToTheRESTPermission(t *testing.T) {
	for name, tc := range map[string]struct {
		rest      any
		want, bad bool
	}{
		"writer":       {map[string]any{"permission": "write", "user": map[string]int{"id": 99}}, true, false},
		"reader":       {map[string]any{"permission": "read", "user": map[string]int{"id": 99}}, false, false},
		"another user": {map[string]any{"permission": "write", "user": map[string]int{"id": 98}}, false, true},
		"failed read":  {errors.New("unavailable"), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t)
			f.vouchByLabel()
			if err := f.c.initRepository(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.api.responses[f.c.endpoint("collaborators/maint/permission")] = tc.rest
			f.api.editIdentity = func(_ string, answer map[string]any) {
				set(t, answer, "data.repository.collaborators.edges", []any{map[string]any{"permission": "ADMIN", "node": map[string]any{"databaseId": 1}}})
			}
			got, err := f.c.currentVouch(context.Background(), f.pr)
			if got != tc.want || (err != nil) != tc.bad {
				t.Fatalf("got %v, %v", got, err)
			}
			if f.api.reads[f.c.endpoint("collaborators/maint/permission")] != 1 {
				t.Fatal("the REST permission was not read once")
			}
		})
	}
}

// Paging stops with an error when GitHub repeats a cursor or a history has more pages than the gate reads.
func TestIdentityPagingIsBounded(t *testing.T) {
	setup := func(t *testing.T) *queueFixture {
		f := newQueueFixture(t)
		f.vouchByLabel()
		if err := f.c.initRepository(context.Background()); err != nil {
			t.Fatal(err)
		}
		return f
	}
	t.Run("open PR cursor", func(t *testing.T) {
		f, pages := setup(t), 0
		f.api.editIdentity = func(_ string, answer map[string]any) {
			pages++
			set(t, answer, "data.repository.pullRequests.nodes.0.number", pages)
			set(t, answer, "data.repository.pullRequests.pageInfo", map[string]any{"hasNextPage": true, "endCursor": "page1"})
		}
		if _, err := f.c.openPRs(context.Background()); err == nil || pages != 2 {
			t.Fatalf("a repeated cursor must stop the list: %v after %d pages", err, pages)
		}
	})
	for name, tc := range map[string]struct {
		cursor func(page int) string
		pages  int
	}{
		"label cursor":  {func(int) string { return "page1" }, 2},
		"label history": {func(page int) string { return fmt.Sprintf("page%d", 100+page) }, vouchEventPages},
	} {
		t.Run(name, func(t *testing.T) {
			f, pages := setup(t), 0
			for page := 101; page <= 100+vouchEventPages; page++ {
				f.api.responses[f.c.endpoint(fmt.Sprintf("issues/7/events?per_page=100&page=%d", page))] = []any{}
			}
			f.api.editIdentity = func(_ string, answer map[string]any) {
				pages++
				set(t, answer, "data.repository.pullRequest.timelineItems", map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasPreviousPage": true, "startCursor": tc.cursor(pages)}})
			}
			if got, err := f.c.currentVouch(context.Background(), f.pr); got || err == nil || pages != tc.pages {
				t.Fatalf("the history must stop with an error: %v, %v after %d pages, want %d", got, err, pages, tc.pages)
			}
		})
	}
}

// The permission that counts is the one in the answer that holds the deciding event, the latest read.
func TestLabelerPermissionComesFromTheDecidingPage(t *testing.T) {
	for name, tc := range map[string]struct {
		first, second string
		want          bool
	}{"lost write access": {"WRITE", "READ", false}, "gained write access": {"READ", "WRITE", true}} {
		t.Run(name, func(t *testing.T) {
			f, pages := newQueueFixture(t), 0
			f.vouchByLabel()
			if err := f.c.initRepository(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.api.responses[f.c.endpoint("issues/7/events?per_page=100&page=2")] = []any{}
			f.api.editIdentity = func(_ string, answer map[string]any) {
				pages++
				permission := map[int]string{1: tc.first, 2: tc.second}[pages]
				set(t, answer, "data.repository.collaborators.edges", []any{map[string]any{"permission": permission, "node": map[string]any{"databaseId": 99}}})
			}
			if got, err := f.c.currentVouch(context.Background(), f.pr); err != nil || got != tc.want || pages != 2 {
				t.Fatalf("got %v, %v after %d pages", got, err, pages)
			}
		})
	}
}

package main

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The PR, vouch and permission reads are GraphQL queries (#1598): one for a PR with the live
// base ref, one for a page of open PRs, and one for everything a vouch check needs.

func repositoryQuery(repoName, fields string) string {
	owner, name, _ := strings.Cut(repoName, "/")
	return fmt.Sprintf(`graphql:query{repository(owner:%q,name:%q){%s}}`, owner, name, fields)
}

// readRepository reads fields of this repository. An answer with errors, or without the
// repository, is refused whole: GitHub sends partial data beside errors.
func (c *controller) readRepository(ctx context.Context, fields string, out any) error {
	var response struct {
		Errors []jsontext.Value `json:"errors"`
		Data   struct {
			Repo jsontext.Value `json:"repository"`
		} `json:"data"`
	}
	if err := c.api.read(ctx, repositoryQuery(c.repoName, fields), &response); err != nil {
		return err
	}
	if len(response.Errors) != 0 {
		return graphQLDiagnostic(response.Errors)
	}
	if response.Data.Repo.Kind() != '{' {
		return errors.New("GitHub answered without the repository")
	}
	return decode(response.Data.Repo, out)
}

const pullFields = `number state headRefName headRefOid headRepository{databaseId nameWithOwner defaultBranchRef{name}} ` +
	`baseRefName baseRefOid baseRepository{databaseId nameWithOwner defaultBranchRef{name}} ` +
	`author{__typename login ...on User{databaseId} ...on Bot{databaseId}} labels(first:100){pageInfo{hasNextPage} nodes{name}} ` +
	`stack{baseRefName}`

type graphQLRepository struct {
	ID       int64  `json:"databaseId"`
	FullName string `json:"nameWithOwner"`
	Default  struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
}

func (r graphQLRepository) repository() repository {
	return repository{ID: r.ID, FullName: r.FullName, DefaultBranch: r.Default.Name}
}

type graphQLActor struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
	ID    int64  `json:"databaseId"`
}

type graphQLPull struct {
	Number   int               `json:"number"`
	State    string            `json:"state"`
	HeadRef  string            `json:"headRefName"`
	HeadSHA  string            `json:"headRefOid"`
	HeadRepo graphQLRepository `json:"headRepository"`
	BaseRef  string            `json:"baseRefName"`
	BaseSHA  string            `json:"baseRefOid"`
	BaseRepo graphQLRepository `json:"baseRepository"`
	Author   *graphQLActor     `json:"author"`
	Labels   *struct {
		Page struct {
			More *bool `json:"hasNextPage"`
		} `json:"pageInfo"`
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Stack *struct {
		BaseRef string `json:"baseRefName"`
	} `json:"stack"`
	Mergeable string `json:"mergeable"`
	Merge     struct {
		OID string `json:"oid"`
	} `json:"potentialMergeCommit"`
}

// pull gives a GraphQL PR the values REST gives the same PR. Only a single PR read asks for the
// mergeability and merge commit; a list entry leaves them empty.
func (g *graphQLPull) pull() (pull, error) {
	if g == nil || g.Labels == nil || g.Labels.Page.More == nil || *g.Labels.Page.More {
		return pull{}, errors.New("incomplete PR metadata")
	}
	p := pull{
		Number:         g.Number,
		Head:           reference{SHA: g.HeadSHA, Ref: g.HeadRef, Repo: g.HeadRepo.repository()},
		Base:           reference{SHA: g.BaseSHA, Ref: g.BaseRef, Repo: g.BaseRepo.repository()},
		MergeCommitSHA: g.Merge.OID,
		StackInvalid:   g.Stack != nil && g.Stack.BaseRef == "",
	}
	switch g.State {
	case "OPEN":
		p.State = "open"
	case "CLOSED", "MERGED":
		p.State = "closed"
	}
	if g.Mergeable == "MERGEABLE" || g.Mergeable == "CONFLICTING" {
		mergeable := g.Mergeable == "MERGEABLE"
		p.Mergeable = &mergeable
	}
	if g.Stack != nil {
		p.Stack.Base.Ref = g.Stack.BaseRef
	}
	switch {
	case g.Author == nil:
		// A deleted account, which REST reports as this user.
		p.User.ID, p.User.Login = 10137, "ghost"
	case g.Author.Type == "Bot":
		p.User.ID, p.User.Login = g.Author.ID, g.Author.Login+"[bot]"
	default:
		p.User.ID, p.User.Login = g.Author.ID, g.Author.Login
	}
	for _, l := range g.Labels.Nodes {
		p.Labels = append(p.Labels, struct {
			Name string `json:"name"`
		}{l.Name})
	}
	return p, nil
}

type graphQLRef struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
	Target struct {
		Type string `json:"__typename"`
		OID  string `json:"oid"`
	} `json:"target"`
}

// pullQueryFields reads one PR and, when branch is named, that branch's live tip in the same answer.
func pullQueryFields(number int, branch string) string {
	fields := fmt.Sprintf(`pullRequest(number:%d){%s mergeable potentialMergeCommit{oid}}`, number, pullFields)
	if branch != "" {
		fields += fmt.Sprintf(` ref(qualifiedName:%q){name prefix target{__typename oid}}`, "refs/heads/"+branch)
	}
	return fields
}

func (c *controller) readPull(ctx context.Context, number int, branch string) (pull, *graphQLRef, error) {
	if number <= 0 {
		return pull{}, nil, errors.New("invalid PR number")
	}
	var current struct {
		Pull *graphQLPull `json:"pullRequest"`
		Ref  *graphQLRef  `json:"ref"`
	}
	if err := c.readRepository(ctx, pullQueryFields(number, branch), &current); err != nil {
		return pull{}, nil, err
	}
	p, err := current.Pull.pull()
	if err != nil {
		return p, nil, err
	}
	if p.Number != number || !c.validPull(p) {
		return p, nil, errors.New("invalid current PR metadata")
	}
	return p, current.Ref, nil
}

func (c *controller) validPull(p pull) bool {
	return p.State != "" && validReference(p.Head) && validReference(p.Base) && p.Base.Repo.ID == c.repo.ID && strings.EqualFold(p.Base.Repo.FullName, c.repoName)
}

func (c *controller) readPRMetadata(ctx context.Context, number int) (pull, error) {
	p, _, err := c.readPull(ctx, number, "")
	return p, err
}

func (c *controller) readPR(ctx context.Context, number int) (pull, error) {
	p, ref, err := c.readPull(ctx, number, c.admissionBranch())
	if err != nil {
		return p, err
	}
	// A PR's base SHA may remain the branch divergence commit after main advances. Take the
	// live tip of the authenticated branch ref on every read, including final publication,
	// instead of treating that PR metadata as the live tip.
	if c.checkName == devCheckName && p.StackInvalid {
		return p, errors.New("malformed PR stack; dev admission refuses it")
	}
	if p.State == "open" && p.admission().Ref == c.admissionBranch() {
		if ref == nil || ref.Prefix != "refs/heads/" || ref.Name != c.admissionBranch() || ref.Target.Type != "Commit" || !shaPattern.MatchString(ref.Target.OID) {
			return p, errors.New("invalid live default-branch ref")
		}
		p.setLiveBase(ref.Target.OID)
	}
	return p, nil
}

// openPullsFields reads one page of open PRs, newest first, after a cursor argument.
func openPullsFields(after string) string {
	return fmt.Sprintf(`pullRequests(states:OPEN,first:100,orderBy:{field:CREATED_AT,direction:DESC}%s){pageInfo{hasNextPage endCursor} nodes{%s}}`, after, pullFields)
}

func (c *controller) openPRs(ctx context.Context) ([]pull, error) {
	pulls := []pull{}
	seen := make(map[int]bool)
	cursors := make(map[string]bool)
	for after := ""; ; {
		var part struct {
			Pulls *struct {
				Page struct {
					More *bool  `json:"hasNextPage"`
					End  string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []*graphQLPull `json:"nodes"`
			} `json:"pullRequests"`
		}
		if err := c.readRepository(ctx, openPullsFields(after), &part); err != nil {
			return nil, err
		}
		if part.Pulls == nil || part.Pulls.Nodes == nil || part.Pulls.Page.More == nil || len(part.Pulls.Nodes) > 100 || len(pulls)+len(part.Pulls.Nodes) > 2000 {
			return nil, errors.New("invalid open PR list")
		}
		for _, node := range part.Pulls.Nodes {
			p, err := node.pull()
			if err != nil {
				return nil, err
			}
			if p.Number <= 0 || seen[p.Number] || p.State != "open" || !c.validPull(p) {
				return nil, errors.New("invalid open PR metadata")
			}
			seen[p.Number] = true
			pulls = append(pulls, p)
		}
		if !*part.Pulls.Page.More {
			return pulls, nil
		}
		end := part.Pulls.Page.End
		if len(part.Pulls.Nodes) == 0 || end == "" || cursors[end] {
			return nil, errors.New("missing or repeated open PR cursor")
		}
		cursors[end] = true
		after = fmt.Sprintf(`,after:%q`, end)
	}
}

// vouchLabel is the label a maintainer adds to a PR to admit its unlisted author.
const vouchLabel = "vouched"

const vouchFile = ".github/VOUCHED.td"

// vouchEventPages bounds the label history read: 3000 label events on one PR.
const vouchEventPages = 30

// labelEvidence is one page of a PR's label events with the collaborators as of the same answer.
type labelEvidence struct {
	History struct {
		Items *struct {
			Page struct {
				More  *bool  `json:"hasPreviousPage"`
				Start string `json:"startCursor"`
			} `json:"pageInfo"`
			Nodes []struct {
				Type  string `json:"__typename"`
				Label struct {
					Name string `json:"name"`
				} `json:"label"`
				Actor *graphQLActor `json:"actor"`
			} `json:"nodes"`
		} `json:"timelineItems"`
	} `json:"pullRequest"`
	Collaborators struct {
		Edges []struct {
			Permission string `json:"permission"`
			User       struct {
				ID int64 `json:"databaseId"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"collaborators"`
}

// labelEvidenceFields reads a page of a PR's label events, oldest first, that ends at the newest
// event or just before a cursor. GitHub gives a label's current name, not the one it had then.
func labelEvidenceFields(number int, before string) string {
	return fmt.Sprintf(`pullRequest(number:%d){timelineItems(last:100,itemTypes:[LABELED_EVENT,UNLABELED_EVENT]%s){pageInfo{hasPreviousPage startCursor} nodes{__typename `+
		`...on LabeledEvent{label{name} actor{__typename login ...on User{databaseId}}} ...on UnlabeledEvent{label{name}}}}} collaborators(first:100){edges{permission node{databaseId}}}`, number, before)
}

// currentVouch reads the trust list and, for a PR that carries the vouch label, the label
// history and the collaborators' permissions in one answer.
func (c *controller) currentVouch(ctx context.Context, p pull) (bool, error) {
	login := p.User.Login
	if p.User.ID <= 0 || !authorPattern.MatchString(login) {
		return false, errors.New("invalid PR author identity")
	}
	if c.repo.DefaultBranch == "" {
		return false, errors.New("missing trusted default branch for current vouch policy")
	}
	labeled := false
	for _, l := range p.Labels {
		labeled = labeled || l.Name == vouchLabel
	}
	fields := fmt.Sprintf(`ref(qualifiedName:%q){target{...on Commit{file(path:%q){mode object{__typename ...on Blob{oid text}}}}}}`, "refs/heads/"+c.repo.DefaultBranch, vouchFile)
	if labeled {
		fields += " " + labelEvidenceFields(p.Number, "")
	}
	var current struct {
		Ref struct {
			Target struct {
				File *graphQLFile `json:"file"`
			} `json:"target"`
		} `json:"ref"`
		labelEvidence
	}
	if err := c.readRepository(ctx, fields, &current); err != nil {
		return false, err
	}
	file := current.Ref.Target.File
	if !file.regular() || file.Object.Text == nil || gitBlobOID([]byte(*file.Object.Text)) != file.Object.OID {
		return false, errors.New("invalid default-branch vouch file")
	}
	listing, err := trustdownVouched(*file.Object.Text, login)
	if err != nil {
		return false, err
	}
	switch listing {
	case vouchListed:
		return true, nil
	case vouchDenounced:
		return false, nil // an explicit denouncement beats a maintainer's label
	}
	if !labeled {
		return false, nil
	}
	return c.labelVouched(ctx, p, current.labelEvidence)
}

// labelVouched reports whether the latest vouch-label event on this PR is a label added by a
// current writer. An unlabel after the last label, or a labeler who lost write access, refuses.
func (c *controller) labelVouched(ctx context.Context, p pull, evidence labelEvidence) (bool, error) {
	var actor *graphQLActor
	seen := make(map[string]bool)
pages:
	for page := 1; ; page++ {
		items := evidence.History.Items
		if items == nil || items.Nodes == nil || items.Page.More == nil {
			return false, errors.New("incomplete vouch label history")
		}
		for _, e := range slices.Backward(items.Nodes) {
			if e.Type != "LabeledEvent" && e.Type != "UnlabeledEvent" || e.Label.Name == "" {
				return false, errors.New("invalid vouch label event")
			}
			if e.Label.Name != vouchLabel {
				continue
			}
			if e.Type == "UnlabeledEvent" {
				return false, nil
			}
			if e.Actor == nil {
				return false, nil // a deleted account is not a maintainer
			}
			actor = e.Actor
			break pages
		}
		if !*items.Page.More {
			return false, nil
		}
		if page == vouchEventPages {
			return false, errors.New("vouch label history is too long to read")
		}
		start := items.Page.Start
		if start == "" || seen[start] {
			return false, errors.New("missing or repeated vouch label cursor")
		}
		seen[start] = true
		evidence = labelEvidence{}
		if err := c.readRepository(ctx, labelEvidenceFields(p.Number, fmt.Sprintf(`,before:%q`, start)), &evidence); err != nil {
			return false, err
		}
	}
	// Only a person can be a maintainer: a bot or GitHub's ghost account is not one.
	if actor.Type != "User" || actor.ID == p.User.ID || actor.Login == "ghost" {
		return false, nil
	}
	if actor.ID <= 0 || !actorPattern.MatchString(actor.Login) {
		return false, errors.New("invalid vouch label actor")
	}
	for _, w := range evidence.Collaborators.Edges {
		if w.User.ID == actor.ID {
			// REST reports the maintain role as "write", so canWrite has always accepted it.
			return w.Permission == "ADMIN" || w.Permission == "MAINTAIN" || w.Permission == "WRITE", nil
		}
	}
	// A labeler outside the first 100 collaborators, or no longer one: REST decides by name.
	permission, err := c.collaboratorPermission(ctx, actor.Login, actor.ID)
	if err != nil {
		return false, err
	}
	return canWrite(permission), nil
}

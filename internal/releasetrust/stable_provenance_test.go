package releasetrust

import "testing"

func TestValidInvocationID(t *testing.T) {
	const repo = "https://github.com/Hikyo-Org/hikyo"
	const meta = "https://github.com/o/r.+(x)"
	for _, tc := range []struct {
		name, repo, id string
		want           bool
	}{
		{"valid", repo, repo + "/actions/runs/12/attempts/1", true},
		{"wrong repository prefix", repo, "https://github.com/attacker/hikyo/actions/runs/12/attempts/1", false},
		{"leading text", repo, "x" + repo + "/actions/runs/12/attempts/1", false},
		{"prefix only", repo, repo, false},
		{"leading zero run id", repo, repo + "/actions/runs/012/attempts/1", false},
		{"leading zero attempt", repo, repo + "/actions/runs/12/attempts/01", false},
		{"trailing junk", repo, repo + "/actions/runs/12/attempts/1/x", false},
		{"trailing newline", repo, repo + "/actions/runs/12/attempts/1\n", false},
		{"metacharacters literal", meta, meta + "/actions/runs/12/attempts/1", true},
		{"metacharacters not a pattern", meta, "https://github.com/o/rzzx/actions/runs/12/attempts/1", false},
	} {
		if got := validInvocationID(tc.repo, tc.id); got != tc.want {
			t.Errorf("%s: validInvocationID(%q, %q) = %v, want %v", tc.name, tc.repo, tc.id, got, tc.want)
		}
	}
}

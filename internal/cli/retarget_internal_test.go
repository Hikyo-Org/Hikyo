package cli

import "testing"

func TestRetargetAppendsToEveryPrintedCommand(t *testing.T) {
	got := retarget("see `hikyo pki issuer list` and `hikyo cert list`; `hikyo-compose.yaml` stays", " --context $1")
	want := "see `hikyo pki issuer list --context $1` and `hikyo cert list --context $1`; `hikyo-compose.yaml` stays"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// The restore drill is a server-host command that takes no targeting.
	if host := "run `hikyo restore drill` quarterly"; retarget(host, " --instance x") != host {
		t.Fatalf("host command retargeted: %q", retarget(host, " --instance x"))
	}
}

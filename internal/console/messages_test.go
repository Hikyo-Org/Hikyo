package console

import "testing"

func TestVersionMessageNamesBuildMetadata(t *testing.T) {
	got := VersionMessage(VersionInfo{
		Version:   "0.2.0-rc.1",
		Commit:    "abcdef12",
		BuildDate: "2026-08-24T08:00:00Z",
	})
	want := "Hikyo 0.2.0-rc.1\n" +
		"  Commit  abcdef12\n" +
		"  Built   2026-08-24T08:00:00Z\n"
	if got != want {
		t.Fatalf("VersionMessage() = %q, want %q", got, want)
	}
}

func TestDevelopmentVersionMessageStaysCompact(t *testing.T) {
	if got, want := VersionMessage(VersionInfo{Version: "dev", Commit: "unknown", BuildDate: "unknown"}), "Hikyo dev\n"; got != want {
		t.Fatalf("VersionMessage() = %q, want %q", got, want)
	}
}

func TestServerReadyMessageShowsUserAndOperatorEndpoints(t *testing.T) {
	info := ServerInfo{
		Version:        "0.2.0",
		AppURL:         "https://hikyo.example.com",
		ListenAddress:  "0.0.0.0:8443",
		OperationalURL: "http://127.0.0.1:8081",
		CLISocket:      "/run/user/1000/hikyo.sock",
		Mode:           "production",
	}
	got := ServerReadyMessage(info)
	want := "Hikyo server is ready\n" +
		"  Version     0.2.0\n" +
		"  App         https://hikyo.example.com\n" +
		"  Listen      0.0.0.0:8443\n" +
		"  Operations  http://127.0.0.1:8081\n" +
		"  CLI socket  /run/user/1000/hikyo.sock\n" +
		"  Mode        production\n"
	if got != want {
		t.Fatalf("ServerReadyMessage() = %q, want %q", got, want)
	}
}

func TestUpdateMessagesExplainOutcome(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "checking",
			got:  UpdateCheckMessage("stable"),
			want: "Checking for updates on stable...\n",
		},
		{
			name: "current",
			got:  UpdateCurrentMessage(UpdateInfo{Current: "1.0.0", Channel: "stable"}),
			want: "Hikyo is up to date\n  Version  1.0.0\n  Channel  stable\n",
		},
		{
			name: "current nightly with a release that it must skip",
			got:  UpdateCurrentMessage(UpdateInfo{Current: "1.1.1-nightly.20270102.150.gaaaaaaaa", Channel: "stable", HeldBack: "1.1.0"}),
			want: "Hikyo is up to date\n  Version  1.1.1-nightly.20270102.150.gaaaaaaaa\n  Channel  stable\n" +
				"Release 1.1.0 is not offered: this nightly can hold database migrations that it lacks.\n" +
				"Wait for a stable release above 1.1.1, or stay on nightly: hikyo update channel nightly\n",
		},
		{
			name: "nightly channel with a release that it must skip",
			got:  UpdateCurrentMessage(UpdateInfo{Current: "1.1.1-nightly.20270102.150.gaaaaaaaa", Channel: "nightly", HeldBack: "1.1.1"}),
			want: "Hikyo is up to date\n  Version  1.1.1-nightly.20270102.150.gaaaaaaaa\n  Channel  nightly\n" +
				"Release 1.1.1 is not offered: this nightly can hold database migrations that it lacks.\n" +
				"Wait for a stable release above 1.1.1, or stay on nightly\n",
		},
		{
			name: "available",
			got: UpdateAvailableMessage(UpdateInfo{
				Current: "1.0.0", Latest: "1.0.1", Channel: "stable",
				ReleaseURL: "https://example.com/hikyo/v1.0.1",
			}),
			want: "Hikyo update available\n" +
				"  Installed  1.0.0\n" +
				"  Latest     1.0.1\n" +
				"  Channel    stable\n" +
				"  Notes      https://example.com/hikyo/v1.0.1\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Fatalf("message = %q, want %q", test.got, test.want)
			}
		})
	}
}

package cli

import "testing"

func TestTargetingFlagsCarryContextAndFlagSuppliedDimensions(t *testing.T) {
	resolved := Resolved{
		Values: map[Dimension]string{
			DimInstance: "inst_one",
			DimOrg:      "org_one",
			DimProject:  "prj_one",
			DimEnv:      "env_one",
		},
		Sources: map[Dimension]Source{
			DimInstance: SourceContext,
			DimOrg:      SourceContext,
			DimProject:  SourceContext,
			DimEnv:      SourceFlag,
		},
		ContextName: "ctx",
	}
	want := " --context ctx --env env_one"
	if got := resolved.targetingFlags(); got != want {
		t.Fatalf("targetingFlags = %q, want %q", got, want)
	}
}

func TestTargetingFlagsLeavesShellAndPinFileDimensionsToReResolve(t *testing.T) {
	resolved := Resolved{
		Values: map[Dimension]string{
			DimInstance: "inst_one",
			DimEnv:      "env_one",
		},
		Sources: map[Dimension]Source{
			DimInstance: SourceEnv,
			DimEnv:      SourcePinFile,
		},
	}
	if got := resolved.targetingFlags(); got != "" {
		t.Fatalf("targetingFlags = %q, want empty", got)
	}
}

func TestTargetingFlagsCarriesConfigFoldedDimensions(t *testing.T) {
	resolved := Resolved{
		Values:  map[Dimension]string{DimEnv: "env_one"},
		Sources: map[Dimension]Source{DimEnv: SourceConfig},
	}
	if got := resolved.targetingFlags(); got != " --env env_one" {
		t.Fatalf("targetingFlags = %q, want %q", got, " --env env_one")
	}
}

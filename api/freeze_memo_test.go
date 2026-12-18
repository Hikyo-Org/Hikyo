package api

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	oasload "github.com/oasdiff/oasdiff/load"
)

// memoDocs derives a base and revised documents that range from clean to
// refused, so the memoized stages are exercised on both outcomes.
func memoDocs(t *testing.T) (base []byte, revised [][]byte) {
	t.Helper()
	spec := string(SpecYAML)
	stripped := strings.ReplaceAll(spec, ", mldsa65]", "]")
	if stripped == spec {
		t.Fatal("could not derive the pre-amendment spec from the current one")
	}
	const anchor = "enum: [software, external]"
	if !strings.Contains(spec, anchor) {
		t.Fatalf("fixture anchor %q is gone from the spec", anchor)
	}
	return []byte(stripped), [][]byte{
		[]byte(spec),
		[]byte(strings.Replace(spec, anchor, "enum: [software, external, mldsa44]", 1)),
		[]byte(strings.Replace(spec, anchor, "enum: [software, external, mldsa65]", 1)),
	}
}

func resetFreezeMemos() {
	baseInfoMemo = parseMemo[*oasload.SpecInfo]{}
	revisedInfoMemo = parseMemo[*oasload.SpecInfo]{}
	profileMemo = parseMemo[struct{}]{}
	contractDocMemo = parseMemo[map[string]any]{}
	oasdiffMemo = parseMemo[oasdiffFindings]{}
}

// The memos hand the same parsed documents to every caller, so a stage that
// edited its input would corrupt later checks. After checks that both pass and
// refuse, each cached document must still deep-equal a fresh, unused parse, and
// a cached result must equal an uncached one.
func TestFreezeMemoLeavesSharedDocumentsUntouched(t *testing.T) {
	base, revised := memoDocs(t)
	resetFreezeMemos()
	t.Cleanup(resetFreezeMemos)

	cached := make([][]Violation, len(revised))
	for i, r := range revised {
		var err error
		if cached[i], err = CheckFreeze(base, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(cached[0]) != 0 || len(cached[1]) == 0 || len(cached[2]) == 0 {
		t.Fatalf("fixtures no longer span clean and refused outcomes: %d, %d, %d violations", len(cached[0]), len(cached[1]), len(cached[2]))
	}

	for _, side := range []struct {
		memo *parseMemo[*oasload.SpecInfo]
		name string
		raw  [][]byte
	}{{&baseInfoMemo, "freeze-base", [][]byte{base}}, {&revisedInfoMemo, "openapi.yaml", revised}} {
		for _, raw := range side.raw {
			hit, err := specInfo(side.memo, raw, side.name)
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := specInfo(side.memo, raw, side.name); again != hit {
				t.Fatal("the memo did not return the cached document, so this test would prove nothing")
			}
			fresh, err := parseSpecInfo(raw, side.name)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(hit, fresh) {
				t.Errorf("the cached %s SpecInfo was mutated by the checks", side.name)
			}
		}
	}
	for _, raw := range append([][]byte{base}, revised...) {
		hit, err := parseContractDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		fresh, err := decodeContractDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(hit, fresh) {
			t.Error("a cached contract document was mutated by the checks")
		}
	}

	resetFreezeMemos()
	for i, r := range revised {
		got, err := CheckFreeze(base, r)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, cached[i]) {
			t.Errorf("revised %d: a cached call and an uncached call disagree:\ncached:   %v\nuncached: %v", i, cached[i], got)
		}
	}
}

// Parallel callers share one base and the memos. The memo serializes parsing,
// so this pins that results stay correct and race-free, not that it is lock-free.
func TestFreezeMemoConcurrentCallers(t *testing.T) {
	t.Parallel()
	base, revised := memoDocs(t)
	var wg sync.WaitGroup
	got := make([][]Violation, 2*len(revised))
	errs := make([]error, len(got))
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = CheckFreeze(base, revised[i%len(revised)])
		}()
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !slices.Equal(got[i], got[i%len(revised)]) {
			t.Errorf("concurrent calls on revised %d disagree", i%len(revised))
		}
		if wantRefused := i%len(revised) != 0; (len(got[i]) > 0) != wantRefused {
			t.Errorf("revised %d: %d violations, refused=%v expected", i%len(revised), len(got[i]), wantRefused)
		}
	}
}

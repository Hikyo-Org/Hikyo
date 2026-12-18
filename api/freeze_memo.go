package api

import (
	"crypto/sha256"
	"sync"
)

// parseMemo keeps the last few results of a pure function of a document's
// bytes. The spec is ~1 MB and CheckFreeze parses each side several times, so
// callers that check many variants against one base (the freeze tests, and any
// future gate that diffs a base against several candidates) would otherwise
// repeat identical parses; under -race that dominated the api package's
// runtime (#1948). Values are shared between callers, so they must be treated
// as read-only. Errors are cached too: the functions are deterministic.
//
// The mutex is held while parsing, so concurrent callers serialize per memo:
// correct, but the race detector cannot see a concurrent mutation of a shared
// value through it; TestFreezeMemoLeavesSharedDocumentsUntouched checks that
// directly instead. A one-shot CLI (scripts/ci/api-freeze-guard) pays one miss
// and keeps at most memoSize documents per memo until it exits.
//
// Keyed by digest, bounded to memoSize entries (least recently used out) so
// a run over many mutated documents does not retain them all.
type parseMemo[V any] struct {
	mu      sync.Mutex
	entries []memoEntry[V] // most recently used last
}

type memoEntry[V any] struct {
	key [sha256.Size]byte
	val V
	err error
}

const memoSize = 4

func (m *parseMemo[V]) get(raw []byte, parse func([]byte) (V, error)) (V, error) {
	return m.do(sha256.Sum256(raw), func() (V, error) { return parse(raw) })
}

// getPair memoizes a pure function of two documents.
func (m *parseMemo[V]) getPair(a, b []byte, f func() (V, error)) (V, error) {
	ka, kb := sha256.Sum256(a), sha256.Sum256(b)
	return m.do(sha256.Sum256(append(ka[:], kb[:]...)), f)
}

func (m *parseMemo[V]) do(key [sha256.Size]byte, parse func() (V, error)) (V, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, e := range m.entries {
		if e.key == key {
			m.entries = append(append(m.entries[:i:i], m.entries[i+1:]...), e)
			return e.val, e.err
		}
	}
	val, err := parse()
	if len(m.entries) == memoSize {
		m.entries = m.entries[1:]
	}
	m.entries = append(m.entries, memoEntry[V]{key, val, err})
	return val, err
}

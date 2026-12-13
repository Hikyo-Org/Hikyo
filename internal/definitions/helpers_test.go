package definitions

// Classify reports the drift between a bundle and current state. A bundle whose
// base revision is ahead of current is impossible or foreign and is refused; a
// base behind current with content matching current is db_ahead, with content
// differing is diverged; an equal base is equal or file_ahead by whether the
// bundle changes anything. An additive bundle has no base, so it is file_ahead
// when it would create or change anything and equal otherwise.
func Classify(b Bundle, cur CurrentState) (DriftState, error) {
	state, _, err := Compare(b, cur)
	return state, err
}

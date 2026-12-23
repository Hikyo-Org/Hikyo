package pgbatch

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type fakeBatch struct {
	rows     []int
	failAt   map[int]error
	closeErr error
	closed   *int
}

func (b fakeBatch) Exec(f func(int, error)) {
	for i, row := range b.rows {
		f(i, b.failAt[row])
	}
}

func (b fakeBatch) Close() error { *b.closed++; return b.closeErr }

func TestExecBoundsBatchesAndSurfacesEveryError(t *testing.T) {
	rows := make([]int, 2*maxRows+1)
	for i := range rows {
		rows[i] = i
	}
	first, later, closing := errors.New("first"), errors.New("later"), errors.New("closing")
	for _, tc := range []struct {
		name     string
		rows     []int
		failAt   map[int]error
		closeErr error
		want     error
		sizes    []int
	}{
		{name: "no rows", sizes: nil},
		{name: "split", rows: rows, sizes: []int{maxRows, maxRows, 1}},
		{name: "first failed row wins and stops", rows: rows, failAt: map[int]error{3: first, 4: later}, closeErr: closing, want: first, sizes: []int{maxRows}},
		{name: "a later batch fails", rows: rows, failAt: map[int]error{maxRows + 3: first}, want: first, sizes: []int{maxRows, maxRows}},
		{name: "close error alone", rows: rows[:2], closeErr: closing, want: closing, sizes: []int{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent, sizes []int
			closed := 0
			err := Exec(t.Context(), func(_ context.Context, chunk []int) fakeBatch {
				sent = append(sent, chunk...)
				sizes = append(sizes, len(chunk))
				return fakeBatch{rows: chunk, failAt: tc.failAt, closeErr: tc.closeErr, closed: &closed}
			}, tc.rows)
			//nolint:errorlint // the contract is the row's error itself, not wrapped or joined
			if err != tc.want || !slices.Equal(sizes, tc.sizes) || closed != len(sizes) {
				t.Fatalf("err=%v sizes=%v closed=%d, want %v %v", err, sizes, closed, tc.want, tc.sizes)
			}
			if !slices.Equal(sent, tc.rows[:len(sent)]) {
				t.Fatal("rows were reordered")
			}
		})
	}
}

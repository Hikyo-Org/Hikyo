package store

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// CertificatePageLimit is the most certificates one listing page holds, valid
// and ended together.
const CertificatePageLimit = 500

// CertificatePageRequest asks for one page of an environment's certificates.
type CertificatePageRequest struct {
	// Now decides which certificates are past their expiry.
	Now time.Time
	// After is a previous page's NextAfter, empty for the first page.
	After string
	// Limit is the most valid certificates to return, at most
	// CertificatePageLimit.
	Limit int
}

// CertificatePage is one page, newest created first. The pages hold every valid
// certificate; the last also holds the most recently ended ones, or they follow
// on a page of their own.
type CertificatePage[T any] struct {
	Items []T
	// NextAfter is set when more certificates follow.
	NextAfter string
	// HistoryTruncated says older ended certificates were left out.
	HistoryTruncated bool
}

// shortcut: the ended and lapsed reads, and the last valid page, walk the
// environment's whole retained history; add (environment, expiry) indexes when
// a list over hundreds of thousands of rows is too slow.
//
// certificateReads are one certificate table's parts of a listing.
type certificateReads[T any] struct {
	// older reads valid rows created before at, newest first; ties those
	// created at at with a smaller ID.
	older func(at time.Time, limit int) ([]T, error)
	ties  func(at time.Time, beforeID string, limit int) ([]T, error)
	// ended reads rows marked ended and lapsed rows past expiry that nothing
	// has marked, each most recently ended first.
	ended, lapsed func(limit int) ([]T, error)
	key           func(T) (created time.Time, id string)
	endedAt       func(T) time.Time
}

// historyCursor asks for the ended certificates on their own page, when they do
// not fit after the last valid ones.
const historyCursor = "ended"

func readCertificatePage[T any](req CertificatePageRequest, reads certificateReads[T]) (CertificatePage[T], error) {
	var page CertificatePage[T]
	var valid []T
	limit := min(max(req.Limit, 1), CertificatePageLimit)
	// Valid certificates come first, so a client that reads only the first page
	// loses none of them to ended ones.
	if req.After != historyCursor {
		var err error
		at := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
		if req.After != "" {
			var id string
			if at, id, err = parseCertificateCursor(req.After); err != nil {
				return page, err
			}
			if valid, err = reads.ties(at, id, limit+1); err != nil {
				return page, err
			}
		}
		if len(valid) <= limit {
			older, err := reads.older(at, limit+1-len(valid))
			if err != nil {
				return page, err
			}
			valid = append(valid, older...)
		}
		if len(valid) > limit {
			page.Items = valid[:limit]
			created, id := reads.key(valid[limit-1])
			page.NextAfter = strconv.FormatInt(created.UnixMicro(), 10) + "." + id
			return page, nil
		}
	}

	marked, err := reads.ended(FinishedHistoryLimit + 1)
	if err != nil {
		return page, err
	}
	lapsed, err := reads.lapsed(FinishedHistoryLimit + 1)
	if err != nil {
		return page, err
	}
	history := append(marked, lapsed...)
	slices.SortStableFunc(history, func(a, b T) int { return reads.endedAt(b).Compare(reads.endedAt(a)) })
	history, truncated := TrimFinishedHistory(history)
	// The ended rows join a valid page only within its limit, which is how a
	// client bounds the size of a response.
	if len(valid) > 0 && len(valid)+len(history) > limit {
		page.Items, page.NextAfter = valid, historyCursor
		return page, nil
	}
	page.Items, page.HistoryTruncated = append(valid, history...), truncated
	slices.SortStableFunc(page.Items, func(a, b T) int {
		aAt, aID := reads.key(a)
		bAt, bID := reads.key(b)
		return cmp.Or(bAt.Compare(aAt), cmp.Compare(bID, aID))
	})
	return page, nil
}

func parseCertificateCursor(after string) (time.Time, string, error) {
	micros, id, ok := strings.Cut(after, ".")
	n, err := strconv.ParseInt(micros, 10, 64)
	if !ok || err != nil || n < 0 || id == "" || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		return time.Time{}, "", fmt.Errorf("%w: unrecognized certificate page cursor", domain.ErrInvalid)
	}
	return time.UnixMicro(n).UTC(), id, nil
}

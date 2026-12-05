package api

import (
	"errors"
	"fmt"

	graphql "github.com/cli/shurcooL-graphql"
)

// errPaginationStalled reports a connection that claims another page but gives
// no cursor to reach it, or the cursor it was just called with (#975). Without
// this check such a response loops forever.
var errPaginationStalled = errors.New("pagination stalled")

// nextCursor returns the cursor for the next page of a connection whose
// pageInfo reports hasNextPage. prev is the cursor the page was fetched with
// (nil for the first page). An empty end, or one equal to prev, is an error
// wrapping errPaginationStalled.
func nextCursor(prev *string, end string) (*string, error) {
	if end == "" {
		return nil, fmt.Errorf("%w: hasNextPage is true but endCursor is empty", errPaginationStalled)
	}
	if prev != nil && *prev == end {
		return nil, fmt.Errorf("%w: endCursor %q did not advance", errPaginationStalled, end)
	}
	return &end, nil
}

// nextGraphQLCursor is nextCursor for loops that keep their cursor as a
// *graphql.String query variable.
func nextGraphQLCursor(prev *graphql.String, end string) (*graphql.String, error) {
	var p *string
	if prev != nil {
		s := string(*prev)
		p = &s
	}
	if _, err := nextCursor(p, end); err != nil {
		return nil, err
	}
	next := graphql.String(end)
	return &next, nil
}

// Shared cursor pagination for ProjectV2 item connections (#874).
//
// GetProjectItems, GetProjectItemsMinimal and GetProjectItemsForBoard each
// carried their own copy of the same loop: fetch a page, filter it, append the
// survivors, stop when the connection reports no next page, otherwise advance
// the cursor. Only the item type, the filter predicate and the presence of a
// limit differed.

// collectPages walks a cursor-paginated connection, appending every item for
// which keep returns true. A nil keep accepts everything.
//
// limit caps the number of *kept* items; items rejected by keep do not count
// toward it. A limit of zero or less means unlimited. Once the limit is
// reached, collectPages returns immediately without fetching further pages.
func collectPages[T any](
	fetch func(cursor *string) ([]T, pageInfo, error),
	keep func(T) bool,
	limit int,
) ([]T, error) {
	var all []T
	var cursor *string

	for {
		items, info, err := fetch(cursor)
		if err != nil {
			return nil, err
		}

		for _, item := range items {
			if keep != nil && !keep(item) {
				continue
			}
			all = append(all, item)
			if limit > 0 && len(all) >= limit {
				return all[:limit], nil
			}
		}

		if !info.HasNextPage {
			return all, nil
		}
		next, err := nextCursor(cursor, info.EndCursor)
		if err != nil {
			return nil, err
		}
		cursor = next
	}
}

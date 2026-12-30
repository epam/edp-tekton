package bitbucket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/epam/edp-tekton/pkg/reporter/provider/types"
)

const commentsPath = "/repositories/o/r/pullrequests/1/comments"

type commentServer struct {
	// lastPage 0: each page names a next page.
	lastPage int
	// hasReport tells if the page has the report comment 9.
	hasReport func(page int) bool

	pagesRead int
	changes   []string
}

func (s *commentServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.changes = append(s.changes, r.Method+" "+r.URL.Path)

		_ = json.NewEncoder(w).Encode(newComment(1000, "new"))

		return
	}

	s.pagesRead++

	number := 1
	if value := r.URL.Query().Get("page"); value != "" {
		number, _ = strconv.Atoi(value)
	}

	page := commentsPage{Values: []comment{newComment(1, "unrelated")}}

	if s.hasReport(number) {
		page.Values = append(page.Values, newComment(9, "marker"))
	}

	if number != s.lastPage {
		page.Next = fmt.Sprintf("http://%s%s?page=%d&key=page-key", r.Host, r.URL.Path, number+1)
	}

	_ = json.NewEncoder(w).Encode(page)
}

func upsertReport(t *testing.T, server *commentServer, strategy types.CommentStrategy) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	return newTestProvider(t, server).UpsertComment(
		ctx,
		types.PullRequestRef{RepoFullName: "o/r", Number: 1},
		types.Comment{Strategy: strategy, Marker: "marker", Body: "marker report"},
	)
}

func TestUpsertComment_EndlessCommentList(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		strategy    types.CommentStrategy
		hasReport   bool
		wantChanges []string
	}{
		"update": {
			strategy: types.CommentStrategyUpdate,
		},
		"recreate": {
			strategy:    types.CommentStrategyRecreate,
			wantChanges: []string{"POST " + commentsPath},
		},
		"recreate with stale reports to delete": {
			strategy:    types.CommentStrategyRecreate,
			hasReport:   true,
			wantChanges: []string{"POST " + commentsPath, "DELETE " + commentsPath + "/9"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			server := &commentServer{hasReport: func(int) bool { return tt.hasReport }}

			err := upsertReport(t, server, tt.strategy)

			require.EqualError(t, err, "failed to list Bitbucket comments: the list is longer than the limit: 50 pages")
			assert.Equal(t, 50, server.pagesRead)
			assert.Equal(t, tt.wantChanges, server.changes)

			cleanupErr := &types.CleanupError{}
			assert.Equal(t, tt.strategy == types.CommentStrategyRecreate, errors.As(err, &cleanupErr))
		})
	}
}

func TestUpsertComment_ReportOnTheLastPermittedPage(t *testing.T) {
	t.Parallel()

	tests := map[types.CommentStrategy][]string{
		types.CommentStrategyUpdate:   {"PUT " + commentsPath + "/9"},
		types.CommentStrategyRecreate: {"POST " + commentsPath, "DELETE " + commentsPath + "/9"},
	}

	for strategy, wantChanges := range tests {
		t.Run(string(strategy), func(t *testing.T) {
			t.Parallel()

			server := &commentServer{lastPage: 50, hasReport: func(page int) bool { return page == 50 }}

			require.NoError(t, upsertReport(t, server, strategy))
			assert.Equal(t, 50, server.pagesRead)
			assert.Equal(t, wantChanges, server.changes)
		})
	}
}

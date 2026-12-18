package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/api/tasks/v1"
)

// A fake Google that serves a list's tasks in two pages.
func TestListActiveTasks_ReadsEveryPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "100", r.URL.Query().Get("maxResults"))
		page := tasks.Tasks{Items: []*tasks.Task{{Id: "t1"}}, NextPageToken: "p2"}
		if r.URL.Query().Get("pageToken") == "p2" {
			page = tasks.Tasks{Items: []*tasks.Task{{Id: "t2"}}}
		}
		require.NoError(t, json.NewEncoder(w).Encode(page))
	}))
	defer server.Close()

	srv, err := tasks.NewService(context.Background(),
		option.WithEndpoint(server.URL), option.WithHTTPClient(server.Client()))
	require.NoError(t, err)

	items, err := listActiveTasks(context.Background(), srv, "list1")

	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "t1", items[0].Id)
	assert.Equal(t, "t2", items[1].Id)
}

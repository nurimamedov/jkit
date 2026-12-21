package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdminArchivesListDownloadAndOmissions(t *testing.T) {
	const inventory = `{"number":7,"url":%q,"artifacts":[{"relativePath":"reports/a.txt"},{"relativePath":"reports/b.txt"},{"relativePath":"reports/duplicate.txt"},{"relativePath":"reports/duplicate.txt"},{"relativePath":"../private-secret.txt"},{"relativePath":"ignore.bin"}]}`
	var host string
	downloads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NotEmpty(t, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/job/GAMMA/job/demo/7/api/json":
			_, _ = fmt.Fprintf(w, inventory, host+"/job/GAMMA/job/demo/7/")
		case "/job/GAMMA/job/demo/7/artifact/reports/a.txt":
			downloads++
			_, _ = fmt.Fprint(w, "payload")
		case "/job/GAMMA/job/demo/7/artifact/reports/b.txt":
			downloads++
			w.WriteHeader(403)
			_, _ = fmt.Fprint(w, "private-secret")
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	host = srv.URL
	client := NewClient(host, "user", "token")
	ctx := context.Background()
	input := AdminRequest{"job": "GAMMA/demo", "build": "7", "glob": "reports/*.txt"}
	list, err := client.adminArchives(ctx, "list", input)
	require.NoError(t, err)
	require.Equal(t, []string{"reports/a.txt", "reports/b.txt"}, list.Data["paths"])
	require.Equal(t, 1, list.Data["unsafe_omitted"])
	require.Equal(t, 2, list.Data["duplicate_omitted"])
	require.Equal(t, 1, list.Data["unmatched_count"])
	require.Zero(t, downloads)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	out := filepath.Join(parent, "new")
	input["out"] = out
	receipt, err := client.adminArchives(ctx, "download", input)
	require.NoError(t, err)
	require.Equal(t, 2, downloads)
	require.Equal(t, 1, receipt.Data["downloaded_count"])
	require.Equal(t, false, receipt.Data["complete"])
	data, err := os.ReadFile(filepath.Join(out, "reports", "a.txt"))
	require.NoError(t, err)
	require.Equal(t, "payload", string(data))
	_, err = os.Stat(filepath.Join(out, "reports", "b.txt"))
	require.True(t, os.IsNotExist(err))
	info, err := os.Stat(filepath.Join(out, "reports", "a.txt"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	info, err = os.Stat(out)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), info.Mode().Perm())
	encoded, _ := json.Marshal(receipt.Data)
	require.NotContains(t, string(encoded), "private-secret")
	_, err = client.adminArchives(ctx, "download", input)
	require.Error(t, err)
	require.Equal(t, 2, downloads)
}

func TestAdminArchivesRejectsSymlinkAndForeignRedirect(t *testing.T) {
	foreignRequests := 0
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignRequests++
		_, _ = fmt.Fprint(w, "unexpected")
	}))
	defer foreign.Close()
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/ALPHA/job/demo/7/api/json":
			_, _ = fmt.Fprintf(w, `{"number":7,"url":%q,"artifacts":[{"relativePath":"a.txt"}]}`, host+"/job/ALPHA/job/demo/7/")
		case "/job/ALPHA/job/demo/7/artifact/a.txt":
			http.Redirect(w, r, foreign.URL+"/private-token", http.StatusFound)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	host = srv.URL
	parent, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := filepath.Join(parent, "link")
	require.NoError(t, os.Symlink(parent, link))
	client := NewClient(host, "user", "token")
	input := AdminRequest{"job": "ALPHA/demo", "build": "7", "out": filepath.Join(link, "new")}
	_, err = client.adminArchives(context.Background(), "download", input)
	require.Error(t, err)
	require.Zero(t, foreignRequests)
	input["out"] = filepath.Join(parent, "new")
	receipt, err := client.adminArchives(context.Background(), "download", input)
	require.NoError(t, err)
	require.False(t, receipt.Data["complete"].(bool))
	require.Zero(t, foreignRequests)
	encoded, _ := json.Marshal(receipt.Data)
	require.NotContains(t, string(encoded), "private-token")
	_, err = os.Stat(filepath.Join(input["out"], "a.txt"))
	require.True(t, os.IsNotExist(err))
}

package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
	"github.com/ysmaoui/jkit/internal/jenkins"
)

func TestAdminRequestRejectsAmbiguousFields(t *testing.T) {
	for _, raw := range []string{`{"id":"a","id":"b"}`, `{"id":0}`, `{"id":null}`, `{"id":[]}`, `{}{}`, string([]byte{255}), strings.Repeat(" ", 1<<20) + "{}"} {
		_, e := decodeAdminRequest([]byte(raw))
		require.Error(t, e)
	}
}

func TestAdminCLIExactClaimAndReceipt(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/job/ALPHA/job/demo/2/api/json":
			_, _ = fmt.Fprint(w, `{"number":2,"timestamp":10,"result":"SUCCESS","building":false}`)
		case "/job/ALPHA/job/demo/2/replay/run":
			posts.Add(1)
			http.Redirect(w, r, "/job/ALPHA/job/demo/", http.StatusSeeOther)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	setupTestConfig(t, srv.URL)
	run := func(input, domain, action string, opts ...string) (string, error) {
		r, w, e := os.Pipe()
		require.NoError(t, e)
		defer func() { _ = r.Close() }()
		_, e = w.WriteString(input)
		require.NoError(t, e)
		require.NoError(t, w.Close())
		old := os.Stdin
		os.Stdin = r
		defer func() { os.Stdin = old }()
		cmd, _, e := rootCmd.Find([]string{"admin"})
		require.NoError(t, e)
		reset := func() {
			cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) { require.NoError(t, f.Value.Set(f.DefValue)); f.Changed = false })
		}
		reset()
		defer reset()
		return executeCmd(t, append([]string{"admin", domain, action, "--json", "--idempotency-key", "test-once"}, opts...)...)
	}
	const raw = `{"job":"ALPHA/demo","build":"2","script":"private-canary"}`
	out, e := run(raw, "pipeline", "replay")
	require.NoError(t, e)
	require.NotContains(t, out, "private-canary")
	var plan struct{ RequestHash string }
	require.NoError(t, json.Unmarshal([]byte(out), &plan))
	require.Len(t, plan.RequestHash, 64)
	_, e = run(strings.ReplaceAll(raw, "private-canary", "changed"), "pipeline", "replay", "--apply", plan.RequestHash)
	var exit *jenkins.ExitError
	require.ErrorAs(t, e, &exit)
	require.Equal(t, 4, exit.Code)
	require.Zero(t, posts.Load())
	out, e = run(raw, "pipeline", "replay", "--apply", plan.RequestHash)
	require.NoError(t, e)
	require.Contains(t, out, "accepted")
	_, e = run(raw, "pipeline", "replay", "--apply", plan.RequestHash)
	require.ErrorAs(t, e, &exit)
	require.Equal(t, 7, exit.Code)
	require.EqualValues(t, 1, posts.Load())
	out, e = run("", "local", "receipt")
	require.NoError(t, e)
	require.Contains(t, out, plan.RequestHash)
	path, e := adminJournal("test-once")
	require.NoError(t, e)
	files, e := os.ReadDir(filepath.Dir(path))
	require.NoError(t, e)
	require.Len(t, files, 2)
	for _, file := range files {
		payload, e := os.ReadFile(filepath.Join(filepath.Dir(path), file.Name()))
		require.NoError(t, e)
		require.NotContains(t, string(payload), "private-canary")
	}
}

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminSystemNodeOffline(t *testing.T) {
	var writes int
	offline := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/computer/agent1/api/json":
			_, _ = fmt.Fprintf(w, `{"displayName":"agent1","offline":%v,"temporarilyOffline":%v,"numExecutors":3,"assignedLabels":[{"name":"linux"}],"monitorData":{"secret.monitor":"sensitive","hudson.node_monitors.DiskSpaceMonitor":{"path":"secret-path","size":42}}}`, offline, offline)
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/computer/agent1/changeOfflineCause":
			assert.Equal(t, "POST", r.Method)
			writes++
			offline = true
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "user", "token")
	ctx := context.Background()
	p := AdminRequest{"node": "agent1"}
	node, err := c.adminSystem(ctx, "node", p)
	require.NoError(t, err)
	projected, err := json.Marshal(node.Data)
	require.NoError(t, err)
	assert.Contains(t, string(projected), "42")
	assert.NotContains(t, string(projected), "secret")
	assert.NotContains(t, string(projected), "sensitive")
	plan, err := c.adminSystem(ctx, "node-offline", p)
	require.NoError(t, err)
	assert.Equal(t, 0, writes)
	result, err := plan.Apply()
	require.NoError(t, err)
	assert.Equal(t, true, result["verified"])
	assert.Equal(t, 1, writes)
	_, err = c.adminSystem(ctx, "node-offline", p)
	require.Error(t, err)
	_, err = c.adminSystem(ctx, "node", AdminRequest{"node": "../sneak"})
	require.Error(t, err)
}

func TestAdminSystemQueueAndApprovals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/queue/api/json":
			_, _ = fmt.Fprint(w, `{"items":[{"id":12,"why":"Waiting for next available executor, secret-value","blocked":true}]}`)
		case "/scriptApproval/":
			_, _ = fmt.Fprintf(w, `<div id="ps-SHA512:%s" class="pending-script"><textarea>secret-value</textarea></div><p id="approvedScripts-clear"></p><p>No pending signature approvals.</p><p id="approvedSignatures-clear"></p>`, strings.Repeat("a", 128))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "user", "token")
	for _, action := range []string{"queue", "script-approvals"} {
		plan, err := c.adminSystem(context.Background(), action, nil)
		require.NoError(t, err)
		projected, err := json.Marshal(plan.Data)
		require.NoError(t, err)
		assert.NotContains(t, string(projected), "secret-value")
		assert.Nil(t, plan.Apply)
		if action == "queue" {
			assert.Contains(t, string(projected), "executor_wait")
		} else {
			assert.Equal(t, 1, plan.Data["pendingScripts"])
		}
	}
}

func TestAdminSystemLibraryPatch(t *testing.T) {
	config := `<?xml version="1.1" encoding="UTF-8"?>
<` + systemFolderRoot + `><properties><org.jenkinsci.plugins.workflow.libs.FolderLibraries><libraries><org.jenkinsci.plugins.workflow.libs.LibraryConfiguration><name>local-libs</name><defaultVersion>develop</defaultVersion><implicit>true</implicit><retriever><credentialsId>secret-id</credentialsId><script>secret-body</script></retriever></org.jenkinsci.plugins.workflow.libs.LibraryConfiguration></libraries></org.jenkinsci.plugins.workflow.libs.FolderLibraries></properties></` + systemFolderRoot + `>`
	path := "/job/ALPHA/job/team/config.xml"
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case path:
			if r.Method == "POST" {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				assert.Equal(t, strings.Replace(config, "<defaultVersion>develop", "<defaultVersion>release/x", 1), string(body))
				config = string(body)
				posts++
			} else {
				_, _ = fmt.Fprint(w, config)
			}
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "user", "token")
	plan, err := c.adminSystem(context.Background(), "library-default-version", AdminRequest{"folder": "ALPHA/team", "library": "local-libs", "version": "release/x"})
	require.NoError(t, err)
	assert.Zero(t, posts)
	serialized, err := json.Marshal(plan.Data)
	require.NoError(t, err)
	assert.NotContains(t, string(serialized), "secret")
	result, err := plan.Apply()
	require.NoError(t, err)
	assert.Equal(t, true, result["verified"])
	assert.Equal(t, 1, posts)
}

func TestAdminSystemPluginInstall(t *testing.T) {
	var posts int
	compatible := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pluginManager/api/json":
			_, _ = fmt.Fprint(w, `{"plugins":[]}`)
		case "/updateCenter/api/json":
			_, _ = fmt.Fprintf(w, `{"sites":[{"id":"default","dataTimestamp":1234,"updates":[],"availables":[{"name":"test-plugin","version":"1.2","sourceId":"default","requiredCore":"2.440.1","compatible":%v,"dependencies":{},"neededDependencies":[],"url":"https://example.invalid/secret"}]}],"jobs":[{"id":1,"name":"old"}]}`, compatible)
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/pluginManager/install":
			require.NoError(t, r.ParseForm())
			assert.Equal(t, "on", r.Form.Get("plugin.test-plugin.default"))
			assert.False(t, r.Form.Has("dynamicLoad"))
			posts++
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "user", "token")
	p := AdminRequest{"plugin": "test-plugin", "site": "default"}
	plan, err := c.adminSystem(context.Background(), "plugin-install", p)
	require.NoError(t, err)
	projected, err := json.Marshal(plan.Data)
	require.NoError(t, err)
	assert.NotContains(t, string(projected), "secret")
	assert.Zero(t, posts)
	result, err := plan.Apply()
	require.NoError(t, err)
	assert.Equal(t, false, result["verified"])
	assert.Equal(t, 1, posts)
	compatible = false
	_, err = c.adminSystem(context.Background(), "plugin-install", p)
	require.Error(t, err)
	assert.Equal(t, 1, posts)
}

func TestAdminSystemPermissionsAndQuietDown(t *testing.T) {
	var quiet bool
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/json":
			_, _ = fmt.Fprintf(w, `{"_class":"jenkins.model.Jenkins","quietingDown":%v}`, quiet)
		case "/whoAmI/api/json":
			_, _ = fmt.Fprint(w, `{"name":"operator","authenticated":true,"anonymous":false,"authorities":["authenticated"]}`)
		case "/job/ALPHA/job/demo/api/json":
			w.WriteHeader(403)
		case "/role-strategy/strategy/getRole":
			assert.Equal(t, "globalRoles", r.URL.Query().Get("type"))
			_, _ = fmt.Fprint(w, `{"permissionIds":{"hudson.model.Hudson.Read":true},"sids":[{"type":"USER","sid":"operator"}],"secret":"withheld"}`)
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/quietDown":
			assert.Equal(t, http.MethodPost, r.Method)
			quiet = true
			posts++
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "operator", "token")
	ctx := context.Background()
	permissions, err := c.adminSystem(ctx, "permissions", AdminRequest{"job": "ALPHA/demo"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"overallRead": "allowed", "jobRead": "denied"}, permissions.Data["readChecks"])
	roles, err := c.adminSystem(ctx, "roles", AdminRequest{"role": "readers"})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"hudson.model.Hudson.Read": true}, roles.Data["permissions"])
	plan, err := c.adminSystem(ctx, "quiet-down", nil)
	require.NoError(t, err)
	assert.Zero(t, posts)
	actual, err := plan.Apply()
	require.NoError(t, err)
	assert.Equal(t, true, actual["verified"])
	assert.Equal(t, 1, posts)
}

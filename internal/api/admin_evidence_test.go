package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminEvidenceDownstream(t *testing.T) {
	var host string
	const class = "io.jenkins.blueocean.listeners.NodeDownstreamBuildAction"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jenkins/job/ALPHA/job/root/1/api/json":
			_, _ = fmt.Fprintf(w, `{"number":1,"building":false,"result":"FAILURE","url":%q}`, host+"/jenkins/job/ALPHA/job/root/1/")
		case "/jenkins/job/BETA/job/child/2/api/json":
			_, _ = fmt.Fprintf(w, `{"number":2,"building":false,"result":"FAILURE","url":%q}`, host+"/jenkins/job/BETA/job/child/2/")
		case "/jenkins/blue/rest/organizations/jenkins/pipelines/ALPHA/pipelines/root/runs/1/nodes/":
			_, _ = fmt.Fprintf(w, `[{"actions":[{"_class":%q,"link":{"href":"/jenkins/blue/rest/organizations/jenkins/pipelines/BETA/pipelines/child/runs/2/"},"description":"do-not-return"},{"_class":%q,"_links":{"self":{"href":"https://foreign.invalid/job/ALPHA/job/root/1/"}}}]}]`, class, class)
		case "/jenkins/blue/rest/organizations/jenkins/pipelines/BETA/pipelines/child/runs/2/nodes/":
			_, _ = fmt.Fprintf(w, `[{"actions":[{"_class":%q,"link":{"href":"/jenkins/job/ALPHA/job/root/1/"}}]}]`, class)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	host = srv.URL
	plan, err := NewClient(host+"/jenkins", "u", "t").adminEvidence(context.Background(), "downstream", AdminRequest{"job": "ALPHA/root", "build": "1"})
	require.NoError(t, err)
	assert.Len(t, plan.Data["builds"], 2)
	assert.Len(t, plan.Data["edges"], 2)
	assert.Len(t, plan.Data["failures"], 2)
	assert.Len(t, plan.Data["gaps"], 1)
	assert.Equal(t, false, plan.Data["complete"])
	assert.NotContains(t, fmt.Sprint(plan.Data), "do-not-return")
}

func TestAdminEvidenceWaitAndExport(t *testing.T) {
	var host string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/ALPHA/job/root/1/api/json":
			if strings.HasPrefix(r.URL.Query().Get("tree"), "actions") {
				_, _ = fmt.Fprint(w, `{"actions":[{"_class":"hudson.plugins.git.util.BuildData","lastBuiltRevision":{"SHA1":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"remoteUrls":["https://secret@example.invalid/repo"]}]}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"number":1,"building":false,"result":"FAILURE","url":%q}`, host+"/job/ALPHA/job/root/1/")
		case "/job/ALPHA/job/root/1/stages/tree":
			_, _ = fmt.Fprint(w, `{"status":"ok","data":{"complete":true,"stages":[{"id":"1","name":"<script>alert(1)</script>","state":"success","type":"STAGE"}]}}`)
		case "/job/ALPHA/job/root/1/testReport/api/json":
			_, _ = fmt.Fprint(w, `{"failCount":1,"passCount":3,"skipCount":2,"suites":[{"name":"private-suite-secret"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	host = srv.URL
	c := NewClient(host, "u", "t")
	p := AdminRequest{"job": "ALPHA/root", "build": "1", "stageId": "1"}
	plan, err := c.adminEvidence(context.Background(), "wait-stage", p)
	require.NoError(t, err)
	assert.Equal(t, "terminal", plan.Data["state"])
	assert.Equal(t, true, plan.Data["finished"])
	delete(p, "stageId")
	p["out"] = t.TempDir()
	plan, err = c.adminEvidence(context.Background(), "export", p)
	require.NoError(t, err)
	file := plan.Data["file"].(string)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
	assert.Contains(t, string(data), "&lt;script&gt;")
	assert.NotContains(t, string(data), "<script>")
	assert.NotContains(t, string(data), "secret@example")
	assert.NotContains(t, string(data), "private-suite-secret")
	assert.Contains(t, string(data), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
}

func TestAdminEvidenceReferencesRejectUntrusted(t *testing.T) {
	c := NewClient("https://jenkins.example/jenkins", "u", "t")
	for _, href := range []string{"//foreign.example/job/ALPHA/job/a/1/", "https://other.example/jenkins/job/ALPHA/job/a/1/", "https://jenkins.example/other/job/ALPHA/job/a/1/", "/job/OTHER/job/a/1/", "/job/ALPHA/job/../1/", "/job/ALPHA/job/a/0/", "/job/ALPHA/job/a/1/?token=fixture", "/job/ALPHA/job/a%2Fb/1/"} {
		_, ok := c.evidenceReference(href)
		assert.False(t, ok, href)
	}
	ref, ok := c.evidenceReference("/jenkins/job/ALPHA/job/a/1/")
	assert.True(t, ok)
	assert.Equal(t, evidenceReference{Job: "ALPHA/a", Build: 1}, ref)
}

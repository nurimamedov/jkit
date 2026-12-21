package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminPipelineDiscoveryAndControl(t *testing.T) {
	disabled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/job/ALPHA/api/json":
			_, _ = fmt.Fprint(w, `{"jobs":[{"name":"demo","_class":"hudson.model.FreeStyleProject"}]}`)
		case "/job/ALPHA/job/demo/api/json":
			_, _ = fmt.Fprintf(w, `{"fullName":"ALPHA/demo","_class":"hudson.model.FreeStyleProject","disabled":%t,"property":[{"parameterDefinitions":[{"name":"PASSWORD","_class":"hudson.model.PasswordParameterDefinition","defaultParameterValue":{"value":"private-canary"}}]}]}`, disabled)
		case "/job/ALPHA/job/demo/disable":
			disabled = true
			w.WriteHeader(200)
		case "/pipeline-model-converter/validate":
			_, _ = fmt.Fprint(w, "invalid script private-canary")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "user", "token")
	for action, request := range map[string]AdminRequest{"list": {"job": "ALPHA"}, "search": {"job": "ALPHA", "query": "DEMO"}, "params": {"job": "ALPHA/demo"}, "lint": {"script": "private-canary"}} {
		plan, hash, e := c.PrepareAdmin(context.Background(), "pipeline", action, request)
		require.NoError(t, e)
		require.Empty(t, hash)
		require.Nil(t, plan.Apply)
		data, e := json.Marshal(plan.Data)
		require.NoError(t, e)
		require.NotContains(t, string(data), "private-canary")
		if action == "lint" {
			require.Equal(t, false, plan.Data["valid"])
		}
		if action == "search" || action == "list" {
			require.Contains(t, string(data), "ALPHA/demo")
		}
	}
	plan, hash, e := c.PrepareAdmin(context.Background(), "pipeline", "disable", AdminRequest{"job": "ALPHA/demo"})
	require.NoError(t, e)
	require.Len(t, hash, 64)
	require.False(t, disabled)
	result, e := plan.Apply()
	require.NoError(t, e)
	require.Equal(t, "verified", result["state"])
	for _, job := range []string{"GAMMA/demo", "ALPHA/../demo", "ALPHA/demo?token=a", "ALPHA/demo#bad"} {
		_, _, e := c.PrepareAdmin(context.Background(), "pipeline", "disable", AdminRequest{"job": job})
		require.Error(t, e)
	}
}

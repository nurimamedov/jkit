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

	"github.com/stretchr/testify/require"
)

func TestAdminJobPatchXML(t *testing.T) {
	tests := []struct{ intent, name, value, xml, want string }{
		{"scm-branch", "", "feature/one", `<flow-definition><definition class="org.jenkinsci.plugins.workflow.cps.CpsScmFlowDefinition"><scm class="hudson.plugins.git.GitSCM"><branches><hudson.plugins.git.BranchSpec><name>*/main</name></hudson.plugins.git.BranchSpec></branches></scm></definition></flow-definition>`, `<name>refs/heads/feature/one</name>`},
		{"inline-script", "", "a < b && c", `<flow-definition><definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition"><script/></definition><unknown plugin="x"><![CDATA[unchanged < x]]></unknown></flow-definition>`, `<script>a &lt; b &amp;&amp; c</script>`},
		{"parameter-add", "MY_PARAM", "&", `<project><properties/></project>`, `<name>MY_PARAM</name><defaultValue>&amp;</defaultValue>`},
		{"parameter-default", "MY_PARAM", "true", `<project><properties><hudson.model.ParametersDefinitionProperty><parameterDefinitions><hudson.model.BooleanParameterDefinition><name>MY_PARAM</name><defaultValue>false</defaultValue></hudson.model.BooleanParameterDefinition></parameterDefinitions></hudson.model.ParametersDefinitionProperty></properties></project>`, `<defaultValue>true</defaultValue>`},
		{"schedule", "", "H * * * *", `<project><triggers/></project>`, `<hudson.triggers.TimerTrigger><spec>H * * * *</spec></hudson.triggers.TimerTrigger>`},
		{"parameterized-schedule", "", "H * * * * %A=B", `<flow-definition><properties/></flow-definition>`, `<parameterizedSpecification>H * * * * %A=B</parameterizedSpecification>`},
		{"retention-days", "", "7", `<project><properties/></project>`, `<daysToKeep>7</daysToKeep><numToKeep>-1</numToKeep>`},
		{"retention-builds", "", "10", `<flow-definition><logRotator class="hudson.tasks.LogRotator"><numToKeep>-1</numToKeep></logRotator></flow-definition>`, `<numToKeep>10</numToKeep>`},
		{"copy-artifact-project", "", "ALPHA/source", `<project><builders><hudson.plugins.copyartifact.CopyArtifact><project>old</project></hudson.plugins.copyartifact.CopyArtifact></builders></project>`, `<project>ALPHA/source</project>`},
	}
	for _, tt := range tests {
		t.Run(tt.intent, func(t *testing.T) {
			data := []byte(tt.xml)
			got, err := patchAdminJobConfig(data, AdminRequest{"intent": tt.intent, "name": tt.name, "value": tt.value})
			require.NoError(t, err)
			require.Contains(t, string(got), tt.want)
			if strings.Contains(tt.xml, "unknown") {
				require.Contains(t, string(got), `<unknown plugin="x"><![CDATA[unchanged < x]]></unknown>`)
			}
		})
	}
	for _, xml := range []string{
		`<project><builders><hudson.plugins.copyartifact.CopyArtifact><project>old</project></hudson.plugins.copyartifact.CopyArtifact><hudson.plugins.copyartifact.CopyArtifact><project>other</project></hudson.plugins.copyartifact.CopyArtifact></builders></project>`,
		`<project><password>********</password><builders><hudson.plugins.copyartifact.CopyArtifact><project>old</project></hudson.plugins.copyartifact.CopyArtifact></builders></project>`,
	} {
		_, err := patchAdminJobConfig([]byte(xml), AdminRequest{"intent": "copy-artifact-project", "value": "ALPHA/source"})
		require.Error(t, err)
	}
}

func TestAdminJobPatchAndHistoryLoopback(t *testing.T) {
	const current = `<project><description>private-secret-do-not-display</description><triggers/></project>`
	data := []byte(current)
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/ALPHA/api/json":
			_, _ = fmt.Fprint(w, `{"fullName":"ALPHA","_class":"com.cloudbees.hudson.plugins.folder.Folder","jobs":[]}`)
		case "/job/ALPHA/job/target/api/json":
			_, _ = fmt.Fprint(w, `{"fullName":"ALPHA/target","_class":"hudson.model.FreeStyleProject"}`)
		case "/job/ALPHA/job/target/config.xml":
			if r.Method == "POST" {
				posts++
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				data = body
			} else {
				_, _ = w.Write(data)
			}
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		case "/job/ALPHA/job/target/jobConfigHistory/api/json":
			_, _ = fmt.Fprint(w, `{"jobConfigHistory":[{"date":"2026-12-01_01-02-03","hasConfig":true,"user":"do-not-display"}]}`)
		case "/job/ALPHA/job/target/jobConfigHistory/configOutput":
			if r.URL.Query().Get("timestamp") != "2026-12-01_01-02-03" {
				t.Error("wrong timestamp")
			}
			_, _ = fmt.Fprint(w, current)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	client := NewClient(server.URL, "user", "token")
	plan, err := client.adminJobs(ctx, "patch", AdminRequest{"job": "ALPHA/target", "intent": "schedule", "value": "H * * * *"})
	require.NoError(t, err)
	serialized, _ := json.Marshal(plan.Data)
	require.NotContains(t, string(serialized), "private-secret")
	require.NotContains(t, string(serialized), "H * * * *")
	require.Zero(t, posts)
	result, err := plan.Apply()
	require.NoError(t, err)
	require.Equal(t, true, result["verified"])
	require.Equal(t, 1, posts)
	history, err := client.adminJobs(ctx, "history", AdminRequest{"job": "ALPHA/target"})
	require.NoError(t, err)
	require.Equal(t, []string{"2026-12-01_01-02-03"}, history.Data["available_revisions"])
	rollback, err := client.adminJobs(ctx, "rollback", AdminRequest{"job": "ALPHA/target", "revision": "2026-12-01_01-02-03", "expected_sha256": history.Data["before_sha256"].(string)})
	require.NoError(t, err)
	require.Equal(t, 1, posts)
	result, err = rollback.Apply()
	require.NoError(t, err)
	require.Equal(t, true, result["verified"])
	require.Equal(t, 2, posts)
	require.Equal(t, current, string(data))
}

func TestAdminJobCreateAndMoveLoopback(t *testing.T) {
	state := ""
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/ALPHA/api/json", "/job/BETA/api/json":
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/job/"), "/api/json")
			_, _ = fmt.Fprintf(w, `{"fullName":%q,"_class":"com.cloudbees.hudson.plugins.folder.Folder","jobs":[]}`, name)
		case "/job/ALPHA/job/target/api/json", "/job/BETA/job/target/api/json":
			name := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/job/"), "/api/json"), "/job/", "/")
			if name != state {
				w.WriteHeader(404)
				return
			}
			_, _ = fmt.Fprintf(w, `{"fullName":%q,"_class":"hudson.model.FreeStyleProject","inQueue":false,"builds":[]}`, name)
		case "/job/ALPHA/job/target/config.xml", "/job/BETA/job/target/config.xml":
			_, _ = fmt.Fprint(w, `<project><disabled>true</disabled></project>`)
		case "/job/ALPHA/createItem":
			posts++
			state = "ALPHA/target"
			if r.Method != "POST" || r.URL.Query().Get("name") != "target" {
				t.Error("unexpected create request")
			}
		case "/job/ALPHA/job/target/move/move":
			posts++
			state = "BETA/target"
			if r.Method != "POST" || r.FormValue("destination") != "/BETA" {
				t.Error("unexpected move request")
			}
		case "/job/BETA/job/target/doDelete":
			posts++
			state = ""
		case "/crumbIssuer/api/json":
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	client := NewClient(server.URL, "user", "token")
	ctx := context.Background()
	for _, step := range []struct {
		action string
		p      AdminRequest
	}{{"create-freestyle", AdminRequest{"job": "ALPHA/target"}}, {"move", AdminRequest{"job": "ALPHA/target", "destination": "BETA/target"}}, {"delete", AdminRequest{"job": "BETA/target"}}} {
		plan, err := client.adminJobs(ctx, step.action, step.p)
		require.NoError(t, err)
		result, err := plan.Apply()
		require.NoError(t, err)
		require.Equal(t, true, result["verified"])
	}
	require.Equal(t, 3, posts)
	require.Empty(t, state)
}

func TestAdminJobCopyPermissionAndFingerprint(t *testing.T) {
	original := []byte("<flow-definition><properties><other/></properties></flow-definition>")
	p := AdminRequest{"intent": "copy-artifact-allow", "value": "ALPHA/test_results/*"}
	updated, err := patchAdminJobConfig(original, p)
	if err != nil || !strings.Contains(string(updated), "<other/>") || !strings.Contains(string(updated), "<projectNameList><string>ALPHA/test_results/*</string>") {
		t.Fatalf("invalid permission edit %s %v", updated, err)
	}
	if _, err = patchAdminJobConfig(updated, p); err == nil {
		t.Fatal("duplicate allowed")
	}
	p["intent"] = "copy-artifact-revoke"
	revoked, err := patchAdminJobConfig(updated, p)
	if err != nil || strings.Contains(string(revoked), "ALPHA/test_results") {
		t.Fatal("consumer remains")
	}
	p["value"] = "ALPHA/*"
	if _, err = patchAdminJobConfig(updated, p); err == nil {
		t.Fatal("root wildcard allowed")
	}
	plan, err := (&Client{}).adminJobs(context.Background(), "fingerprint", AdminRequest{"xml": string(original)})
	if err != nil || !validAdminHash(plan.Data["configuration_sha256"].(string)) {
		t.Fatal("missing fingerprint")
	}
}

func TestAdminMultibranchUsesConfiguredRoot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		if r.URL.Path == "/job/ALPHA/api/json" {
			_, _ = fmt.Fprint(w, `{"fullName":"ALPHA","_class":"com.cloudbees.hudson.plugins.folder.Folder","jobs":[]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "test", "fixture")
	prepare := func(config string) (string, error) {
		t.Setenv("JKIT_SCM_ROOTS", config)
		_, hash, err := c.PrepareAdmin(context.Background(), "jobs", "create-multibranch", AdminRequest{"job": "ALPHA/example", "branch": "main", "script": "Jenkinsfile"})
		return hash, err
	}
	_, err := prepare("{}")
	require.Error(t, err)
	first, err := prepare(`{"ALPHA":{"url":"https://git.example.com/repo","credentials":"job&ci"}}`)
	require.NoError(t, err)
	second, err := prepare(`{"ALPHA":{"url":"https://git.example.com/other","credentials":"job&ci"}}`)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
}

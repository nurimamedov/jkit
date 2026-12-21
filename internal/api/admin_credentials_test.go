package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminCredentialLifecycle(t *testing.T) {
	for _, kind := range []string{"secret-text", "username-password"} {
		t.Run(kind, func(t *testing.T) {
			const domain = "/jenkins/job/ALPHA/job/demo/credentials/store/folder/domain/_"
			const id = "sample"
			const secret = "synthetic<&\r\nsecret"
			const rotated = "rotated<&synthetic"
			entry := domain + "/credential/" + id
			var persisted string
			exists := false
			writes := 0
			var cfg credentialRedactedConfig
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/jenkins/crumbIssuer/api/json":
					w.WriteHeader(404)
				case r.URL.Path == domain+"/api/json":
					assert.Equal(t, "credentials[id,typeName,description]", r.URL.Query().Get("tree"))
					if exists {
						_, _ = fmt.Fprintf(w, `{"credentials":[{"id":"sample","typeName":"fixture","description":"d","secret":"must-be-ignored"}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"credentials":[]}`)
					}
				case r.URL.Path == entry+"/api/json":
					assert.Equal(t, "id,fingerprint[usage[name]]", r.URL.Query().Get("tree"))
					_, _ = fmt.Fprint(w, `{"id":"sample","fingerprint":{"usage":[{"name":"ALPHA/one"}],"hash":"ignored"}}`)
				case r.URL.Path == entry+"/config.xml" && r.Method == http.MethodGet:
					_, _ = fmt.Fprintf(w, "<%s><scope>GLOBAL</scope><id>sample</id><description>d</description>", cfg.XMLName.Local)
					if kind == "username-password" {
						_, _ = fmt.Fprint(w, "<username>operator</username><usernameSecret>false</usernameSecret><password>\n<secret-redacted/>\n</password>")
					} else {
						_, _ = fmt.Fprint(w, "<secret><secret-redacted/></secret>")
					}
					_, _ = fmt.Fprintf(w, "</%s>", cfg.XMLName.Local)
				case r.URL.Path == domain+"/createCredentials" || r.URL.Path == entry+"/config.xml":
					writes++
					if r.Method == http.MethodDelete {
						exists = false
						return
					}
					assert.Equal(t, http.MethodPost, r.Method)
					assert.Contains(t, r.Header.Get("Content-Type"), "application/xml")
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					var incoming struct {
						XMLName     xml.Name
						Secret      string `xml:"secret"`
						Password    string `xml:"password"`
						Username    string `xml:"username"`
						Scope       string `xml:"scope"`
						ID          string `xml:"id"`
						Description string `xml:"description"`
					}
					require.NoError(t, xml.Unmarshal(body, &incoming))
					cfg.XMLName = incoming.XMLName
					assert.Equal(t, "GLOBAL", incoming.Scope)
					assert.Equal(t, "sample", incoming.ID)
					assert.Equal(t, "d", incoming.Description)
					if kind == "secret-text" {
						assert.Equal(t, credentialStringClass, incoming.XMLName.Local)
						persisted = incoming.Secret
					} else {
						assert.Equal(t, credentialUserClass, incoming.XMLName.Local)
						assert.Equal(t, "operator", incoming.Username)
						persisted = incoming.Password
					}
					exists = true
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			c := NewClient(srv.URL+"/jenkins", "u", "t", WithVerbose())
			ctx := context.Background()
			input := AdminRequest{"store": "folder", "folder": "ALPHA/demo", "id": id, "kind": kind, "secret": secret, "description": "d"}
			if kind == "username-password" {
				input["username"] = "operator"
			}
			plan, hash, err := c.PrepareAdmin(ctx, "credentials", "create", input)
			require.NoError(t, err)
			require.NotEmpty(t, hash)
			assert.Zero(t, writes)
			encoded, _ := json.Marshal(plan.Data)
			assert.NotContains(t, string(encoded), "synthetic")
			result, err := plan.Apply()
			require.NoError(t, err)
			assert.Equal(t, "accepted", result["state"])
			assert.Equal(t, true, result["metadataVerified"])
			assert.Equal(t, false, result["secretVerified"])
			assert.Equal(t, secret, persisted)
			assert.Equal(t, 1, writes)
			_, _, err = c.PrepareAdmin(ctx, "credentials", "create", input)
			require.Error(t, err)
			input = AdminRequest{"store": "folder", "folder": "ALPHA/demo", "id": id}
			usage, _, err := c.PrepareAdmin(ctx, "credentials", "usage", input)
			require.NoError(t, err)
			assert.Equal(t, []string{"ALPHA/one"}, usage.Data["jobs"])
			assert.Equal(t, false, usage.Data["complete"])
			input["secret"] = rotated
			plan, hash, err = c.PrepareAdmin(ctx, "credentials", "rotate", input)
			require.NoError(t, err)
			assert.NotEmpty(t, hash)
			result, err = plan.Apply()
			require.NoError(t, err)
			assert.Equal(t, "accepted", result["state"])
			assert.Equal(t, rotated, persisted)
			assert.Equal(t, 2, writes)
			delete(input, "secret")
			plan, _, err = c.PrepareAdmin(ctx, "credentials", "delete", input)
			require.NoError(t, err)
			result, err = plan.Apply()
			require.NoError(t, err)
			assert.Equal(t, "verified", result["state"])
			assert.Equal(t, 3, writes)
		})
	}
}

func TestAdminCredentialFailureIsSafe(t *testing.T) {
	for _, mode := range []string{"redirect", "server-error", "invalid-config", "unredacted", "username-secret", "bad-readback", "denied", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			const prefix = "/credentials/store/system/domain/_"
			const secret = "never-echo-fixture"
			writes, follows := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == prefix+"/api/json":
					_, _ = fmt.Fprint(w, `{"credentials":[{"id":"sample","typeName":"fixture","description":"d"}]}`)
				case r.URL.Path == "/crumbIssuer/api/json":
					w.WriteHeader(404)
				case r.URL.Path == prefix+"/credential/sample/config.xml" && r.Method == http.MethodGet:
					credential := `<` + credentialStringClass + `><id>sample</id><scope>GLOBAL</scope><description>d</description><secret><secret-redacted/></secret></` + credentialStringClass + `>`
					switch {
					case mode == "invalid-config":
						credential = strings.ReplaceAll(credential, "<scope>", "<other><scope>")
					case mode == "unredacted":
						credential = strings.ReplaceAll(credential, "<secret-redacted/>", secret)
					case mode == "username-secret":
						credential = `<` + credentialUserClass + `><id>sample</id><scope>GLOBAL</scope><usernameSecret>true</usernameSecret><username>` + secret + `</username><password><secret-redacted/></password></` + credentialUserClass + `>`
					case mode == "bad-readback" && writes != 0:
						credential = strings.ReplaceAll(credential, "GLOBAL", "SYSTEM")
					}
					_, _ = fmt.Fprint(w, credential)
				case r.URL.Path == prefix+"/credential/sample/config.xml" && r.Method == http.MethodPost:
					writes++
					switch mode {
					case "redirect":
						w.Header().Set("Location", "/elsewhere")
						w.WriteHeader(302)
					case "server-error":
						w.WriteHeader(500)
						_, _ = fmt.Fprint(w, secret)
					case "denied":
						w.WriteHeader(403)
					case "conflict":
						w.WriteHeader(409)
					}
				default:
					follows++
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			plan, _, err := NewClient(srv.URL, "u", "t").PrepareAdmin(context.Background(), "credentials", "rotate", AdminRequest{"store": "system", "id": "sample", "secret": secret})
			if mode == "invalid-config" || mode == "unredacted" || mode == "username-secret" {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), secret)
				assert.Zero(t, writes)
				return
			}
			require.NoError(t, err)
			result, err := plan.Apply()
			if mode == "denied" || mode == "conflict" {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), secret)
			} else {
				require.NoError(t, err)
				assert.Equal(t, "needs_reconciliation", result["state"])
				response, _ := json.Marshal(result)
				assert.NotContains(t, string(response), secret)
			}
			assert.Equal(t, 1, writes)
			assert.Zero(t, follows)
		})
	}
}

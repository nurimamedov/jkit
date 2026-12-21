package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ysmaoui/jkit/internal/staplertest"
)

func TestConsoleJSONFollow(t *testing.T) {
	for _, mode := range staplertest.Modes {
		t.Run(mode.String(), func(t *testing.T) {
			previous := consolePollInterval
			consolePollInterval = time.Millisecond
			t.Cleanup(func() { consolePollInterval = previous })
			var mu sync.Mutex
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/api/json":
					staplertest.WriteRoot(w, mode)
				case "/job/ALPHA/job/demo/5/logText/progressiveText":
					log := "IGNORE leading\nERROR token=top-secret\nERROR retained\n"
					open := calls == 0
					if !open {
						log += "ERROR next\n"
					}
					staplertest.WriteProgressive(w, r, mode, log, open)
					calls++
				default:
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			setupTestConfig(t, srv.URL)
			out, err := executeCmd(t, "console", "ALPHA/demo", "5", "--json", "--regex", "ERROR", "--follow", "--tail", "2", "--timeout", "3s")
			require.NoError(t, err)
			assert.NotContains(t, out, "top-secret")
			assert.NotContains(t, out, "IGNORE")
			lines := strings.Split(strings.TrimSpace(out), "\n")
			require.Len(t, lines, 3)
			for i, want := range []string{"ERROR retained", "ERROR next"} {
				var row consoleRecord
				require.NoError(t, json.Unmarshal([]byte(lines[i]), &row))
				assert.Equal(t, "line", row.Type)
				assert.Equal(t, want, row.Text)
			}
			var summary consoleSummary
			require.NoError(t, json.Unmarshal([]byte(lines[2]), &summary))
			assert.Equal(t, "completed", summary.State)
		})
	}
}

func TestConsoleJSONMaskBeforeMatchAndTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/json":
			staplertest.WriteRoot(w, staplertest.Counted)
		case "/job/ALPHA/job/demo/7/logText/progressiveText":
			staplertest.WriteProgressive(w, r, staplertest.Counted, "PASSWORD=super-hidden\nsecret\npublic\n", true)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	setupTestConfig(t, srv.URL)
	out, err := executeCmd(t, "console", "ALPHA/demo", "7", "--json", "--regex", "super-hidden|secret", "--tail", "0")
	require.NoError(t, err)
	assert.NotContains(t, out, "super-hidden")
	assert.NotContains(t, out, "secret")
	assert.NotContains(t, out, `"type":"line"`)
	assert.Contains(t, out, `"state":"snapshot"`)
	out, err = executeCmd(t, "console", "ALPHA/demo", "7", "--json", "--follow", "--tail", "0", "--timeout", "1s", "--regex", "^public$")
	require.NoError(t, err)
	assert.Contains(t, out, `"text":"public"`)
	assert.Contains(t, out, `"state":"timeout"`)
}

func TestConsoleJSONInvalidTarget(t *testing.T) {
	for _, args := range [][]string{{"outside/job", "1"}, {"ALPHA/../job", "1"}, {"ALPHA/demo", "0"}} {
		_, err := executeCmd(t, append([]string{"console"}, append(args, "--json")...)...)
		require.Error(t, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = fmt.Fprint(w, "TOP-SECRET")
	}))
	defer srv.Close()
	setupTestConfig(t, srv.URL)
	out, err := executeCmd(t, "console", "ALPHA/demo", "1", "--json")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "TOP-SECRET")
	assert.NotContains(t, out, "TOP-SECRET")
	assert.Contains(t, out, `"state":"unavailable"`)
}

func TestConsoleJSONNoRedirect(t *testing.T) {
	var followed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/ALPHA/job/demo/1/logText/progressiveText":
			w.Header().Set("Location", "/job/another-job/1/logText/progressiveText")
			w.WriteHeader(302)
		default:
			followed = true
			staplertest.WriteProgressive(w, r, staplertest.Counted, "unrelated log\n", false)
		}
	}))
	defer srv.Close()
	setupTestConfig(t, srv.URL)
	out, err := executeCmd(t, "console", "ALPHA/demo", "1", "--json")
	require.Error(t, err)
	assert.False(t, followed)
	assert.NotContains(t, out, "unrelated log")
	assert.Contains(t, out, `"state":"unavailable"`)
}

package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/ysmaoui/jkit/internal/api"
	"github.com/ysmaoui/jkit/internal/config"
	"github.com/ysmaoui/jkit/internal/jenkins"
)

func init() {
	a := &cobra.Command{Use: "admin DOMAIN ACTION --json", Short: "Inspect Jenkins or plan one guarded administration change", Long: `Read one JSON object of string fields from stdin. Never pass credentials as flags.
Domains: credentials, jobs, system, pipeline, evidence, archives. See docs/administration.md.
Writes require an idempotency key. Preview with the key first. Repeat the exact
request with --apply HASH and the same key. An uncertain receipt blocks retries.
Read it with admin local receipt --idempotency-key KEY --json.`, Args: cobra.ExactArgs(2), RunE: runAdmin}
	a.Flags().String("apply", "", "Approve this exact planned change with its requestHash")
	a.Flags().String("idempotency-key", "", "Stable local submission identity; required for changes")
	rootCmd.AddCommand(a)
}

func decodeAdminRequest(raw []byte) (api.AdminRequest, error) {
	bad := errors.New("expected one UTF-8 JSON object of unique string fields")
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if len(raw) > 1<<20 || !utf8.Valid(raw) {
		return nil, bad
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if v, e := d.Token(); e != nil || v != json.Delim('{') {
		return nil, bad
	}
	p := api.AdminRequest{}
	for d.More() {
		k, e := d.Token()
		key, ok := k.(string)
		if e != nil || !ok || key == "" || len(key) > 64 {
			return nil, bad
		}
		if _, dup := p[key]; dup {
			return nil, bad
		}
		v, e := d.Token()
		value, ok := v.(string)
		if e != nil || !ok {
			return nil, bad
		}
		p[key] = value
	}
	if v, e := d.Token(); e != nil || v != json.Delim('}') {
		return nil, bad
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, bad
	}
	return p, nil
}

var adminKey = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")

// A durable exclusive claim comes before the first possible mutation. Only
// non-sensitive receipt fields are recorded. An incomplete claim stays locked.
func adminJournal(key string) (string, error) {
	if !adminKey.MatchString(key) {
		return "", errors.New("invalid or missing idempotency key")
	}
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "admin-receipts")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", errors.New("cannot create private administration journal")
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return "", errors.New("administration journal must be a private directory")
	}
	return filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(key)))), nil
}
func saveAdminClaim(path string, claim api.AdminResult) error {
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return errors.New("cannot claim operation; inspect receipt for this key")
	}
	defer func() { _ = f.Close() }()
	if err = json.NewEncoder(f).Encode(claim); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	return parent.Sync()
}
func adminReceipt(path string) (api.AdminResult, error) {
	for _, name := range []string{path + ".result", path} {
		fi, e := os.Lstat(name)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Size() > 4096 {
			break
		}
		b, e := os.ReadFile(name)
		var receipt struct {
			Domain      string `json:"domain"`
			Action      string `json:"action"`
			RequestHash string `json:"requestHash"`
			State       string `json:"state"`
			QueueID     int    `json:"queueId,omitempty"`
		}
		if e != nil || json.Unmarshal(b, &receipt) != nil || receipt.State == "" {
			break
		}
		return api.AdminResult{"domain": "local", "action": "receipt", "state": "read", "data": receipt}, nil
	}
	return nil, errors.New("no complete receipt; do not resubmit an uncertain operation")
}
func runAdmin(cmd *cobra.Command, args []string) error {
	jsonMode, _ := cmd.Flags().GetBool("json")
	verbose, _ := cmd.Flags().GetBool("verbose")
	tmpl, _ := cmd.Flags().GetString("format")
	branch, _ := cmd.Flags().GetString("branch")
	key, _ := cmd.Flags().GetString("idempotency-key")
	approval, _ := cmd.Flags().GetString("apply")
	timeoutText, _ := cmd.Flags().GetString("timeout")
	timeout, e := time.ParseDuration(timeoutText)
	if e != nil || timeout < time.Second || timeout > 120*time.Second || !jsonMode || verbose || tmpl != "" || branch != "" {
		return errors.New("admin requires --json, no verbose, template or branch, and 1-120s timeout")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	defer cancel()
	out := json.NewEncoder(cmd.OutOrStdout())
	domain, action := args[0], args[1]
	if domain == "local" && action == "receipt" && approval == "" {
		path, e := adminJournal(key)
		if e != nil {
			return e
		}
		data, e := adminReceipt(path)
		if e != nil {
			return e
		}
		return out.Encode(data)
	}
	raw, err := readJobConfigStdin(ctx)
	if err != nil {
		return errors.New("admin requires a bounded request on stdin")
	}
	p, err := decodeAdminRequest(raw)
	if err != nil {
		return err
	}
	client, _, err := clientFromCmd(cmd)
	if err != nil {
		return errors.New("cannot resolve Jenkins profile")
	}
	plan, digest, err := client.PrepareAdmin(ctx, domain, action, p)
	if err != nil {
		if errors.Is(err, api.ErrAdminDenied) {
			return &jenkins.ExitError{Code: 3, Message: "Jenkins access denied"}
		}
		if errors.Is(err, api.ErrAdminNotFound) {
			return &jenkins.ExitError{Code: 5, Message: "resource absent or not visible"}
		}
		return errors.New("admin preflight failed; check request fields, permissions, endpoint and plugin availability")
	}
	result := api.AdminResult{"domain": domain, "action": action, "data": plan.Data, "state": "read"}
	if plan.Apply == nil {
		if approval != "" || key != "" {
			return errors.New("read action does not accept approval or key")
		}
		return out.Encode(result)
	}
	path, err := adminJournal(key)
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(digest+"\x00"+key)))
	result["requestHash"] = hash
	result["state"] = "planned"
	if approval == "" {
		if _, statErr := os.Lstat(path); !os.IsNotExist(statErr) {
			return &jenkins.ExitError{Code: 7, Message: "key already reserved or unavailable; inspect receipt"}
		}
		return out.Encode(result)
	}
	if approval != hash {
		return &jenkins.ExitError{Code: 4, Message: "approval or current precondition mismatch"}
	}
	claim := api.AdminResult{"domain": domain, "action": action, "state": "needs_reconciliation", "requestHash": hash}
	if err = saveAdminClaim(path, claim); err != nil {
		return &jenkins.ExitError{Code: 7, Message: "operation already claimed or unavailable; check receipt"}
	}
	data, err := plan.Apply()
	if err != nil || data == nil {
		return &jenkins.ExitError{Code: 7, Message: "uncertain operation; check receipt and Jenkins state before any action"}
	}
	state, _ := data["state"].(string)
	if state == "" {
		state = "accepted"
		if verified, checked := data["verified"].(bool); checked {
			state = "needs_reconciliation"
			if verified {
				state = "verified"
			}
		}
	}
	claim["state"] = state
	if id, ok := data["queueId"].(int); ok {
		claim["queueId"] = id
	}
	if err = saveAdminClaim(path+".result", claim); err != nil {
		return &jenkins.ExitError{Code: 7, Message: "cannot save result; check Jenkins state"}
	}
	result["state"] = state
	result["data"] = data
	if err = out.Encode(result); err != nil {
		return err
	}
	if state == "needs_reconciliation" || state == "installation_failed" {
		return &jenkins.ExitError{Code: 7, Message: "operation requires reconciliation"}
	}
	return nil
}
